"""Generate fictional sample invoices for demos and tests.

All companies, people and numbers here are made up.
Usage: python samples/make_samples.py [output_dir]
"""

from __future__ import annotations

import sys
from decimal import Decimal
from pathlib import Path

from reportlab.lib.pagesizes import A4
from reportlab.pdfgen import canvas

SAMPLES = [
    {
        "file": "acme_supplies.pdf",
        "header": ["Acme Office Supplies Ltd", "12 Example Street, Sampletown"],
        "meta": ["Invoice No: INV-2026-0142", "Invoice Date: 2026-12-01", "Due Date: 2026-12-31"],
        "items": [("A4 Paper Box", 10, "24.50"), ("Ballpoint Pens (50 pack)", 3, "12.00"),
                  ("Desk Organizer", 2, "18.75")],
        "tax_rate": "0.15", "tax_label": "VAT 15%", "money": "SAR {:,.2f}",
    },
    {
        "file": "northwind_cloud.pdf",
        "header": ["INVOICE", "From: Northwind Cloud Services"],
        "meta": ["Invoice # NW-88341", "Date: Dec 5, 2026", "Payment due: Jan 4, 2027"],
        "items": [("Cloud hosting - December", 1, "1,250.00"), ("Extra storage 500GB", 2, "45.00")],
        "tax_rate": "0.10", "tax_label": "Tax (10%)", "money": "${:,.2f}",
    },
    {
        "file": "bluefin_design.pdf",
        "header": ["Bluefin Design Studio", "Studio 4, Placeholder Lane"],
        "meta": ["Invoice Number: BF/2026/077", "Date: 15/11/2026", "Due: 15/12/2026"],
        "items": [("Logo design", 1, "800.00"), ("Brand guideline pages", 12, "35.00")],
        "tax_rate": "0.20", "tax_label": "VAT", "money": "EUR {:,.2f}",
    },
]


def money(fmt: str, value: Decimal) -> str:
    return fmt.format(value)


def draw_invoice(spec: dict, out: Path) -> None:
    c = canvas.Canvas(str(out), pagesize=A4)
    y = 800
    c.setFont("Helvetica-Bold", 16)
    for line in spec["header"]:
        c.drawString(50, y, line)
        c.setFont("Helvetica", 11)
        y -= 20
    y -= 10
    for line in spec["meta"]:
        c.drawString(50, y, line)
        y -= 16
    y -= 20
    c.setFont("Helvetica-Bold", 11)
    for x, label in ((50, "Description"), (330, "Qty"), (390, "Unit Price"), (480, "Amount")):
        c.drawString(x, y, label)
    c.setFont("Helvetica", 11)
    y -= 18
    subtotal = Decimal("0")
    for desc, qty, unit in spec["items"]:
        unit_d = Decimal(unit.replace(",", ""))
        amount = unit_d * qty
        subtotal += amount
        c.drawString(50, y, desc)
        c.drawString(330, y, str(qty))
        c.drawString(390, y, f"{unit_d:,.2f}")
        c.drawString(480, y, f"{amount:,.2f}")
        y -= 16
    tax = (subtotal * Decimal(spec["tax_rate"])).quantize(Decimal("0.01"))
    y -= 14
    fmt = spec["money"]
    for label, value in (("Subtotal", subtotal), (spec["tax_label"], tax), ("Total", subtotal + tax)):
        c.drawString(330, y, f"{label}: {money(fmt, value)}")
        y -= 16
    c.save()


def main(out_dir: str = "samples/pdfs") -> list[Path]:
    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)
    paths = []
    for spec in SAMPLES:
        path = out / spec["file"]
        draw_invoice(spec, path)
        paths.append(path)
    return paths


if __name__ == "__main__":
    for p in main(*sys.argv[1:]):
        print("wrote", p)
