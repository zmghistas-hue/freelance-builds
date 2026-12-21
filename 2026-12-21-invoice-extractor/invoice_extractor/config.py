"""Settings read from environment variables (see .env.example)."""

from __future__ import annotations

import os
from dataclasses import dataclass


def _flag(name: str, default: bool) -> bool:
    return os.getenv(name, str(default)).strip().lower() in {"1", "true", "yes", "on"}


@dataclass(frozen=True)
class Settings:
    ocr_enabled: bool = False
    dayfirst: bool = True
    max_upload_mb: int = 10

    @classmethod
    def from_env(cls) -> "Settings":
        return cls(
            ocr_enabled=_flag("INVOICE_OCR_ENABLED", False),
            dayfirst=_flag("INVOICE_DAYFIRST", True),
            max_upload_mb=int(os.getenv("INVOICE_MAX_UPLOAD_MB", "10")),
        )
