//! Native computer MCP tools. Dispatcher over capture, input and accessibility.
//!
//! The original coordinate actions preserve their existing protocol. Native AX
//! snapshots/actions use a separate explicitly targeted, single-use contract.

use anyhow::{Context, Result, anyhow};
use rmcp::{
    ServerHandler,
    handler::server::{router::tool::ToolRouter, wrapper::Parameters},
    model::{CallToolResult, Content, Implementation, ServerCapabilities, ServerInfo},
    schemars,
    tool, tool_handler, tool_router,
};
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use std::sync::Arc;
use std::time::{Duration, Instant};
use tokio::sync::Mutex;

use crate::outcome::{Effect, Route};
use crate::{accessibility, advanced, capture, input, record, scaling, window_control};

/// All actions supported by the `computer` tool.
/// Names are snake_case to match the MCP protocol surface (= TS enum values).
#[derive(Debug, Clone, Deserialize, Serialize, schemars::JsonSchema)]
#[serde(rename_all = "snake_case")]
pub enum Action {
    /// Press a key or key-combination on the keyboard.
    Key,
    /// Type a string of text on the keyboard.
    Type,
    /// Move the cursor to a specified (x, y) pixel coordinate on the screen.
    MouseMove,
    /// Click the left mouse button.
    LeftClick,
    /// Click and drag the cursor to a specified (x, y) pixel coordinate.
    LeftClickDrag,
    /// Click the right mouse button.
    RightClick,
    /// Click the middle mouse button.
    MiddleClick,
    /// Double-click the left mouse button.
    DoubleClick,
    /// Scroll the screen in a specified direction.
    Scroll,
    /// Take a screenshot of the screen.
    GetScreenshot,
    /// Get the current (x, y) pixel coordinate of the cursor on the screen.
    GetCursorPosition,
    /// Start recording the screen to an `.mp4` file. See `ComputerArgs`
    /// for supported parameters (path, fps, region, max_duration_seconds).
    StartScreenRecording,
    /// Stop the active screen recording and return the output file path.
    StopScreenRecording,
}

/// Input parameters for the `computer` tool.
#[derive(Debug, Deserialize, schemars::JsonSchema)]
pub struct ComputerArgs {
    /// The action to perform. The available actions are:
    /// * key: Press a key or key-combination on the keyboard.
    /// * type: Type a string of text on the keyboard.
    /// * get_cursor_position: Get the current (x, y) pixel coordinate of the cursor on the screen.
    /// * mouse_move: Move the cursor to a specified (x, y) pixel coordinate on the screen.
    /// * left_click: Click the left mouse button. If coordinate is provided, moves to that position first.
    /// * left_click_drag: Click and drag the cursor to a specified (x, y) pixel coordinate on the screen.
    /// * right_click: Click the right mouse button. If coordinate is provided, moves to that position first.
    /// * middle_click: Click the middle mouse button. If coordinate is provided, moves to that position first.
    /// * double_click: Double-click the left mouse button. If coordinate is provided, moves to that position first.
    /// * scroll: Scroll the screen in a specified direction. Requires coordinate (moves there first) and text with a direction: "up", "down", "left" or "right", optionally followed by ":N" pixels (1-10000, default 300), e.g. "down:500". Systems that only accept whole wheel steps round to the nearest step and report wheel_steps.
    /// * get_screenshot: Take a screenshot of the screen.
    pub action: Action,
    /// `(x, y)`: The x (pixels from the left edge) and y (pixels from the top edge) coordinates in API image space; scaled to logical screen by the server.
    #[serde(default)]
    pub coordinate: Option<[i32; 2]>,
    /// `left_click_drag` only: where the drag starts, in the same space as
    /// coordinate. Without it the drag starts where the cursor is.
    #[serde(default)]
    pub start_coordinate: Option<[i32; 2]>,
    /// Exact display ID from computer_list_displays. Coordinates and screenshot
    /// ROI are relative to this display. Omit to retain primary-display behavior.
    #[serde(default)]
    pub display_id: Option<u32>,
    /// Text to type or key command to execute.
    #[serde(default)]
    pub text: Option<String>,
    /// Optional region-of-interest `[x, y, width, height]` in API image space.
    /// Supported by `get_screenshot` and `start_screen_recording` — the
    /// captured image / video is cropped to this rectangle before downsampling.
    /// Useful for focusing the model on a specific panel, a video player,
    /// a toast, or isolating an animating element for frame-by-frame review.
    #[serde(default)]
    pub region: Option<[i32; 4]>,
    /// Frames per second for `start_screen_recording`. 1–60, default 30.
    #[serde(default)]
    pub fps: Option<u32>,
    /// Optional output path for `start_screen_recording`. If omitted, the
    /// server writes to a timestamped `.mp4` in the OS temp directory and
    /// returns the full path in the start response.
    #[serde(default)]
    pub path: Option<String>,
    /// Optional auto-stop duration (in seconds) for `start_screen_recording`.
    /// When set, the recording stops on its own after this many seconds even
    /// if `stop_screen_recording` hasn't been called yet.
    #[serde(default)]
    pub max_duration_seconds: Option<u32>,
    /// `get_screenshot` only: milliseconds to wait before the capture, 0-5000.
    /// By default the server waits only what is left of 300 ms after its last
    /// mouse or keyboard action.
    #[serde(default)]
    pub settle_ms: Option<u32>,
}

/// Time an interface normally needs to draw the result of an input event.
const SETTLE: Duration = Duration::from_millis(300);
const MAX_SETTLE_MS: u32 = 5_000;

/// How long a screenshot still has to wait, given the last input action.
fn settle_delay(requested: Option<u32>, since_input: Option<Duration>) -> Result<Duration> {
    match requested {
        Some(value) if value > MAX_SETTLE_MS => Err(anyhow!("invalid_settle: settle_ms must be from 0 to {MAX_SETTLE_MS}")),
        Some(value) => Ok(Duration::from_millis(value as u64)),
        None => Ok(since_input.map_or(Duration::ZERO, |elapsed| SETTLE.saturating_sub(elapsed))),
    }
}

/// Re-resolve an exact window from the current OS inventory. Both identifiers
/// must match, so a recycled window ID cannot silently select another app.
#[derive(Debug, Deserialize, schemars::JsonSchema)]
pub struct WindowArgs {
    pub window_id: u32,
    pub pid: u32,
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct DisplayIdentity {
    name: String,
    x: i32,
    y: i32,
    width: u32,
    height: u32,
}

impl DisplayIdentity {
    fn from_monitor(monitor: &xcap::Monitor) -> Result<Self> {
        Ok(Self { name: monitor.name()?, x: monitor.x()?, y: monitor.y()?,
            width: monitor.width()?, height: monitor.height()? })
    }
}

// NOTE: The tool description is inlined directly in the #[tool(description = "...")] attribute
// below because the rmcp #[tool] macro only accepts string literals (not const paths).
// Do NOT edit the wording without discussion — it shapes Claude's prompting.

// Dropping a cancelled MCP future marks both queued and active native workers.
struct AccessibilityCancellationGuard(Arc<std::sync::atomic::AtomicBool>);
impl Drop for AccessibilityCancellationGuard {
    fn drop(&mut self) { self.0.store(true, std::sync::atomic::Ordering::SeqCst); }
}

/// The rmcp server struct that holds the tool router and shared input controller.
///
/// The `InputController` is lazily initialized on the first tool call that needs it,
/// so that the MCP server can start and list tools even when Accessibility permission
/// has not yet been granted (the permission check only happens inside enigo::new()).
#[derive(Clone)]
pub struct ComputerControlServer {
    tool_router: ToolRouter<Self>,
    /// Lazily initialized; `None` until the first action that needs input control.
    input: Arc<Mutex<Option<input::InputController>>>,
    /// When this server last moved the mouse or pressed a key.
    last_input: Arc<std::sync::Mutex<Option<Instant>>>,
    /// The active recording, if any. Only one recording may run at a time —
    /// we hold the `RecordingSession` here so `stop_screen_recording` can
    /// reclaim it. `None` means no recording is active.
    recording: Arc<Mutex<Option<record::RecordingSession>>>,
    /// Exact display identities last returned by computer_list_displays.
    discovered_displays: Arc<std::sync::Mutex<HashMap<u32, DisplayIdentity>>>,
    accessibility: Arc<std::sync::Mutex<accessibility::AccessibilityService>>,
    native_requests: Arc<std::sync::Mutex<()>>,
    windows: Arc<std::sync::Mutex<window_control::WindowControl>>,
}

#[tool_router(router = tool_router)]
impl ComputerControlServer {
    /// Create a new server instance. Does NOT initialize enigo yet.
    pub fn new() -> Self {
        Self {
            tool_router: Self::tool_router(),
            input: Arc::new(Mutex::new(None)),
            last_input: Arc::new(std::sync::Mutex::new(None)),
            recording: Arc::new(Mutex::new(None)),
            discovered_displays: Arc::new(std::sync::Mutex::new(HashMap::new())),
            accessibility: Arc::new(std::sync::Mutex::new(accessibility::AccessibilityService::default())),
            native_requests: Arc::new(std::sync::Mutex::new(())),
            windows: Arc::new(std::sync::Mutex::new(window_control::WindowControl::default())),
        }
    }

    /// The single computer tool — dispatches all actions, including screen recording.
    #[tool(description = "Use a mouse and keyboard to interact with a computer, take screenshots, and record the screen.\n* This is an interface to a desktop GUI. You do not have access to a terminal or applications menu. You must click on desktop icons to start applications.\n* Always prefer using keyboard shortcuts rather than clicking, where possible.\n* If you see boxes with two letters in them, typing these letters will click that element. Use this instead of other shortcuts or clicking, where possible.\n* Some applications may take time to start or process actions, so you may need to wait and take successive screenshots to see the results of your actions. E.g. if you click on Firefox and a window doesn't open, try taking another screenshot.\n* Whenever you intend to move the cursor to click on an element like an icon, you should consult a screenshot to determine the coordinates of the element before moving the cursor.\n* If you tried clicking on a program or link but it failed to load, even after waiting, try adjusting your cursor position so that the tip of the cursor visually falls on the element that you want to click.\n* Make sure to click any buttons, links, icons, etc with the cursor tip in the center of the element. Don't click boxes on their edges unless asked.\n\nUsing the crosshair:\n* Screenshots show a red crosshair at the current cursor position.\n* After clicking, check where the crosshair appears vs your target. If it missed, adjust coordinates proportionally to the distance - start with large adjustments and refine. Avoid small incremental changes when the crosshair is far from the target (distances are often further than you expect).\n* Consider display dimensions when estimating positions. E.g. if it's 90% to the bottom of the screen, the coordinates should reflect this.\n* For another display, call computer_list_displays and pass its exact display_id. Coordinates and screenshot regions are relative to that display. Keyboard focus and recording cannot be bound to a display.\n\nRegion-of-interest (ROI):\n* `get_screenshot` and `start_screen_recording` accept an optional `region: [x, y, width, height]` in API image space. When set, the captured image/video is cropped to that rectangle before being downsampled, letting you focus the model on one pane or an animating element without capturing the whole screen.\n\nScreen recording:\n* `start_screen_recording` begins capturing the primary display to an `.mp4` file and returns immediately with the output path. Optional params: `fps` (1-60, default 30), `region` (ROI), `path` (defaults to a timestamped file in the OS temp dir), `max_duration_seconds` (auto-stop after N seconds).\n* `stop_screen_recording` stops the active recording and returns the final file path, frame count, and duration. Only one recording can be active at a time; starting a second before stopping the first returns an error.\n* Use recording to review animations, transitions, video playback, or any behavior that a single screenshot can't capture. Prefer a small `region` when possible — it keeps file size down and focuses the recording on the element under test.")]
    pub async fn computer(&self, params: Parameters<ComputerArgs>) -> CallToolResult {
        let args = params.0;
        match self.dispatch(args).await {
            Ok(result) => result,
            Err(e) => CallToolResult::error(vec![Content::text(format!("{e:#}"))]),
        }
    }

    /// Read one window as compact text.
    #[tool(annotations(read_only_hint = true), description = "Read one window as short text, without bringing it to the front (macOS only). Prefer this to screenshots. Without window_id it lists the open windows. Each line that starts with a number is an element for computer_act; the number stays valid while the element exists. Use query to find something, element for one part or a full text, since for only what changed, wait to wait for a text or element, image for a picture of this window only. Needs Accessibility permission; image and window titles may need Screen Recording.")]
    pub async fn computer_observe(&self, params: Parameters<window_control::ObserveArgs>) -> CallToolResult {
        self.window_request(move |control, cancelled| window_control::observe_with_image(control, &params.0, "", cancelled)).await
    }

    /// Operate one window through its own elements.
    #[tool(description = "Run 1-20 steps in one window, in the background (macOS only): press, set_value, type, key, select, select_text, focus, scroll, reveal, show_menu, menu, click, drag, wait, perform. Use element numbers from computer_observe. The first failure stops the rest. Each step reports its route, its effect (confirmed, changed, none_seen or unverified) or a refusal code and whether anything was sent; the result lists what changed in the window. After outcome_unknown observe before repeating. A step answered with needs_foreground works only with route foreground, which interrupts the person. Password fields are refused.")]
    pub async fn computer_act(&self, params: Parameters<window_control::ActArgs>) -> CallToolResult {
        self.window_request(move |control, cancelled| control.act(&params.0, "", cancelled).map(|result| (result, None))).await
    }

    /// Inspect visible desktop windows without initializing keyboard control.
    #[tool(annotations(read_only_hint = true), description = "List the current desktop windows on this verified client computer. Returns exact window_id and pid pairs, app name, title, bounds, and focus/minimized state. A window can disappear or be replaced; re-list after a stale-target error. Requires Screen Recording permission where the OS does.")]
    pub async fn computer_list_windows(&self) -> CallToolResult {
        match Self::list_windows() {
            Ok(result) => result,
            Err(error) => CallToolResult::error(vec![Content::text(format!("{error:#}"))]),
        }
    }

    /// Discover destinations before targeting a non-primary display.
    #[tool(annotations(read_only_hint = true), description = "List current displays on this verified client computer, including exact display_id, name, desktop origin, size and primary flag. A display can disappear; re-list after a stale-target error.")]
    pub async fn computer_list_displays(&self) -> CallToolResult {
        match self.list_displays() {
            Ok(result) => result,
            Err(error) => CallToolResult::error(vec![Content::text(format!("{error:#}"))]),
        }
    }

    /// Read native elements with references bound to this exact window/process.
    #[tool(annotations(read_only_hint = true), description = "Read a bounded native accessibility tree of one exact window_id/pid from computer_list_windows. macOS only; other systems return accessibility_unsupported_platform. Requires Accessibility and Screen Recording permission. Returns element_id handles, supported actions, truncation and a snapshot_id expiring in 120 seconds. Each snapshot is single-use for actions. A fresh snapshot supersedes the previous snapshot of that window. Secure field values are omitted. No coordinate fallback.")]
    pub async fn computer_accessibility_snapshot(&self, params: Parameters<accessibility::SnapshotArgs>) -> CallToolResult {
        let service = self.accessibility.clone();
        let cancelled = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let _guard = AccessibilityCancellationGuard(cancelled.clone());
        let result = tokio::task::spawn_blocking(move || service.lock().map_err(|_| anyhow!("accessibility state lock poisoned"))?.snapshot(params.0, cancelled)).await;
        match result {
            Ok(Ok(value)) => CallToolResult::success(vec![Content::text(value.to_string())]),
            Ok(Err(error)) => CallToolResult::error(vec![Content::text(format!("{error:#}"))]),
            Err(error) => CallToolResult::error(vec![Content::text(format!("accessibility_worker_failed: {error}"))]),
        }
    }

    /// Native actions never target an inferred coordinate or a replacement app.
    #[tool(description = "Perform press, show_menu or set_value on an element from computer_accessibility_snapshot. Pass its snapshot_id and element_id. macOS only. Exact window, process, element ownership and observed state are revalidated before acting. set_value requires an editable non-secure field and a value of at most 16 KiB. The snapshot is consumed once an attempt starts, including failures; inspect a fresh snapshot before any follow-up or retry. Actions are never automatically retried or replaced with mouse/keyboard input.")]
    pub async fn computer_accessibility_action(&self, params: Parameters<accessibility::ActionArgs>) -> CallToolResult {
        let service = self.accessibility.clone();
        let cancelled = Arc::new(std::sync::atomic::AtomicBool::new(false));
        // Dropping an MCP future cannot stop an in-flight native IPC call. Mark
        // cancellation so a queued/validating worker cannot mutate afterwards.
        let _guard = AccessibilityCancellationGuard(cancelled.clone());
        let result = tokio::task::spawn_blocking(move || {
            if cancelled.load(std::sync::atomic::Ordering::SeqCst) { return Err(anyhow!("accessibility_cancelled")); }
            service.lock().map_err(|_| anyhow!("accessibility state lock poisoned"))?.action(params.0, cancelled)
        }).await;
        match result {
            Ok(Ok(value)) => CallToolResult::success(vec![Content::text(value.to_string())]),
            Ok(Err(error)) => CallToolResult::error(vec![Content::text(format!("{error:#}"))]),
            Err(error) => CallToolResult::error(vec![Content::text(format!("accessibility_worker_failed: {error}"))]),
        }
    }

    #[tool(annotations(read_only_hint = true), description = "List launchable macOS application bundles from standard application directories and running apps. Returns fresh opaque app_ref handles bound to exact canonical bundle/executable versions and expiring after10minutes; the host must bind each handle to the originating principal. Coverage/truncation are explicit; no private LaunchServices enumeration or executable path argument.")]
    pub async fn computer_list_apps(&self)->CallToolResult { self.native_request_tool(serde_json::json!({"op":"list_apps"})).await }

    #[tool(description = "Launch/activate exactly one observed macOS app_ref. Its canonical bundle/executable identity is revalidated and the ref consumed before submitting to NSWorkspace. Returns a fresh app_ref and confirmed PID. A timeout is indeterminate: inspect current apps before another launch; never automatically replay.")]
    pub async fn computer_launch_app(&self,params:Parameters<advanced::LaunchArgs>)->CallToolResult {let a=params.0;self.native_request_tool(serde_json::json!({"op":"launch_app","app_ref":a.app_ref,"activate":a.activate})).await}

    #[tool(annotations(read_only_hint = true),description = "Report native macOS OS grants, exact app identity and actual input/clipboard/system-audio backend support. Optional app_ref must belong to this host principal. This is capability/permission reporting, not an OpenAI risk/approval service; current host authorization is always required and no tool argument grants it.")]
    pub async fn computer_app_policy(&self,params:Parameters<advanced::PolicyArgs>)->CallToolResult {let mut a=serde_json::json!({"op":"app_policy"});if let Some(id)=params.0.app_ref{a["app_ref"]=serde_json::json!(id);}self.native_request_tool(a).await}

    #[tool(description = "Send bounded native input to one exact single-use window snapshot. input.action is explicit focus, key, type, click, drag or scroll. Everything except focus works while another app is in front; key and type need this window to hold its own app's keyboard focus. Events target its PID and never another app; a window may ignore them, so check the effect. Coordinates are window-relative logical points. Physical key chords are explicit macOS key names. Snapshot/process/window/state are revalidated; partial/uncertain input is not replayed.")]
    pub async fn computer_window_input(&self,params:Parameters<advanced::WindowInputArgs>)->CallToolResult {let a=params.0;self.native_mutation(a.snapshot_id,a.element_id.unwrap_or_else(||"element-0".into()),accessibility::Mutation::Input(a.input)).await}

    #[tool(description = "Select text in one observed native non-secure field. Pass either UTF-16 start+length or one exact text match optionally disambiguated by adjacent prefix/suffix; mode text/before/after selects the match or caret. Surrogate-splitting, out-of-range and ambiguous matches fail. Works in the background; requires a writable native selection range; no clipboard or coordinate fallback. Consumes snapshot.")]
    pub async fn computer_select_text(&self,params:Parameters<advanced::SelectArgs>)->CallToolResult {let a=params.0;self.native_mutation(a.snapshot_id,a.element_id,accessibility::Mutation::Select(a.selection)).await}

    #[tool(description = "Perform exactly one native_action advertised on the observed element, including secondary actions such as AXRaise/AXIncrement/AXDecrement when available. Exact identity/state/ownership are revalidated and snapshot consumed. Never guess action names or repeat an uncertain mutation.")]
    pub async fn computer_perform_action(&self,params:Parameters<advanced::PerformArgs>)->CallToolResult {let a=params.0;self.native_mutation(a.snapshot_id,a.element_id,accessibility::Mutation::ObservedAction(a.native_action)).await}

    #[tool(description = "Paste explicit rich clipboard representations into an exact observed focused field. items contains1..4 unique MIME/base64 representations: text/plain,text/html,text/rtf,image/png,8MiB total. Saves all existing clipboard items/types privately before mutation, sends Cmd+V to the selected PID, and restores previous content only if no external clipboard change intervened. Original clipboard data is never returned. Restoration/resource limits fail before writing. Crash/uncertain paste is never automatically replayed; inspect result/target.")]
    pub async fn computer_paste(&self,params:Parameters<advanced::PasteArgs>)->CallToolResult {let a=params.0;self.native_mutation(a.snapshot_id,a.element_id,accessibility::Mutation::Paste(a.items)).await}

    #[tool(description = "Start authorized native loopback/system-output audio capture on macOS13+ using ScreenCaptureKit; never uses microphone. source must be system_output and choose exactly one owned app_ref or explicit all_system_output:true. Missing source never widens capture. Requires current host audio consent and Screen Recording/System Audio OS grant. Returns owned recording_id,source provenance,24kHz stereo WAV metadata; max_duration_ms default60000,max300000 auto-stops. No video frames are saved.")]
    pub async fn computer_audio_start(&self,params:Parameters<advanced::AudioStartArgs>)->CallToolResult {
        let a=params.0;
        if a.source!="system_output"||a.app_ref.is_some()==a.all_system_output||!(1..=300000).contains(&a.max_duration_ms){return CallToolResult::error(vec![Content::text("invalid_audio_source: source=system_output and exactly one app_ref or all_system_output:true required; duration1..300000ms")]);}
        let mut value=serde_json::json!({"op":"audio_start","source":a.source,"all_system_output":a.all_system_output,"max_duration_ms":a.max_duration_ms});if let Some(id)=a.app_ref{value["app_ref"]=serde_json::json!(id);}self.native_request_tool(value).await
    }

    #[tool(description = "Stop exactly one owned native recording_id and return provenance plus MCP WAV audio. return_audio:false stops/releases the resource without emitting audio content (owned artifact is retained). Unknown,wrong-owner or consumed resources fail; missing/no-sample/OS capture errors are explicit and are not claimed as successful recordings.")]
    pub async fn computer_audio_stop(&self,params:Parameters<advanced::AudioStopArgs>)->CallToolResult {let a=params.0;self.native_request_tool(serde_json::json!({"op":"audio_stop","recording_id":a.recording_id,"return_audio":a.return_audio})).await}

    /// Capture an exact window rather than guessing screen coordinates.
    #[tool(annotations(read_only_hint = true), description = "Capture a PNG of one window on this verified client computer. Use the exact window_id and pid returned by computer_list_windows; the call fails if the pair no longer exists. The image is downsampled to model limits. Requires Screen Recording permission where the OS does.")]
    pub async fn computer_capture_window(&self, params: Parameters<WindowArgs>) -> CallToolResult {
        match Self::capture_window(params.0) {
            Ok(result) => result,
            Err(error) => CallToolResult::error(vec![Content::text(format!("{error:#}"))]),
        }
    }
}

#[tool_handler(router = self.tool_router)]
impl ServerHandler for ComputerControlServer {
    fn get_info(&self) -> ServerInfo {
        ServerInfo::new(ServerCapabilities::builder().enable_tools().build())
            .with_server_info(Implementation::new(
                "computer-control",
                env!("CARGO_PKG_VERSION"),
            ))
            .with_instructions(
                "Cross-platform mouse/keyboard/screenshot MCP for desktop GUI control. For one window on macOS prefer computer_observe and computer_act: they read it as text and work in the background. The computer tool takes over the shared pointer and keyboard.",
            )
    }
}

impl ComputerControlServer {
    async fn window_request<F>(&self, run: F) -> CallToolResult
    where
        F: FnOnce(&mut window_control::WindowControl, &std::sync::atomic::AtomicBool) -> Result<(serde_json::Value, Option<capture::WindowPicture>), crate::outcome::Refusal> + Send + 'static,
    {
        let windows = self.windows.clone();
        let cancelled = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let _guard = AccessibilityCancellationGuard(cancelled.clone());
        let result = tokio::task::spawn_blocking(move || {
            // A panic in an earlier request must not disable the tool for good.
            let mut control = windows.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
            run(&mut control, &cancelled)
        }).await;
        window_result(match result {
            Ok(result) => result,
            Err(_) => Err(crate::outcome::Refusal::unknown("The operation stopped unexpectedly. Observe the window before repeating it.")),
        })
    }
    async fn native_request_tool(&self,arguments:serde_json::Value)->CallToolResult {
        let serial=self.native_requests.clone();let cancelled=Arc::new(std::sync::atomic::AtomicBool::new(false));let _guard=AccessibilityCancellationGuard(cancelled.clone());
        let result=tokio::task::spawn_blocking(move||{let _serial=serial.lock().map_err(|_|anyhow!("native request lock poisoned"))?;advanced::request(arguments,cancelled,None)}).await;
        native_result(result)
    }
    async fn native_mutation(&self,snapshot:String,element:String,mutation:accessibility::Mutation)->CallToolResult {
        let service=self.accessibility.clone();let cancelled=Arc::new(std::sync::atomic::AtomicBool::new(false));let _guard=AccessibilityCancellationGuard(cancelled.clone());
        let result=tokio::task::spawn_blocking(move||service.lock().map_err(|_|anyhow!("accessibility state lock poisoned"))?.mutate(snapshot,element,mutation,cancelled)).await;
        native_result(result)
    }
    fn list_displays(&self) -> Result<CallToolResult> {
        let monitors = xcap::Monitor::all().context("list desktop displays")?;
        let mut rows = Vec::new();
        let mut discovered = HashMap::new();
        for monitor in monitors {
            let (Ok(display_id), Ok(identity)) =
                (monitor.id(), DisplayIdentity::from_monitor(&monitor))
            else { continue };
            discovered.insert(display_id, identity.clone());
            rows.push(serde_json::json!({
                "display_id": display_id, "name": identity.name,
                "bounds": {"x": identity.x, "y": identity.y,
                           "width": identity.width, "height": identity.height},
                "primary": monitor.is_primary().unwrap_or(false),
            }));
        }
        *self.discovered_displays.lock().map_err(|_| anyhow!("display inventory lock poisoned"))? = discovered;
        Ok(CallToolResult::success(vec![Content::text(
            serde_json::to_string(&serde_json::json!({"displays": rows}))?,
        )]))
    }

    fn windows() -> Result<Vec<xcap::Window>> {
        #[cfg(target_os = "macos")]
        capture::require_screen_recording_permission()?;
        xcap::Window::all().context("list desktop windows")
    }

    fn list_windows() -> Result<CallToolResult> {
        let windows = Self::windows()?;
        let truncated = windows.len() > 200;
        let mut rows = Vec::new();
        for window in windows.into_iter().take(200) {
            // Some OS windows disappear between enumeration and inspection.
            let (Ok(window_id), Ok(pid)) = (window.id(), window.pid()) else { continue };
            rows.push(serde_json::json!({
                "window_id": window_id, "pid": pid,
                "app_name": window.app_name().unwrap_or_default(),
                "title": window.title().unwrap_or_default(),
                "bounds": {"x": window.x().ok(), "y": window.y().ok(),
                           "width": window.width().ok(), "height": window.height().ok()},
                "focused": window.is_focused().ok(),
                "minimized": window.is_minimized().ok(),
            }));
        }
        Ok(CallToolResult::success(vec![Content::text(
            serde_json::to_string(&serde_json::json!({"windows": rows, "truncated": truncated}))?,
        )]))
    }

    fn capture_window(args: WindowArgs) -> Result<CallToolResult> {
        let picture = capture::window_picture(args.window_id, Some(args.pid))?;
        Ok(CallToolResult::success(vec![
            Content::text(serde_json::to_string(&serde_json::json!({
                "window_id": args.window_id, "pid": args.pid,
                "image_width": picture.width, "image_height": picture.height,
                "window_width": picture.points.0, "window_height": picture.points.1,
            }))?),
            Content::image(base64_encode(&picture.png), "image/png"),
        ]))
    }

    async fn dispatch(&self, args: ComputerArgs) -> Result<CallToolResult> {
        // Recording actions don't touch the input controller (no mouse /
        // keyboard involvement), so dispatch them before we grab the input
        // lock — this keeps recording responsive even if Accessibility
        // permission is missing and prevents a recording from holding up
        // other tool calls.
        if args.display_id.is_some() && matches!(args.action, Action::Key | Action::Type |
            Action::StartScreenRecording | Action::StopScreenRecording) {
            return Err(anyhow!("display_id is only valid for pointer, cursor and screenshot actions; keyboard focus and recording cannot be bound to a display"));
        }
        match args.action {
            Action::StartScreenRecording => return self.dispatch_start_recording(args).await,
            Action::StopScreenRecording => return self.dispatch_stop_recording().await,
            _ => {}
        }

        // Scale coordinate from API space to logical screen space, if given.
        let to_screen = |[ax, ay]: [i32; 2]| -> Result<(i32, i32)> {
            let (lw, lh) = self.logical_display_size(args.display_id)?;
            let (origin_x, origin_y) = self.display_origin(args.display_id)?;
            scaling::api_to_display_global(ax, ay, lw, lh, origin_x, origin_y).map_err(|error| anyhow!(error))
        };
        let logical_coord = args.coordinate.map(to_screen).transpose()?;
        let drag_from = args.start_coordinate.map(to_screen).transpose()?;
        if args.display_id.is_some() && logical_coord.is_none() && matches!(args.action,
            Action::LeftClick | Action::RightClick | Action::MiddleClick | Action::DoubleClick) {
            return Err(anyhow!("A click on an explicit display requires a coordinate on that display"));
        }

        match args.action {
            Action::GetCursorPosition => return self.cursor_result(args.display_id).await,
            Action::GetScreenshot => return self.screenshot_result(args).await,
            _ => {}
        }

        let mut input_guard = self.input.lock().await;
        // Lazily initialize the InputController on first use (enigo requires
        // Accessibility permission which may be absent at startup time).
        if input_guard.is_none() {
            *input_guard = Some(input::InputController::new().context("InputController init")?);
        }
        let input = input_guard.as_mut().unwrap();
        // Also after a failure: part of the action may have reached the screen.
        let _acted = MarkInput(&self.last_input);
        match args.action {
            Action::Key => {
                let text = args.text.ok_or_else(|| anyhow!("Text required for key"))?;
                input.key_chord(&text)?;
                Ok(ok())
            }
            Action::Type => {
                let text = args.text.ok_or_else(|| anyhow!("Text required for type"))?;
                input.type_text(&text)?;
                Ok(ok())
            }
            Action::MouseMove => {
                let (x, y) = logical_coord
                    .ok_or_else(|| anyhow!("Coordinate required for mouse_move"))?;
                input.mouse_move(x, y)?;
                Ok(ok())
            }
            Action::LeftClick => {
                input.left_click(logical_coord)?;
                Ok(ok())
            }
            Action::LeftClickDrag => {
                let to = logical_coord
                    .ok_or_else(|| anyhow!("Coordinate required for left_click_drag"))?;
                input.left_click_drag(drag_from, to)?;
                Ok(ok())
            }
            Action::RightClick => {
                input.right_click(logical_coord)?;
                Ok(ok())
            }
            Action::MiddleClick => {
                input.middle_click(logical_coord)?;
                Ok(ok())
            }
            Action::DoubleClick => {
                input.double_click(logical_coord)?;
                Ok(ok())
            }
            Action::Scroll => {
                let at = logical_coord
                    .ok_or_else(|| anyhow!("Coordinate required for scroll"))?;
                let text = args.text.ok_or_else(|| {
                    anyhow!("Text required for scroll (direction like \"up\", \"down:5\")")
                })?;
                let (dir, amt) = input::parse_scroll_text(&text)?;
                let scrolled = input.scroll(at, dir, amt)?;
                let mut result = global_result();
                result["pixels"] = serde_json::json!(scrolled.pixels);
                if let Some(steps) = scrolled.wheel_steps {
                    result["wheel_steps"] = serde_json::json!(steps);
                }
                Ok(CallToolResult::success(vec![Content::text(result.to_string())]))
            }
            // Read-only and recording actions are routed before this match.
            Action::GetCursorPosition | Action::GetScreenshot | Action::StartScreenRecording | Action::StopScreenRecording => {
                unreachable!("dispatched before input controller init");
            }
        }
    }

    /// Reading the pointer needs no input permission on macOS.
    async fn pointer(&self) -> Result<(i32, i32)> {
        #[cfg(target_os = "macos")]
        return crate::native::cursor_position();
        #[cfg(not(target_os = "macos"))]
        {
            let mut guard = self.input.lock().await;
            if guard.is_none() {
                *guard = Some(input::InputController::new().context("InputController init")?);
            }
            guard.as_ref().unwrap().cursor_position()
        }
    }

    async fn cursor_result(&self, display_id: Option<u32>) -> Result<CallToolResult> {
        let (lx, ly) = self.pointer().await?;
        let (lw, lh) = self.logical_display_size(display_id)?;
        let (origin_x, origin_y) = self.display_origin(display_id)?;
        // Convert logical → API image space (inverse of the scaling we apply).
        let scale = 1.0 / scaling::api_to_logical_scale(lw, lh);
        let ax = ((lx - origin_x) as f64 * scale).round() as i32;
        let ay = ((ly - origin_y) as f64 * scale).round() as i32;
        Ok(CallToolResult::success(vec![Content::text(
            serde_json::to_string(&serde_json::json!({ "x": ax, "y": ay,
                "on_display": lx >= origin_x && ly >= origin_y &&
                    lx < origin_x + lw as i32 && ly < origin_y + lh as i32 }))
                .context("serialize cursor position")?,
        )]))
    }

    async fn screenshot_result(&self, args: ComputerArgs) -> Result<CallToolResult> {
        let since_input = self.last_input.lock().map_err(|_| anyhow!("input state lock poisoned"))?.map(|at| at.elapsed());
        tokio::time::sleep(settle_delay(args.settle_ms, since_input)?).await;
        // The pointer only adds a mark: without it the picture is still useful.
        let pointer = self.pointer().await.ok();

        // Resolve optional ROI to logical coords. We need the full
        // display size first so scaling::api_region_to_logical can
        // convert from API image space.
        let (disp_w, disp_h) = self.logical_display_size(args.display_id)?;
        let logical_region = match args.region {
            None => None,
            Some(r) => Some(
                scaling::api_region_to_logical(r, disp_w, disp_h)
                    .map_err(|e| anyhow!(e))?,
            ),
        };

        let cap = match args.display_id {
            Some(display_id) => capture::capture_display_region(
                self.display(Some(display_id))?, logical_region)?,
            None => capture::capture_primary_display_region(logical_region)?,
        };
        let (origin_x, origin_y) = self.display_origin(args.display_id)?;
        let mut cap = cap;
        let mark = pointer.and_then(|(x, y)| crosshair((x - origin_x, y - origin_y), logical_region, &cap));
        if let Some((x, y)) = mark {
            capture::draw_crosshair(&mut cap.image, x, y);
        }
        let img_content = Content::image(base64_encode(&cap.png()?), "image/png");
        let meta = Content::text(screenshot_meta(&cap, args.region).to_string());
        Ok(CallToolResult::success(vec![meta, img_content]))
    }

    /// Resolve the recording output path: use the caller-provided path if any,
    /// else a timestamped `.mp4` under the OS temp directory.
    fn resolve_recording_path(arg: Option<String>) -> Result<std::path::PathBuf> {
        match arg {
            Some(p) => Ok(std::path::PathBuf::from(p)),
            None => {
                let nanos = std::time::SystemTime::now()
                    .duration_since(std::time::UNIX_EPOCH)
                    .unwrap_or_default()
                    .as_nanos();
                Ok(std::env::temp_dir()
                    .join(format!("openagent-recording-{nanos}.mp4")))
            }
        }
    }

    async fn dispatch_start_recording(&self, args: ComputerArgs) -> Result<CallToolResult> {
        let mut slot = self.recording.lock().await;
        if slot.is_some() {
            return Err(anyhow!(
                "a screen recording is already active; call stop_screen_recording first"
            ));
        }
        let fps = args.fps.unwrap_or(30);
        let path = Self::resolve_recording_path(args.path)?;
        let region = match args.region {
            None => None,
            Some(r) => {
                let (lw, lh) = self.logical_display_size(None)?;
                Some(scaling::api_region_to_logical(r, lw, lh).map_err(|e| anyhow!(e))?)
            }
        };
        let max_duration = args
            .max_duration_seconds
            .map(|s| std::time::Duration::from_secs(s as u64));
        let session = record::start_recording(path.clone(), fps, region, max_duration)?;
        let width = session.width;
        let height = session.height;
        *slot = Some(session);
        Ok(CallToolResult::success(vec![Content::text(
            serde_json::to_string(&serde_json::json!({
                "ok": true,
                "path": path.to_string_lossy(),
                "fps": fps,
                "width": width,
                "height": height,
            }))
            .context("serialize start_recording response")?,
        )]))
    }

    async fn dispatch_stop_recording(&self) -> Result<CallToolResult> {
        let session = {
            let mut slot = self.recording.lock().await;
            slot.take()
                .ok_or_else(|| anyhow!("no active screen recording to stop"))?
        };
        let outcome = session.stop().await?;
        Ok(CallToolResult::success(vec![Content::text(
            serde_json::to_string(&outcome).context("serialize recording outcome")?,
        )]))
    }

    fn display(&self, display_id: Option<u32>) -> Result<xcap::Monitor> {
        match display_id {
            Some(display_id) => {
                let monitor = capture::monitor_by_id(display_id)?;
                let identity = DisplayIdentity::from_monitor(&monitor)?;
                let inventory = self.discovered_displays.lock()
                    .map_err(|_| anyhow!("display inventory lock poisoned"))?;
                if inventory.get(&display_id) != Some(&identity) {
                    return Err(anyhow!("display target is stale or was not discovered; list displays again"));
                }
                Ok(monitor)
            }
            None => capture::primary_or_first_monitor(),
        }
    }

    fn logical_display_size(&self, display_id: Option<u32>) -> Result<(u32, u32)> {
        let display = self.display(display_id)?;
        Ok((display.width()?, display.height()?))
    }

    fn display_origin(&self, display_id: Option<u32>) -> Result<(i32, i32)> {
        let display = self.display(display_id)?;
        Ok((display.x()?, display.y()?))
    }
}

/// One JSON text, then the picture if there is one. A result that is not ok is an
/// MCP error with the same structure.
fn window_result(result: Result<(serde_json::Value, Option<capture::WindowPicture>), crate::outcome::Refusal>) -> CallToolResult {
    let (value, picture) = result.unwrap_or_else(|refusal| (refusal.json(), None));
    let mut content = vec![Content::text(value.to_string())];
    if let Some(picture) = picture {
        content.push(Content::image(base64_encode(&picture.png), "image/png"));
    }
    if value["ok"] == serde_json::json!(true) { CallToolResult::success(content) } else { CallToolResult::error(content) }
}

/// Global input is only known to have been sent: nothing here can tell which
/// window received it or what it did.
fn global_result() -> serde_json::Value {
    serde_json::json!({ "ok": true, "route": Route::GlobalInput.as_str(), "effect": Effect::Unverified.as_str() })
}

fn ok() -> CallToolResult {
    CallToolResult::success(vec![Content::text(global_result().to_string())])
}

/// Remembers when input was last sent, also when the action failed half way.
struct MarkInput<'a>(&'a std::sync::Mutex<Option<Instant>>);
impl Drop for MarkInput<'_> {
    fn drop(&mut self) {
        if let Ok(mut last) = self.0.lock() {
            *last = Some(Instant::now());
        }
    }
}

/// Pointer position in the picture, or nothing when it is outside of it: a mark
/// at the edge would mislead.
/// A detail picture has its own scale: without the region the caller cannot turn
/// a pixel in it into a coordinate.
fn screenshot_meta(picture: &capture::CaptureResult, region: Option<[i32; 4]>) -> serde_json::Value {
    let mut meta = serde_json::json!({"image_width": picture.reported_width, "image_height": picture.reported_height});
    if let Some(region) = region {
        meta["region"] = serde_json::json!(region);
        meta["coordinates_per_pixel"] = serde_json::json!([
            region[2] as f64 / picture.reported_width.max(1) as f64,
            region[3] as f64 / picture.reported_height.max(1) as f64,
        ]);
    }
    meta
}

fn crosshair(pointer: (i32, i32), region: Option<scaling::LogicalRegion>, picture: &capture::CaptureResult) -> Option<(i32, i32)> {
    let area = region.unwrap_or(scaling::LogicalRegion { x: 0, y: 0, w: picture.logical_width, h: picture.logical_height });
    let (x, y) = (pointer.0 - area.x as i32, pointer.1 - area.y as i32);
    if x < 0 || y < 0 || x >= area.w as i32 || y >= area.h as i32 {
        return None;
    }
    let scaled = |value: i32, shown: u32, real: u32| (value as f64 * shown as f64 / real as f64).round() as i32;
    Some((scaled(x, picture.reported_width, area.w), scaled(y, picture.reported_height, area.h)))
}

fn base64_encode(bytes: &[u8]) -> String {
    use base64::{Engine, engine::general_purpose::STANDARD};
    STANDARD.encode(bytes)
}

fn native_result(result:std::result::Result<anyhow::Result<serde_json::Value>,tokio::task::JoinError>)->CallToolResult {
 match result {
  Ok(Ok(mut value))=>{
   let audio=value.as_object_mut().and_then(|m|m.remove("data_base64")).and_then(|v|v.as_str().map(str::to_owned));
   let mut content=vec![Content::text(value.to_string())];
   if let Some(data)=audio {match serde_json::from_value(serde_json::json!({"type":"audio","data":data,"mimeType":"audio/wav"})){Ok(audio)=>content.push(audio),Err(error)=>return CallToolResult::error(vec![Content::text(format!("audio_encoding_failed:{error}"))])}}
   CallToolResult::success(content)
  },Ok(Err(error))=>CallToolResult::error(vec![Content::text(format!("{error:#}"))]),Err(error)=>CallToolResult::error(vec![Content::text(format!("native_worker_failed:{error}"))])
 }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_screenshot_waits_only_for_input_that_was_just_sent() {
        // It used to wait one second every time.
        assert_eq!(settle_delay(None, None).unwrap(), Duration::ZERO);
        assert_eq!(settle_delay(None, Some(Duration::from_millis(100))).unwrap(), Duration::from_millis(200));
        assert_eq!(settle_delay(None, Some(Duration::from_secs(5))).unwrap(), Duration::ZERO);
        assert_eq!(settle_delay(Some(0), Some(Duration::ZERO)).unwrap(), Duration::ZERO);
        assert_eq!(settle_delay(Some(1000), None).unwrap(), Duration::from_secs(1));
        assert!(settle_delay(Some(5001), None).is_err());
    }

    #[test]
    fn an_input_action_is_remembered_even_when_it_fails() {
        let last = std::sync::Mutex::new(None);
        fn act(last: &std::sync::Mutex<Option<Instant>>) -> Result<()> {
            let _acted = MarkInput(last);
            Err(anyhow!("failed half way"))
        }
        assert!(act(&last).is_err());
        assert!(last.lock().unwrap().is_some());
    }

    #[test]
    fn a_refused_window_request_is_an_mcp_error_with_a_code() {
        let refused = window_result(Err(crate::outcome::Refusal::new(crate::outcome::Code::NeedsForeground, "m")));
        assert_eq!(refused.is_error, Some(true));
        let text = serde_json::to_value(&refused.content[0]).unwrap()["text"].as_str().unwrap().to_string();
        assert_eq!(serde_json::from_str::<serde_json::Value>(&text).unwrap(), serde_json::json!({"ok": false, "code": "needs_foreground", "message": "m", "sent": "no"}));
        assert_eq!(window_result(Ok((serde_json::json!({"ok": true}), None))).is_error, Some(false));
    }

    #[test]
    fn a_region_picture_says_how_to_turn_its_pixels_into_coordinates() {
        let picture = capture::CaptureResult { reported_width: 500, reported_height: 250, image: image::RgbaImage::new(500, 250), logical_width: 250, logical_height: 125 };
        assert_eq!(screenshot_meta(&picture, None), serde_json::json!({"image_width": 500, "image_height": 250}));
        let meta = screenshot_meta(&picture, Some([10, 20, 250, 125]));
        assert_eq!((&meta["region"], &meta["coordinates_per_pixel"]), (&serde_json::json!([10, 20, 250, 125]), &serde_json::json!([0.5, 0.5])));
    }

    #[test]
    fn global_input_never_claims_an_effect() {
        let result = global_result();
        assert_eq!((result["ok"].as_bool(), result["route"].as_str(), result["effect"].as_str()), (Some(true), Some("global_input"), Some("unverified")));
    }

    #[test]
    fn the_crosshair_marks_the_pointer_only_inside_the_picture() {
        let picture = capture::CaptureResult { image: image::RgbaImage::new(1, 1), reported_width: 500, reported_height: 250, logical_width: 1000, logical_height: 500 };
        assert_eq!(crosshair((200, 100), None, &picture), Some((100, 50)));
        assert_eq!(crosshair((-1, 100), None, &picture), None);
        assert_eq!(crosshair((1000, 100), None, &picture), None);
        let region = scaling::LogicalRegion { x: 100, y: 100, w: 250, h: 125 };
        assert_eq!(crosshair((150, 110), Some(region), &picture), Some((100, 20)));
        assert_eq!(crosshair((50, 110), Some(region), &picture), None);
    }
}
