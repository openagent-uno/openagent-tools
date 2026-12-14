import {execFile} from 'node:child_process';
import type {WebAttachment} from './types.js';

// Keep the fixed helper in the compiled package. Untrusted bytes arrive on
// stdin only. Never materialize ZIP paths or follow relationships in a file.
const parser = String.raw`
import io, re, resource, sys, zipfile
from xml.etree import ElementTree as xml

MB = 1024 * 1024
resource.setrlimit(resource.RLIMIT_CPU, (2, 2))
if sys.platform.startswith('linux'):
    resource.setrlimit(resource.RLIMIT_AS, (192 * MB, 192 * MB))

class SafeTree(xml.TreeBuilder):
    depth = nodes = 0

    def doctype(self, *args):
        raise ValueError("DTD")

    def start(self, tag, attrs):
        self.depth += 1
        self.nodes += 1
        if self.depth > 64 or self.nodes > 100000:
            raise ValueError("XML complexity")
        return super().start(tag.rpartition('}')[2], attrs)

    def end(self, tag):
        self.depth -= 1
        return super().end(tag.rpartition('}')[2])

def content(archive, kind):
    entries = archive.infolist()
    if len(entries) > 1024 or len({e.filename for e in entries}) != len(entries):
        raise ValueError("ZIP directory")
    remaining = 16 * MB

    def part(name):
        nonlocal remaining
        info = archive.getinfo(name)
        if (info.flag_bits & 1 or info.compress_type not in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED)
                or info.file_size > min(remaining, 8 * MB, info.compress_size * 200)):
            raise ValueError("Part limit")
        remaining -= info.file_size
        with archive.open(info) as stream:
            return xml.parse(stream, parser=xml.XMLParser(target=SafeTree())).getroot()

    def numbered(prefix):
        found = []
        for entry in entries:
            match = re.fullmatch(prefix + r'([0-9]{1,5})\.xml', entry.filename)
            if match:
                found.append((int(match[1]), entry.filename))
        for _, name in sorted(found):
            yield part(name)

    def runs(node):
        return ''.join(t.text or '' for t in node.iter('t'))

    line = ''
    if kind == 'xlsx':
        shared = []
        if 'xl/sharedStrings.xml' in archive.namelist():
            shared = [runs(item) for item in part('xl/sharedStrings.xml').findall('si')]
        for sheet in numbered('xl/worksheets/sheet'):
            for row in sheet.iter('row'):
                separator = line
                for cell in row.findall('c'):
                    value = cell.findtext('v', '')
                    if cell.get('t') == 's':
                        if not re.fullmatch('[0-9]{1,6}', value):
                            raise ValueError("String reference")
                        value = shared[int(value)]
                    elif cell.get('t') == 'inlineStr':
                        value = runs(cell)
                    yield separator + value
                    separator = '\t'
                line = '\n'
    elif kind in ('docx', 'pptx'):
        parts = [part('word/document.xml')] if kind == 'docx' else numbered('ppt/slides/slide')
        for root in parts:
            for p in root.iter('p'):
                yield line + runs(p)
                line = '\n'
    else:
        for p in part('content.xml').iter():
            if p.tag in ('p', 'h'):
                yield line + ''.join(p.itertext())
                line = '\n'

data = sys.stdin.buffer.read(10 * MB + 1)
if len(data) > 10 * MB:
    raise ValueError("File limit")
limit = int(sys.argv[2]) + 1
out = io.StringIO()
with zipfile.ZipFile(io.BytesIO(data)) as archive:
    for fragment in content(archive, sys.argv[1]):
        out.write(fragment[:limit - out.tell()])
        if out.tell() >= limit:
            break
sys.stdout.buffer.write(out.getvalue().encode('utf-8'))
`;

export async function officeText(file: WebAttachment, maxChars: number, signal: AbortSignal) {
  signal.throwIfAborted();
  const kind = /\.(docx|xlsx|pptx|odt|ods|odp)$/i.exec(file.filename ?? '')?.[1].toLowerCase();
  if (!kind || file.data.length > 4 * Math.ceil(10 * 1024 * 1024 / 3)) return {};
  const limit = Math.min(maxChars, 48000);
  const output = await new Promise<string>(resolve => {
    const child = execFile('python3', ['-I', '-S', '-c', parser, kind, String(limit)], {
      env: {PATH: process.env.PATH}, timeout: 4000, killSignal: 'SIGKILL',
      maxBuffer: 256 * 1024, signal, encoding: 'utf8',
    }, (error, stdout) => resolve(error ? '' : stdout));
    child.stdin?.on('error', () => {});
    child.stdin?.end(Buffer.from(file.data, 'base64'));
  });
  signal.throwIfAborted();
  const text = output.slice(0, limit).replace(/[\uD800-\uDBFF]$/, '').trim();
  return text ? {text, truncated: output.length > limit} : {};
}
