import {execFile} from 'node:child_process';

// Keep parsing out of the API process. An unavailable parser, scanned document
// or password-protected file still has its original attachment.
export async function pdfText(data: string, maxChars: number, signal: AbortSignal) {
  signal.throwIfAborted();
  const output = await new Promise<string>(resolve => {
    const child = execFile('pdftotext', ['-enc', 'UTF-8', '-l', '32', '-', '-'], {
      env: {PATH: process.env.PATH}, timeout: 4000, killSignal: 'SIGKILL',
      maxBuffer: 512 * 1024, signal, encoding: 'utf8',
    }, (error, stdout) => resolve(error ? '' : stdout.trim()));
    child.stdin?.on('error', () => {}); // Parser can refuse the input before EOF.
    child.stdin?.end(Buffer.from(data, 'base64'));
  });
  signal.throwIfAborted();
  return {text: output.slice(0, maxChars), truncated: output.length > maxChars};
}
