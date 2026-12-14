export type WebName = 'web_search' | 'web_images' | 'web_fetch' | 'web_browser';
export type WebPath = 'search' | 'read' | 'browser' | 'operator';
export type WebErrorCode = 'invalid-args' | 'unavailable' | 'refused' | 'conflict' | 'limited' | 'source_refused';
export interface WebScope { tenant: string; principal: string; session: string }
export type WebRequest = <Result = Record<string, unknown>>(
  path: WebPath, token: string, scope: WebScope, args: object, signal?: AbortSignal,
) => Promise<Result>;
export class WebAccessError extends Error {
  readonly code: WebErrorCode;
  constructor(code: WebErrorCode);
}
export const WEB_HINT: string;
export function webResearchHint(): string;
export const WEB_SPECS: ReadonlyArray<{ name: WebName; description: string; inputSchema: Record<string, unknown> }>;
export const WEB_TOOLS: ReadonlySet<string>;
export function webToolPath(name: WebName): Exclude<WebPath, 'operator'>;
export function requestArgs(name: WebName, args: Record<string, unknown>): Record<string, unknown>;
export function webOrigin(raw: unknown): string | null;
export function isWebToken(token: unknown): token is string;
export function createWebRequest(origin: string, fetcher?: typeof fetch): WebRequest;
export function readBoundedText(response: Response, charset: string, maxBytes: number): Promise<{ text: string; truncated: boolean }>;
export function documentPassages(text: string, question?: string): { excerpt: string; passages: string[]; page?: number };
export interface PdfPageEvidence { readonly url: string; readonly page?: number }
export function annotatePdfPage(answer: string, question: string, evidence: readonly PdfPageEvidence[]): string;
export interface WebReplyFileRef { readonly id: string; readonly name: string; readonly mediaType: string; readonly size: number }
export interface WebReplyFiles {
  admit(attachment: unknown): WebReplyFileRef | undefined;
  resolve(id: string): (WebReplyFileRef & { sha256: string; bytes: Uint8Array }) | undefined;
}
export function createWebReplyFiles(): WebReplyFiles;
