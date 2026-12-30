import { ComputerMcpTools } from "./computer-mcp-tools";
import { ComputerScopedTools } from "./computer-scoped-tools";
import type { HostToolsLaunch } from "./host-bridge";
import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { open, writeFile } from "node:fs/promises";
import { existsSync } from "node:fs";
import { createHash, randomUUID } from "node:crypto";
import path from "node:path";

import {
  ComputerAccessibilityClient,
  type ComputerInvocationContext,
} from "./computer-accessibility";

export type ComputerOperation = {
  tool:
    | "read_file"
    | "write_file"
    | "shell"
    | "computer"
    | "native"
    | "browser"
    | "mcp";
  args: Record<string, unknown>;
};

export class ComputerShellError extends Error {
  constructor(
    readonly code:
      | "computer_shell_timeout"
      | "computer_disconnected"
      | "computer_shell_output_limit",
  ) {
    super(code);
    this.name = "ComputerShellError";
  }
}

export type ComputerOutcome = "no_effect" | "unknown";

/**
 * A native call that ended without an answer. With outcome "no_effect" nothing
 * was changed on the computer. With "unknown" the action may have happened:
 * observe before deciding, never just repeat it.
 */
export class ComputerNativeError extends Error {
  constructor(
    readonly code:
      | "computer_outcome_unknown"
      | "computer_timeout"
      | "computer_cancelled"
      | "computer_busy"
      | "computer_disconnected",
    readonly outcome: ComputerOutcome,
  ) {
    super(code);
    this.name = "ComputerNativeError";
  }
}

/**
 * The helper refused a call or failed in it. `code` is stable; `sent` says
 * whether anything reached the application before that. With "partial" or
 * "unknown" observe again instead of repeating the call.
 */
export class ComputerHelperError extends Error {
  constructor(
    message: string,
    readonly code: string,
    readonly sent: "no" | "partial" | "unknown",
  ) {
    super(message);
    this.name = "ComputerHelperError";
  }
}

function helperError(frame: Record<string, unknown>): Error {
  const message =
    typeof frame.error === "string" ? frame.error : "computer_operation_failed";
  if (typeof frame.code !== "string") return new Error(message);
  return new ComputerHelperError(
    message,
    frame.code,
    frame.sent === "no" || frame.sent === "partial" ? frame.sent : "unknown",
  );
}

const READ_ACTIONS = new Set(["hello", "monitors", "screenshot", "observe"]);
const MAX_QUEUED = 64;
const MAX_QUEUE_WAIT_MS = 30_000;

export function computerActionReads(args: Record<string, unknown>): boolean {
  return READ_ACTIONS.has(String(args.action));
}

/** Host limit for one native call; longer than the helper's own limit. */
export function computerActionTimeoutMs(args: Record<string, unknown>): number {
  if (args.action === "screenshot") return 15_000;
  if (args.action !== "observe" && args.action !== "act") return 6_000;
  const wait = args.wait as { timeout_ms?: unknown } | undefined;
  const own = args.action === "observe" ? wait?.timeout_ms : args.timeout_ms;
  const limit =
    typeof own === "number" && Number.isFinite(own)
      ? Math.min(Math.max(own, 0), 15_000)
      : 10_000;
  return limit + 6_000;
}

/** What an interrupted call means for the caller. */
export function interruptedOutcome(
  args: Record<string, unknown>,
  sent: boolean,
  reason: "timeout" | "cancelled" | "exit",
): ComputerNativeError {
  if (sent && !computerActionReads(args))
    return new ComputerNativeError("computer_outcome_unknown", "unknown");
  return new ComputerNativeError(
    reason === "timeout"
      ? "computer_timeout"
      : reason === "cancelled"
        ? "computer_cancelled"
        : "computer_disconnected",
    "no_effect",
  );
}

/** Keeps one session's element numbers and observations out of another's. */
function nativeScope(context: ComputerInvocationContext): string {
  return createHash("sha256")
    .update(
      JSON.stringify([
        context.workspaceId,
        context.computerId,
        context.generation,
        context.actorUserId,
        context.sessionId,
      ]),
    )
    .digest("hex")
    .slice(0, 32);
}

type NativeRequest = {
  id: string;
  args: Record<string, unknown>;
  resolve(value: unknown): void;
  reject(error: Error): void;
  waiting?: ReturnType<typeof setTimeout>;
  timer?: ReturnType<typeof setTimeout>;
};

/** The caller must authenticate a v2 operation grant; this is never renderer IPC. */
export class ComputerExecutor {
  private child: ChildProcessWithoutNullStreams | null = null;
  private starting: Promise<void> | null = null;
  /** The first helper completed its handshake. Only stop() clears this. */
  private running = false;
  private buffer = "";
  /** The protocol is sequential: one request is with the helper at a time. */
  private active: NativeRequest | null = null;
  private queue: NativeRequest[] = [];
  private pumping = false;
  private shells = new Map<
    ReturnType<typeof spawn>,
    (reason: ComputerShellError) => void
  >();
  private readonly shellTimeoutMs: number;
  private readonly accessibility: ComputerAccessibilityClient | null;
  private readonly mcpTools: ComputerMcpTools | null;
  private readonly scopedTools: ComputerScopedTools | null;
  constructor(
    private readonly binary: string,
    options: {
      hostToolsLaunch?: HostToolsLaunch | (() => Promise<HostToolsLaunch>);
      shellTimeoutMs?: number;
      accessibilityLaunch?: { command: string; args: string[] };
    } = {},
  ) {
    this.mcpTools = options.hostToolsLaunch
      ? new ComputerMcpTools(options.hostToolsLaunch)
      : null;
    this.scopedTools = options.hostToolsLaunch
      ? new ComputerScopedTools(options.hostToolsLaunch)
      : null;
    this.accessibility = options.accessibilityLaunch
      ? new ComputerAccessibilityClient(options.accessibilityLaunch)
      : null;
    this.shellTimeoutMs = options.shellTimeoutMs ?? 20_000;
    if (
      !Number.isInteger(this.shellTimeoutMs) ||
      this.shellTimeoutMs < 100 ||
      this.shellTimeoutMs > 20_000
    )
      throw new Error("invalid_shell_timeout");
  }

  async browserInventories() {
    return this.scopedTools?.browserInventories() ?? [];
  }
  async browserDecision(
    scopeId: string,
    decision: {
      tool: "browser_control" | "browser_permissions";
      args: Record<string, unknown>;
    },
  ): Promise<unknown> {
    if (!this.scopedTools) throw new Error("computer_scope_expired");
    return this.scopedTools.browserDecision(scopeId, decision);
  }

  start(): Promise<void> {
    return this.ensureHelper();
  }

  private ensureHelper(): Promise<void> {
    if (this.starting) return this.starting;
    if (this.child) return Promise.resolve();
    this.starting = this.startHelper().finally(() => {
      this.starting = null;
    });
    return this.starting;
  }

  private async startHelper() {
    if (!existsSync(this.binary))
      throw new Error("computer_helper_not_packaged");
    const child = spawn(this.binary, ["--desktop-stdio"], {
      stdio: ["pipe", "pipe", "pipe"],
      shell: false,
      windowsHide: true,
    });
    this.child = child;
    this.buffer = "";
    child.stderr.resume();
    child.stdin.on("error", () => this.retire(child));
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk: string) => {
      if (this.child !== child) return;
      this.buffer += chunk;
      if (Buffer.byteLength(this.buffer) > 64 * 1024 * 1024) {
        this.retire(child);
        return;
      }
      for (;;) {
        const end = this.buffer.indexOf("\n");
        if (end < 0) break;
        const line = this.buffer.slice(0, end);
        this.buffer = this.buffer.slice(end + 1);
        try {
          this.receive(JSON.parse(line));
        } catch {
          this.retire(child);
          return;
        }
      }
    });
    child.on("error", () => this.retire(child));
    child.on("exit", () => this.retire(child));
    try {
      const hello = await new Promise<unknown>((resolve, reject) =>
        this.send(child, {
          id: randomUUID(),
          args: { action: "hello" },
          resolve,
          reject,
        }),
      );
      if (
        !hello ||
        typeof hello !== "object" ||
        Array.isArray(hello) ||
        (hello as { protocol?: unknown }).protocol !== "openagent-desktop/1"
      ) {
        throw new Error("computer_helper_protocol_mismatch");
      }
      // A late hello must not reopen an executor stopped by the host.
      if (this.child !== child) throw new Error("computer_disconnected");
      this.running = true;
    } catch (error) {
      this.retire(child);
      throw error;
    }
  }

  private receive(response: unknown) {
    if (!response || typeof response !== "object" || Array.isArray(response))
      throw new Error("invalid_computer_response");
    const frame = response as Record<string, unknown>;
    if (typeof frame.id !== "string" || typeof frame.ok !== "boolean")
      throw new Error("invalid_computer_response");
    const request = this.active;
    if (!request || request.id !== frame.id) return;
    this.active = null;
    clearTimeout(request.timer);
    if (frame.ok) request.resolve(frame.result);
    else {
      const error = helperError(frame);
      request.reject(error);
      // macOS reports a new screen recording permission only to a new process.
      if (error.message.startsWith("screen_recording_permission_required"))
        this.retire(this.child);
    }
    this.pump();
  }

  /**
   * End one helper process and only it. Shells, files, other sessions' tools and
   * requests that were never sent are untouched; the next request starts a new
   * helper.
   */
  private retire(
    child: ChildProcessWithoutNullStreams | null,
    reason: "timeout" | "cancelled" | "exit" = "exit",
  ) {
    if (!child || this.child !== child) return;
    this.child = null;
    this.buffer = "";
    child.kill();
    const request = this.active;
    this.active = null;
    if (request) {
      clearTimeout(request.timer);
      request.reject(interruptedOutcome(request.args, true, reason));
    }
    this.pump();
  }

  stop() {
    this.running = false;
    this.mcpTools?.stop();
    this.scopedTools?.stop();
    this.accessibility?.stop();
    const queued = this.queue.splice(0);
    this.retire(this.child);
    for (const request of queued) {
      clearTimeout(request.waiting);
      request.reject(
        new ComputerNativeError("computer_disconnected", "no_effect"),
      );
    }
    for (const cancel of this.shells.values())
      cancel(new ComputerShellError("computer_disconnected"));
    this.shells.clear();
  }

  async invoke(
    operation: ComputerOperation,
    signal?: AbortSignal,
    context?: ComputerInvocationContext,
  ): Promise<unknown> {
    // Only screen and input need the native helper: a helper that has to be
    // started again must not take files and shells down with it.
    if (!this.running || signal?.aborted)
      throw new Error("computer_disconnected");
    const args = operation.args;
    switch (operation.tool) {
      case "mcp": {
        if (!context || !this.mcpTools)
          throw new Error("computer_mcp_unavailable");
        return this.mcpTools.invoke(args, context, signal);
      }
      case "native":
      case "browser": {
        if (!context) throw new Error("computer_scope_unavailable");
        if (
          operation.tool === "native" &&
          args.name === "computer_audio_start" &&
          context.systemAudioEnabled !== true
        )
          throw new Error("computer_system_audio_consent_required");
        if (!this.scopedTools)
          throw new Error("computer_scoped_tools_not_packaged");
        return this.scopedTools.invoke(operation.tool, args, context, signal);
      }
      case "computer": {
        if (
          args.action === "windows" ||
          args.action === "accessibility_snapshot" ||
          args.action === "accessibility_action"
        ) {
          if (!context)
            throw new Error("computer_accessibility_scope_unavailable");
          if (!this.accessibility)
            throw new Error("computer_accessibility_not_packaged");
          return this.accessibility.invoke(args.action, args, context, signal);
        }
        return this.native(
          args.action === "observe" || args.action === "act"
            ? { ...args, scope: context ? nativeScope(context) : "" }
            : args,
          signal,
        );
      }
      case "read_file": {
        const file = this.filePath(args.path);
        const handle = await open(file, "r");
        try {
          if (!(await handle.stat()).isFile())
            throw new Error("regular_file_required");
          const data = Buffer.alloc(1024 * 1024 + 1);
          let length = 0;
          while (length < data.length) {
            signal?.throwIfAborted();
            const { bytesRead } = await handle.read(
              data,
              length,
              data.length - length,
              null,
            );
            if (!bytesRead) break;
            length += bytesRead;
          }
          if (length > 1024 * 1024) throw new Error("file_too_large");
          return { text: data.subarray(0, length).toString("utf8") };
        } finally {
          await handle.close();
        }
      }
      case "write_file": {
        const file = this.filePath(args.path);
        if (
          typeof args.text !== "string" ||
          Buffer.byteLength(args.text) > 1024 * 1024
        )
          throw new Error("invalid_file_content");
        await writeFile(file, args.text, { encoding: "utf8", signal });
        return { written: true };
      }
      case "shell":
        return this.shell(args, signal);
      default:
        throw new Error("unknown_computer_tool");
    }
  }

  releaseScope(
    workspaceId: string,
    computerId: string,
    generation: number,
  ): void {
    this.mcpTools?.release(workspaceId, computerId, generation);
    this.scopedTools?.release(workspaceId, computerId, generation);
  }

  private filePath(value: unknown): string {
    if (
      typeof value !== "string" ||
      !path.isAbsolute(value) ||
      value.includes("\0")
    )
      throw new Error("absolute_path_required");
    return value;
  }

  private native(
    args: Record<string, unknown>,
    signal?: AbortSignal,
  ): Promise<unknown> {
    if (!this.running || signal?.aborted)
      return Promise.reject(
        new ComputerNativeError("computer_disconnected", "no_effect"),
      );
    if (this.queue.length >= MAX_QUEUED)
      return Promise.reject(new ComputerNativeError("computer_busy", "no_effect"));
    return new Promise((resolve, reject) => {
      const done = (finish: () => void) => {
        signal?.removeEventListener("abort", cancel);
        finish();
      };
      const request: NativeRequest = {
        id: randomUUID(),
        args,
        resolve: (value) => done(() => resolve(value)),
        reject: (error) => done(() => reject(error)),
      };
      const withdraw = (error: ComputerNativeError) => {
        const index = this.queue.indexOf(request);
        if (index < 0) return false;
        this.queue.splice(index, 1);
        clearTimeout(request.waiting);
        request.reject(error);
        return true;
      };
      const cancel = () => {
        if (withdraw(interruptedOutcome(args, false, "cancelled"))) return;
        // The helper cannot abandon a native call: end it, and only it.
        if (this.active === request) this.retire(this.child, "cancelled");
      };
      request.waiting = setTimeout(
        () => withdraw(new ComputerNativeError("computer_busy", "no_effect")),
        MAX_QUEUE_WAIT_MS,
      );
      signal?.addEventListener("abort", cancel, { once: true });
      this.queue.push(request);
      this.pump();
    });
  }

  private pump() {
    if (this.pumping || this.active || !this.queue.length || !this.running)
      return;
    this.pumping = true;
    this.ensureHelper()
      .then(
        () => {
          const child = this.child;
          if (!child || !this.running) return;
          const request = this.queue.shift();
          if (!request) return;
          clearTimeout(request.waiting);
          this.send(child, request);
        },
        (error: Error) => {
          // One attempt per request: a helper that cannot start is reported.
          const request = this.queue.shift();
          if (!request) return;
          clearTimeout(request.waiting);
          request.reject(error);
        },
      )
      .finally(() => {
        this.pumping = false;
        this.pump();
      });
  }

  private send(child: ChildProcessWithoutNullStreams, request: NativeRequest) {
    this.active = request;
    request.timer = setTimeout(
      () => this.retire(child, "timeout"),
      computerActionTimeoutMs(request.args),
    );
    child.stdin.write(
      `${JSON.stringify({ ...request.args, id: request.id })}\n`,
      (error) => {
        if (error) this.retire(child);
      },
    );
  }

  private killShell(child: ReturnType<typeof spawn>) {
    if (!child.pid) return;
    if (process.platform === "win32") {
      const killer = spawn(
        "taskkill.exe",
        ["/PID", String(child.pid), "/T", "/F"],
        { windowsHide: true, stdio: "ignore", shell: false },
      );
      killer.on("error", () => child.kill());
    } else {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {
        child.kill();
      }
    }
  }

  private shell(
    args: Record<string, unknown>,
    signal?: AbortSignal,
  ): Promise<unknown> {
    if (
      typeof args.command !== "string" ||
      !args.command ||
      args.command.length > 65536
    )
      throw new Error("invalid_command");
    const command = args.command;
    const cwd = args.cwd === undefined ? undefined : this.filePath(args.cwd);
    return new Promise((resolve, reject) => {
      // Windows PowerShell otherwise emits the legacy console code page, which
      // corrupts accents/emoji when Node reads UTF-8. A fixed encoded launcher
      // reads the script via UTF-8 stdin, preserving quotes and the input size
      // limit without exceeding Windows' much smaller command-line limit.
      const windows = process.platform === "win32";
      const launcher =
        "$ProgressPreference = 'SilentlyContinue'; [Console]::InputEncoding = [Text.UTF8Encoding]::new($false); $OutputEncoding = [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false); & ([scriptblock]::Create([Console]::In.ReadToEnd()))";
      const child = spawn(
        windows ? "powershell.exe" : "/bin/sh",
        windows
          ? [
              "-NoProfile",
              "-NonInteractive",
              "-OutputFormat",
              "Text",
              "-EncodedCommand",
              Buffer.from(launcher, "utf16le").toString("base64"),
            ]
          : ["-c", command],
        {
          cwd,
          windowsHide: true,
          shell: false,
          detached: !windows,
          stdio: [windows ? "pipe" : "ignore", "pipe", "pipe"],
        },
      );
      let termination: ComputerShellError | null = null;
      const terminate = (reason: ComputerShellError) => {
        if (termination) return;
        termination = reason;
        this.killShell(child);
      };
      this.shells.set(child, terminate);
      const cancel = () =>
        terminate(new ComputerShellError("computer_disconnected"));
      signal?.addEventListener("abort", cancel, { once: true });
      // Include cold PowerShell startup in a bounded execution budget. The
      // broker has a 25-second deadline and can still revoke/cancel immediately.
      const timeout = setTimeout(
        () => terminate(new ComputerShellError("computer_shell_timeout")),
        this.shellTimeoutMs,
      );
      const cleanup = () => {
        clearTimeout(timeout);
        signal?.removeEventListener("abort", cancel);
        this.shells.delete(child);
      };
      let output = "";
      const append = (text: string) => {
        const chunk = Buffer.from(text, "utf8");
        const remaining = 1024 * 1024 - Buffer.byteLength(output);
        output += chunk.subarray(0, Math.max(0, remaining)).toString("utf8");
        if (chunk.length >= remaining)
          terminate(new ComputerShellError("computer_shell_output_limit"));
      };
      child.stdout!.setEncoding("utf8").on("data", append);
      child.stderr!.setEncoding("utf8").on("data", append);
      child.on("error", (error) => {
        cleanup();
        reject(termination ?? error);
      });
      child.on("close", (exitCode) => {
        cleanup();
        if (termination) reject(termination);
        else resolve({ exitCode, output });
      });
      if (windows) {
        child.stdin!.on("error", (error) => {
          this.killShell(child);
          cleanup();
          reject(termination ?? error);
        });
        child.stdin!.end(Buffer.from(command, "utf8"));
      }
    });
  }
}
