from decimal import Decimal

import pytest

from invoice_extractor.parser import find_line_items, parse_amount, parse_date, parse_invoice
from invoice_extractor.validate import validate


@pytest.mark.parametrize("raw, expected", [
    ("1,234.56", "1234.56"),
    ("1.234,56", "1234.56"),
    ("$ 99", "99"),
    ("SAR 47.78", "47.78"),
    ("-12.50", "-12.50"),
    ("1 250,00", "1250.00"),
])
def test_parse_amount(raw, expected):
    assert parse_amount(raw) == Decimal(expected)


def test_parse_amount_rejects_text():
    assert parse_amount("n/a") is None


@pytest.mark.parametrize("text, dayfirst, expected", [
    ("Date: 2026-12-01", True, "2026-12-01"),
    ("Date: 15/11/2026", True, "2026-11-15"),
    ("Date: 03/04/2026", False, "2026-03-04"),
    ("Date: 11/15/2026", True, "2026-11-15"),  # month > 12 forces a swap
    ("Issued Dec 5, 2026", True, "2026-12-05"),
    ("Issued 5 December 2026", True, "2026-12-05"),
    ("no date here", True, None),
])
def test_parse_date(text, dayfirst, expected):
    assert parse_date(text, dayfirst) == expected


TEXT = """Globex Trading Co
Invoice No: GX-1001
Invoice Date: 01/12/2026
Due Date: 31/12/2026
VAT No: 300000000000003
Description Qty Unit Price Amount
Widget 4 2.50 10.00
Gadget 1 5.00 5.00
Subtotal: 15.00
VAT 15%: 2.25
Total: USD 17.25
"""


def test_parse_full_invoice():
    inv = validate(parse_invoice(TEXT, source="t.pdf"))
    assert inv.vendor == "Globex Trading Co"
    assert inv.invoice_number == "GX-1001"
    assert inv.invoice_date == "2026-12-01"
    assert inv.due_date == "2026-12-31"
    assert inv.currency == "USD"
    assert (inv.subtotal, inv.tax, inv.total) == (Decimal("15.00"), Decimal("2.25"), Decimal("17.25"))
    assert [i.description for i in inv.line_items] == ["Widget", "Gadget"]
    assert inv.issues == [] and inv.confidence == 1.0


def test_line_item_rejects_inconsistent_math():
    assert find_line_items(["Widget 4 2.50 99.00"]) == []


def test_validation_flags_wrong_total():
    inv = validate(parse_invoice(TEXT.replace("Total: USD 17.25", "Total: USD 20.00")))
    assert any("subtotal + tax" in i for i in inv.issues)
    assert inv.confidence < 1.0


def test_validation_flags_missing_fields():
    inv = validate(parse_invoice("Some random letter\nwith no invoice data"))
    assert "missing invoice_number" in inv.issues
    assert "missing total" in inv.issues
    assert inv.confidence <= 0.5


def test_to_dict_is_json_safe():
    import json

    data = parse_invoice(TEXT).to_dict()
    assert json.loads(json.dumps(data))["total"] == "17.25"
