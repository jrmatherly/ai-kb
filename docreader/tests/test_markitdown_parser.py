import io
import struct
import unittest

from docx import Document

from docreader.parser.markitdown_parser import MarkitdownParser


def _blank_bmp(width: int, height: int) -> bytes:
    size = width * height * 3
    return (
        struct.pack("<2sIHHI", b"BM", 54 + size, 0, 0, 54)
        + struct.pack("<IiiHHIIiiII", 40, width, height, 1, 24, 0, size, 2835, 2835, 0, 0)
        + b"\xff" * size
    )


class TestMarkitdownLimits(unittest.TestCase):
    def test_docx_with_a_large_compressible_screenshot_parses(self):
        # 40 MB unpacked at about 1000:1, over both defaults of markitdown's
        # ArchiveLimits, in a file far below the upload limit.
        docx = Document()
        docx.add_heading("Report", level=1)
        docx.add_picture(io.BytesIO(_blank_bmp(4000, 3334)))
        buffer = io.BytesIO()
        docx.save(buffer)
        self.assertLess(len(buffer.getvalue()), 1024 * 1024)

        result = MarkitdownParser(file_name="a.docx", file_type="docx").parse_into_text(
            buffer.getvalue()
        )

        self.assertIn("# Report", result.content)
        self.assertEqual(len(result.images), 1)


if __name__ == "__main__":
    unittest.main()
