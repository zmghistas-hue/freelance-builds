"""PDF in, validated Invoice out."""

from __future__ import annotations

from pathlib import Path

from .config import Settings
from .models import Invoice
from .parser import parse_invoice
from .reader import PdfSource, extract_text
from .validate import validate


def extract_from_pdf(source: PdfSource, name: str | None = None, settings: Settings | None = None) -> Invoice:
    settings = settings or Settings.from_env()
    if name is None:
        name = Path(source).name if isinstance(source, (str, Path)) else "upload.pdf"
    text = extract_text(source, ocr=settings.ocr_enabled)
    invoice = parse_invoice(text, source=name, dayfirst=settings.dayfirst)
    return validate(invoice)
