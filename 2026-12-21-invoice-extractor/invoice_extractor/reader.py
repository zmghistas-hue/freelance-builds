"""Turn a PDF into plain text, with an optional OCR fallback for scans."""

from __future__ import annotations

import io
import logging
from pathlib import Path
from typing import BinaryIO

import pdfplumber

log = logging.getLogger(__name__)

PdfSource = str | Path | bytes | BinaryIO


def _open(source: PdfSource):
    if isinstance(source, bytes):
        return pdfplumber.open(io.BytesIO(source))
    return pdfplumber.open(source)


def extract_text(source: PdfSource, ocr: bool = False) -> str:
    """Return the text of every page, joined by newlines.

    Text-based PDFs are read directly. If a page has no text layer and
    ``ocr`` is True, the page is rendered and passed to Tesseract
    (needs the optional ``pytesseract`` package and the tesseract binary).
    """
    pages: list[str] = []
    with _open(source) as pdf:
        for page in pdf.pages:
            text = page.extract_text() or ""
            if not text.strip() and ocr:
                text = _ocr_page(page)
            pages.append(text)
    return "\n".join(pages)


def _ocr_page(page) -> str:
    try:
        import pytesseract  # optional dependency
    except ImportError:
        log.warning("OCR requested but pytesseract is not installed; skipping page")
        return ""
    image = page.to_image(resolution=300).original
    return pytesseract.image_to_string(image)
