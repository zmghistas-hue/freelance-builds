"""HTTP API: upload a PDF, get JSON back.

Run with:  uvicorn invoice_extractor.api:app --reload
"""

from __future__ import annotations

from fastapi import FastAPI, File, HTTPException, UploadFile

from . import __version__
from .config import Settings
from .pipeline import extract_from_pdf

settings = Settings.from_env()
app = FastAPI(title="Invoice Extractor", version=__version__)


@app.get("/health")
def health() -> dict:
    return {"status": "ok", "version": __version__, "ocr_enabled": settings.ocr_enabled}


@app.post("/extract")
async def extract(file: UploadFile = File(...)) -> dict:
    data = await file.read()
    if len(data) > settings.max_upload_mb * 1024 * 1024:
        raise HTTPException(413, f"file larger than {settings.max_upload_mb} MB")
    if not data.startswith(b"%PDF"):
        raise HTTPException(415, "upload must be a PDF")
    try:
        invoice = extract_from_pdf(data, name=file.filename or "upload.pdf", settings=settings)
    except Exception as exc:
        raise HTTPException(422, f"could not read PDF: {exc}") from exc
    return invoice.to_dict()
