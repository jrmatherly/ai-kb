import io
import logging

from markitdown import ArchiveLimits, MarkItDown, PdfLimits

from docreader.config import CONFIG
from docreader.models.document import Document
from docreader.parser.base_parser import BaseParser
from docreader.parser.chain_parser import PipelineParser
from docreader.parser.concurrency import parser_worker_limit
from docreader.parser.docx_merge import fill_vertical_merged_cells_docx
from docreader.parser.markdown_parser import MarkdownParser
from docreader.parser.ppt_convert import normalize_ppt_bytes
from docreader.parser.pptx_media import (
    attach_pptx_media_to_markdown,
    markdown_needs_pptx_media_attach,
)
from docreader.parser.xlsx_repair import (
    sanitize_xlsx_styles,
    strip_unreadable_ranges_xlsx,
)

logger = logging.getLogger(__name__)

_MIB = 1024 * 1024

# markitdown's defaults refuse documents within our upload limit: photos over
# 32 MiB, blank areas of a screenshot (over 100:1) and PDFs over about 1M
# characters, which it counts twice. The byte limits still stop a zip bomb, so
# the ratio is set above what deflate can reach (1032:1).
_ARCHIVE_LIMITS = ArchiveLimits(
    max_member_bytes=256 * _MIB,
    max_total_bytes=1024 * _MIB,
    max_compression_ratio=1100.0,
)
_PDF_LIMITS = PdfLimits(
    max_input_bytes=max(128 * _MIB, CONFIG.grpc_max_file_size_mb),
    max_total_chars=20_000_000,
)


class StdMarkitdownParser(BaseParser):
    """
    Standard MarkItDown Parser Wrapper

    This parser uses the markitdown library to convert various document formats
    (docx, pptx, pdf, etc.) into text/markdown.
    """

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.markitdown = MarkItDown(
            archive_limits=_ARCHIVE_LIMITS, pdf_limits=_PDF_LIMITS
        )

    def parse_into_text(self, content: bytes) -> Document:
        """
        Parses content using MarkItDown.
        Uses self.file_type (inherited from BaseParser) to hint the stream format.
        """
        ext = self.file_type
        ft = (ext or "").lstrip(".").lower()
        pptx_bytes: bytes | None = None
        if ft in ("ppt", "pptx"):
            content, ext = normalize_ppt_bytes(content, ft)
            pptx_bytes = content
            ft = "pptx"
        elif ft == "docx":
            content = fill_vertical_merged_cells_docx(content)
        elif ft in ("xlsx", "xlsm"):
            # MarkItDown reads spreadsheets through pandas/openpyxl, so the
            # ranges openpyxl cannot parse (#3599) and the non-conforming
            # styles.xml fills (#3637) that break the builtin ExcelParser break
            # this engine too. Strip the ranges first: the fill repair alone
            # would still leave the range TypeError. Both passes return None
            # for clean workbooks.
            readable = strip_unreadable_ranges_xlsx(content)
            if readable is not None:
                content = readable
            sanitized = sanitize_xlsx_styles(content)
            if sanitized is not None:
                content = sanitized
        if ext and not ext.startswith("."):
            ext = "." + ext

        data_uris = True
        with parser_worker_limit("markitdown", CONFIG.markitdown_max_workers):
            try:
                result = self._convert_markitdown(content, ext, keep_data_uris=True)
            except Exception:
                data_uris = False
                logger.warning(
                    "MarkItDown failed with embedded images for %s; retrying without data URIs",
                    ft or ext,
                )
                result = self._convert_markitdown(content, ext, keep_data_uris=False)

        text = result.text_content
        images: dict[str, str] = {}
        # Inlined data URIs are left in place: the MarkdownParser stage that
        # follows this parser in MarkitdownParser extracts them.
        if pptx_bytes is not None and markdown_needs_pptx_media_attach(text):
            text, images = attach_pptx_media_to_markdown(
                text, pptx_bytes, data_uris=data_uris
            )
        return Document(content=text, images=images)

    def _convert_markitdown(
        self, content: bytes, ext: str | None, *, keep_data_uris: bool
    ):
        return self.markitdown.convert(
            io.BytesIO(content),
            file_extension=ext,
            keep_data_uris=keep_data_uris,
        )


class MarkitdownParser(PipelineParser):
    _parser_cls = (StdMarkitdownParser, MarkdownParser)
