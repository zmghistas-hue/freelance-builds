# Invoice Extractor

Turn a folder of PDF invoices into clean JSON and CSV, with a sanity check on every number.

## Problem

"Extract data from our PDF invoices into Excel/CSV" is one of the most repeated small jobs on
freelance boards. Finance and ops teams receive invoices from many vendors, each with its own
layout, and someone retypes vendor, invoice number, dates, totals and line items by hand.
Clients usually want:

- batch processing of a folder of PDFs
- the key header fields plus line items
- output they can open in Excel (CSV) or feed into another system (JSON / HTTP API)
- a way to know which results need a human look

## What it does

- Reads text-based PDFs with `pdfplumber` (optional Tesseract OCR for scanned pages).
- Extracts vendor, invoice number, invoice date, due date, currency, subtotal, tax, total and line items.
- Handles common formats: `1,234.56` and `1.234,56`, `$ / € / £` and ISO codes (USD, EUR, SAR, AED, EGP…),
  dates as `2026-12-01`, `15/11/2026`, `Dec 5, 2026`, `5 December 2026`.
- Validates the math: line items sum to the subtotal, subtotal + tax equals the total,
  due date is not before the invoice date.
- Gives every invoice a `confidence` score and a list of `issues`, so a reviewer only opens the flagged ones.
- Exposes the same pipeline as a CLI and as a FastAPI upload endpoint.

## Architecture

```
PDF ──► reader.py ──► parser.py ──► validate.py ──► export.py (JSON / CSV)
        pdfplumber     regex rules    math checks       └─► api.py (FastAPI /extract)
        (+ OCR opt.)   per field      + confidence      └─► cli.py (batch folder)
```

| Module | Role |
|---|---|
| `reader.py` | PDF → plain text; OCR fallback only for pages with no text layer |
| `parser.py` | Small, independent rules per field (amounts, dates, number, vendor, line items) |
| `validate.py` | Cross-checks numbers, computes `issues` and `confidence` |
| `pipeline.py` | Glues reader → parser → validator |
| `export.py` | `invoices.json`, `invoices.csv` (one row per invoice), `line_items.csv` |
| `cli.py` / `api.py` | Batch command line and HTTP API on top of the same pipeline |
| `config.py` | Settings from environment variables |

Design choices:

- **Rules over ML for v1.** Regex rules are transparent, fast and easy to extend per vendor. The parser takes
  plain text, so an OCR engine or an LLM step can be swapped in later without touching validation or export.
- **`Decimal` for money**, serialised as strings, so totals never drift by a cent.
- **Line items must prove themselves:** a row only counts if `qty × unit price = amount`, which filters out
  addresses and phone numbers that happen to contain numbers.
- **Validation is separate from parsing**, so "did we read it?" and "does it add up?" are reported independently.

## Stack

Python 3.10+, pdfplumber, FastAPI, Uvicorn, pytest. ReportLab only for generating demo invoices.

## How to run

```bash
python -m venv .venv && source .venv/bin/activate
pip install -r requirements-dev.txt
cp .env.example .env            # optional, defaults work

# 1. make three fictional demo invoices
python samples/make_samples.py

# 2. batch extract a folder
python -m invoice_extractor samples/pdfs --out output

# 3. or run the API
uvicorn invoice_extractor.api:app --reload
curl -F "file=@samples/pdfs/acme_supplies.pdf" http://127.0.0.1:8000/extract

# tests
pytest -q
```

`--min-confidence 0.9` makes the CLI exit with code 2 when any invoice needs review, which is handy in
scheduled jobs.

Scanned invoices: `pip install pytesseract`, install the `tesseract` binary, set `INVOICE_OCR_ENABLED=true`.

## Sample output

```
$ python -m invoice_extractor samples/pdfs --out output
OK  acme_supplies.pdf            INV-2026-0142  SAR     366.28  conf=1.00
OK  bluefin_design.pdf           BF/2026/077    EUR    1464.00  conf=1.00
OK  northwind_cloud.pdf          NW-88341       USD    1474.00  conf=1.00

3/3 invoices written to output/
```

```json
{
  "source": "northwind_cloud.pdf",
  "vendor": "Northwind Cloud Services",
  "invoice_number": "NW-88341",
  "invoice_date": "2026-12-05",
  "due_date": "2027-01-04",
  "currency": "USD",
  "subtotal": "1340.00",
  "tax": "134.00",
  "total": "1474.00",
  "line_items": [
    {"description": "Cloud hosting - December", "quantity": "1.00", "unit_price": "1250.00", "amount": "1250.00"},
    {"description": "Extra storage 500GB", "quantity": "2.00", "unit_price": "45.00", "amount": "90.00"}
  ],
  "issues": [],
  "confidence": 1.0
}
```

A broken invoice is flagged instead of silently passed:

```
CHK bad.pdf   GX-1001   USD   20.00  conf=0.85  (subtotal + tax 17.25 != total 20.00)
```

## Extending

- New vendor layout: add a label to `TOTAL_LABELS` / `SUBTOTAL_LABELS` or a new rule in `parser.py`, plus a test.
- Excel output: load `invoices.csv` with pandas and `to_excel`, or add an `export.write_xlsx`.
- Harder layouts: feed `reader.extract_text()` output to an LLM for the fields the rules miss, keep `validate.py`
  as the safety net.

All sample companies, addresses and numbers are fictional.
