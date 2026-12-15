"""The same untrusted reply-file corpus must work in both public adapters."""
import base64
import io
import json
import shutil
import subprocess
import sys
import unittest
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "packages/web-client-python/src"))
from openagent_web.delivery import offer_file, public_result


def office(part, macro=False):
    data = io.BytesIO()
    with zipfile.ZipFile(data, "w") as archive:
        archive.writestr(part, "<document/>")
        if macro:
            archive.writestr("vbaProject.bin", "ignored")
    return data.getvalue()


class ReplyFiles(unittest.TestCase):
    def check_adapters(self, cases):
        requests = [{"mimeType": mime, "filename": "file." + ext,
                     "data": base64.b64encode(data).decode()} for mime, ext, data, _ in cases]
        script = """
        const { createWebReplyFiles } = require('./packages/web-client-node');
        const input = JSON.parse(require('node:fs').readFileSync(0, 'utf8'));
        console.log(JSON.stringify(input.map(attachment => {
          const turn = createWebReplyFiles();
          const ref = turn.admit(attachment);
          if (!ref) return null;
          const file = turn.resolve(ref.id);
          return [file.mediaType, file.name, file.bytes.toString('base64')];
        })));
        """
        node = json.loads(subprocess.check_output(["node", "-e", script], cwd=ROOT,
                                                  input=json.dumps(requests).encode()))
        for req, case, result in zip(requests, cases, node, strict=True):
            with self.subTest(mime=case[0], length=len(case[2]), admitted=case[3]):
                expected = [req["mimeType"], req["filename"], req["data"]] if case[3] else None
                offered = offer_file(public_result({"attachment": req}), req)
                block = offered.get("content", [None])[0]
                python = None if not block else [block["resource"]["mimeType"],
                    block["_meta"]["openagent/file-delivery"]["filename"], block["resource"]["blob"]]
                self.assertEqual([result, python], [expected, expected])

    def test_documents(self):
        types = [("application/vnd.oasis.opendocument." + name, ext, "content.xml") for name, ext in
                 (("text", "odt"), ("spreadsheet", "ods"), ("presentation", "odp"))]
        types += [("application/vnd.openxmlformats-officedocument." + name, ext, part)
                  for name, ext, part in (("wordprocessingml.document", "docx", "word/document.xml"),
                                          ("spreadsheetml.sheet", "xlsx", "xl/workbook.xml"),
                                          ("presentationml.presentation", "pptx", "ppt/presentation.xml"))]
        cases = [("application/pdf", "pdf", b"%PDF-1.7\n%%EOF", True),
                 ("application/pdf", "pdf", b"%PDF-1.7\n", False),
                 ("image/gif", "gif", b"GIF8bad", False)]
        for mime, ext, part in types:
            doc = office(part)
            cases.extend([(mime, ext, doc, True), (mime, ext, doc[:-22], False),
                          (mime, ext, office("unrelated.txt"), False), (mime, ext, office(part, True), False)])
        self.check_adapters(cases)

    @unittest.skipUnless(shutil.which("ffmpeg"), "ffmpeg needed for encoded samples")
    def test_audio_video(self):
        def encode(source, *options):
            return subprocess.check_output(["ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", source,
                                            "-t", "0.2", "-threads", "1", *options, "pipe:1"])
        music = encode("sine=frequency=300", "-f", "mp3")
        movie = encode("color=size=32x32", "-movflags", "empty_moov+frag_keyframe", "-f", "mp4")
        self.check_adapters([("audio/mpeg", "mp3", music, True), ("video/mp4", "mp4", movie, True),
                             ("video/mp4", "mp4", music, False), ("audio/mpeg", "mp3", movie, False),
                             ("audio/mpeg", "mp3", music[:20], False), ("video/mp4", "mp4", movie[:40], False)])


if __name__ == "__main__":
    unittest.main()
