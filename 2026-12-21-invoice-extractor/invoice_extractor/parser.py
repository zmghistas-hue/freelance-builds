"""Rule-based parsing of invoice text into structured fields.

The parser works on plain text so it can be fed by pdfplumber, OCR, or
anything else. Every rule is a small, testable function.
"""

from __future__ import annotations

import re
from datetime import date
from decimal import Decimal, InvalidOperation

from .models import Invoice, LineItem

CURRENCY_SYMBOLS = {"$": "USD", "€": "EUR", "£": "GBP"}
CURRENCY_CODES = ("USD", "EUR", "GBP", "SAR", "AED", "EGP", "CAD", "AUD")

# A money amount: optional sign/symbol, digits with , or . separators.
AMOUNT_RE = r"-?[$€£]?\s?\d{1,3}(?:[,.\s]\d{3})*(?:[.,]\d{2})?|-?[$€£]?\s?\d+(?:[.,]\d{2})?"

INVOICE_NO_RE = re.compile(
    r"(?:invoice\s*(?:no\.?|number|num|#)|inv\s*(?:no\.?|#))\s*[:#]?\s*([A-Z0-9][A-Z0-9\-/]{2,})",
    re.IGNORECASE,
)
DATE_PATTERNS = [
    (re.compile(r"\b(\d{4})-(\d{1,2})-(\d{1,2})\b"), "ymd"),
    (re.compile(r"\b(\d{1,2})[/.](\d{1,2})[/.](\d{4})\b"), "numeric"),
    (re.compile(r"\b([A-Za-z]{3,9})\.?\s+(\d{1,2}),?\s+(\d{4})\b"), "mdy_text"),
    (re.compile(r"\b(\d{1,2})\s+([A-Za-z]{3,9})\.?,?\s+(\d{4})\b"), "dmy_text"),
]
MONTHS = {m.lower(): i for i, m in enumerate(
    ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"], start=1
)}

TOTAL_LABELS = ("grand total", "amount due", "balance due", "total due", "total")
SUBTOTAL_LABELS = ("subtotal", "sub-total", "sub total", "net amount")
TAX_LABELS = ("vat", "tax", "gst")
LINE_ITEM_RE = re.compile(
    r"^(?P<desc>[A-Za-z][^\n]*?)\s+(?P<qty>\d+(?:[.,]\d+)?)\s+(?P<unit>" + AMOUNT_RE + r")\s+(?P<amount>"
    + AMOUNT_RE + r")\s*$"
)
SKIP_ITEM_WORDS = ("total", "subtotal", "tax", "vat", "gst", "balance", "amount due", "description")


# --------------------------------------------------------------------- helpers
def parse_amount(raw: str) -> Decimal | None:
    """Parse '1,234.56', '1.234,56', '$ 99', '-12.50' into a Decimal."""
    s = re.sub(r"[^\d,.\-]", "", raw)
    if not s or not re.search(r"\d", s):
        return None
    negative = s.startswith("-")
    s = s.lstrip("-")
    if "," in s and "." in s:
        # whichever separator comes last is the decimal mark
        if s.rfind(",") > s.rfind("."):
            s = s.replace(".", "").replace(",", ".")
        else:
            s = s.replace(",", "")
    elif "," in s:
        head, _, tail = s.rpartition(",")
        s = f"{head.replace(',', '')}.{tail}" if len(tail) == 2 else s.replace(",", "")
    try:
        value = Decimal(s)
    except InvalidOperation:
        return None
    return -value if negative else value


def parse_date(text: str, dayfirst: bool = True) -> str | None:
    """Return the first date found in ``text`` as ISO 'YYYY-MM-DD'."""
    for pattern, kind in DATE_PATTERNS:
        m = pattern.search(text)
        if not m:
            continue
        a, b, c = m.groups()
        try:
            if kind == "ymd":
                d = date(int(a), int(b), int(c))
            elif kind == "numeric":
                day, month = (int(a), int(b)) if dayfirst else (int(b), int(a))
                if month > 12:  # unambiguous: swap
                    day, month = month, day
                d = date(int(c), month, day)
            elif kind == "mdy_text":
                d = date(int(c), MONTHS[a[:3].lower()], int(b))
            else:
                d = date(int(c), MONTHS[b[:3].lower()], int(a))
        except (ValueError, KeyError):
            continue
        return d.isoformat()
    return None


def _labelled_line(lines: list[str], labels: tuple[str, ...], exclude: tuple[str, ...] = ()) -> str | None:
    """Last line whose start matches one of ``labels`` (totals sit at the bottom)."""
    found = None
    for line in lines:
        low = line.lower().strip()
        if any(x in low for x in exclude):
            continue
        if any(low.startswith(label) for label in labels):
            found = line
    return found


def _amount_on(line: str | None) -> Decimal | None:
    if not line:
        return None
    amounts = re.findall(AMOUNT_RE, line)
    # skip percentages like "VAT 15%"
    amounts = [a for a in amounts if not re.search(re.escape(a.strip()) + r"\s*%", line)]
    return parse_amount(amounts[-1]) if amounts else None


# ---------------------------------------------------------------- field rules
def find_invoice_number(text: str) -> str | None:
    m = INVOICE_NO_RE.search(text)
    return m.group(1) if m else None


def find_dates(lines: list[str], dayfirst: bool = True) -> tuple[str | None, str | None]:
    invoice_date = due_date = None
    for line in lines:
        low = line.lower()
        if due_date is None and ("due" in low or "payment by" in low):
            due_date = parse_date(line, dayfirst)
        elif invoice_date is None and ("date" in low or "issued" in low):
            invoice_date = parse_date(line, dayfirst)
    if invoice_date is None:  # fall back to the first date anywhere
        for line in lines:
            if "due" not in line.lower() and (d := parse_date(line, dayfirst)):
                invoice_date = d
                break
    return invoice_date, due_date


def find_currency(text: str) -> str | None:
    for code in CURRENCY_CODES:
        if re.search(rf"\b{code}\b", text):
            return code
    for symbol, code in CURRENCY_SYMBOLS.items():
        if symbol in text:
            return code
    return None


def find_vendor(lines: list[str]) -> str | None:
    for i, line in enumerate(lines):
        m = re.match(r"^\s*(?:from|vendor|seller|supplier)\s*:\s*(.+)$", line, re.IGNORECASE)
        if m:
            return m.group(1).strip() or (lines[i + 1].strip() if i + 1 < len(lines) else None)
    for line in lines:  # otherwise the first meaningful header line
        clean = line.strip()
        if clean and not re.fullmatch(r"(tax\s+)?invoice", clean, re.IGNORECASE):
            return clean
    return None


def find_line_items(lines: list[str]) -> list[LineItem]:
    items: list[LineItem] = []
    for line in lines:
        low = line.lower()
        if any(word in low for word in SKIP_ITEM_WORDS):
            continue
        m = LINE_ITEM_RE.match(line.strip())
        if not m:
            continue
        qty = parse_amount(m["qty"])
        unit = parse_amount(m["unit"])
        amount = parse_amount(m["amount"])
        if None in (qty, unit, amount):
            continue
        # sanity check: qty * unit should match the line amount (1 cent tolerance)
        if abs(qty * unit - amount) > Decimal("0.01"):
            continue
        items.append(LineItem(m["desc"].strip(), qty, unit, amount))
    return items


# ------------------------------------------------------------------- entry
def parse_invoice(text: str, source: str = "", dayfirst: bool = True) -> Invoice:
    """Parse raw invoice text into an :class:`Invoice` (not yet validated)."""
    lines = [ln for ln in text.splitlines() if ln.strip()]
    invoice_date, due_date = find_dates(lines, dayfirst)
    return Invoice(
        source=source,
        vendor=find_vendor(lines),
        invoice_number=find_invoice_number(text),
        invoice_date=invoice_date,
        due_date=due_date,
        currency=find_currency(text),
        subtotal=_amount_on(_labelled_line(lines, SUBTOTAL_LABELS)),
        tax=_amount_on(_labelled_line(lines, TAX_LABELS, exclude=("vat no", "tax id", "vat number", "tax number"))),
        total=_amount_on(_labelled_line(lines, TOTAL_LABELS, exclude=SUBTOTAL_LABELS)),
        line_items=find_line_items(lines),
    )

