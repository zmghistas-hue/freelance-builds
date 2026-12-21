"""Write results to JSON and CSV."""

from __future__ import annotations

import csv
import json
from pathlib import Path

from .models import Invoice

SUMMARY_FIELDS = [
    "source", "vendor", "invoice_number", "invoice_date", "due_date",
    "currency", "subtotal", "tax", "total", "line_count", "confidence", "issues",
]
ITEM_FIELDS = ["source", "invoice_number", "description", "quantity", "unit_price", "amount"]


def write_json(invoices: list[Invoice], path: Path) -> None:
    path.write_text(json.dumps([i.to_dict() for i in invoices], indent=2, ensure_ascii=False), encoding="utf-8")


def write_csv(invoices: list[Invoice], summary_path: Path, items_path: Path) -> None:
    with summary_path.open("w", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=SUMMARY_FIELDS)
        w.writeheader()
        for inv in invoices:
            d = inv.to_dict()
            w.writerow({
                **{k: d.get(k) for k in SUMMARY_FIELDS if k in d},
                "line_count": len(inv.line_items),
                "issues": "; ".join(inv.issues),
            })
    with items_path.open("w", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=ITEM_FIELDS)
        w.writeheader()
        for inv in invoices:
            for item in inv.to_dict()["line_items"]:
                w.writerow({"source": inv.source, "invoice_number": inv.invoice_number, **item})
