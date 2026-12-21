import csv
import json

import pytest
from fastapi.testclient import TestClient

from invoice_extractor import extract_from_pdf
from invoice_extractor.api import app
from invoice_extractor.cli import main

EXPECTED = {
    "acme_supplies.pdf": ("INV-2026-0142", "2026-12-01", "SAR", "366.28", 3),
    "northwind_cloud.pdf": ("NW-88341", "2026-12-05", "USD", "1474.00", 2),
    "bluefin_design.pdf": ("BF/2026/077", "2026-11-15", "EUR", "1464.00", 2),
}


@pytest.mark.parametrize("name", EXPECTED)
def test_extract_sample_pdfs(sample_pdfs, name):
    inv = extract_from_pdf(sample_pdfs[name]).to_dict()
    number, date, currency, total, n_items = EXPECTED[name]
    assert (inv["invoice_number"], inv["invoice_date"], inv["currency"], inv["total"]) == (
        number, date, currency, total)
    assert len(inv["line_items"]) == n_items
    assert inv["issues"] == []


def test_cli_writes_outputs(sample_pdfs, tmp_path):
    folder = next(iter(sample_pdfs.values())).parent
    assert main([str(folder), "--out", str(tmp_path), "--min-confidence", "0.9"]) == 0
    assert len(json.loads((tmp_path / "invoices.json").read_text())) == 3
    with (tmp_path / "line_items.csv").open() as f:
        assert len(list(csv.DictReader(f))) == 7


client = TestClient(app)


def test_health():
    assert client.get("/health").json()["status"] == "ok"


def test_api_extract(sample_pdfs):
    pdf = sample_pdfs["northwind_cloud.pdf"].read_bytes()
    r = client.post("/extract", files={"file": ("nw.pdf", pdf, "application/pdf")})
    assert r.status_code == 200
    body = r.json()
    assert body["vendor"] == "Northwind Cloud Services"
    assert body["due_date"] == "2027-01-04"


def test_api_rejects_non_pdf():
    r = client.post("/extract", files={"file": ("x.txt", b"hello", "text/plain")})
    assert r.status_code == 415
