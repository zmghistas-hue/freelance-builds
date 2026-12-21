"""Cross-check extracted numbers and score how trustworthy a result is."""

from __future__ import annotations

from decimal import Decimal

from .models import Invoice

TOLERANCE = Decimal("0.02")
REQUIRED = ("vendor", "invoice_number", "invoice_date", "total")


def validate(invoice: Invoice) -> Invoice:
    """Fill ``invoice.issues`` and ``invoice.confidence`` in place and return it."""
    issues: list[str] = []

    for name in REQUIRED:
        if getattr(invoice, name) in (None, ""):
            issues.append(f"missing {name}")

    if invoice.line_items and invoice.subtotal is not None:
        lines_sum = sum((i.amount for i in invoice.line_items), Decimal("0"))
        if abs(lines_sum - invoice.subtotal) > TOLERANCE:
            issues.append(f"line items sum {lines_sum:.2f} != subtotal {invoice.subtotal:.2f}")

    if None not in (invoice.subtotal, invoice.tax, invoice.total):
        expected = invoice.subtotal + invoice.tax
        if abs(expected - invoice.total) > TOLERANCE:
            issues.append(f"subtotal + tax {expected:.2f} != total {invoice.total:.2f}")

    if invoice.due_date and invoice.invoice_date and invoice.due_date < invoice.invoice_date:
        issues.append("due date is before invoice date")

    found = sum(getattr(invoice, n) not in (None, "") for n in REQUIRED)
    score = found / len(REQUIRED)
    score -= 0.15 * sum("!=" in i or "before" in i for i in issues)
    invoice.issues = issues
    invoice.confidence = round(max(0.0, min(1.0, score)), 2)
    return invoice
