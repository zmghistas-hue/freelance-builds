"""Batch command line: python -m invoice_extractor <pdf-or-folder> --out results/"""

from __future__ import annotations

import argparse
import logging
import sys
from pathlib import Path

from .export import write_csv, write_json
from .pipeline import extract_from_pdf


def collect_pdfs(target: Path) -> list[Path]:
    if target.is_file():
        return [target]
    return sorted(p for p in target.rglob("*") if p.suffix.lower() == ".pdf")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description="Extract structured data from PDF invoices.")
    ap.add_argument("input", type=Path, help="a PDF file or a folder of PDFs")
    ap.add_argument("--out", type=Path, default=Path("output"), help="output folder (default: output)")
    ap.add_argument("--min-confidence", type=float, default=0.0,
                    help="exit with code 2 if any invoice scores below this")
    args = ap.parse_args(argv)
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")

    pdfs = collect_pdfs(args.input)
    if not pdfs:
        print(f"No PDF files found in {args.input}", file=sys.stderr)
        return 1

    invoices = []
    for pdf in pdfs:
        try:
            invoices.append(extract_from_pdf(pdf))
        except Exception as exc:  # keep the batch going on one bad file
            logging.error("failed on %s: %s", pdf.name, exc)

    args.out.mkdir(parents=True, exist_ok=True)
    write_json(invoices, args.out / "invoices.json")
    write_csv(invoices, args.out / "invoices.csv", args.out / "line_items.csv")

    for inv in invoices:
        flag = "OK " if not inv.issues else "CHK"
        print(f"{flag} {inv.source:<28} {inv.invoice_number or '-':<14} "
              f"{inv.currency or ''} {inv.total or '-':>10}  conf={inv.confidence:.2f}"
              + (f"  ({'; '.join(inv.issues)})" if inv.issues else ""))
    print(f"\n{len(invoices)}/{len(pdfs)} invoices written to {args.out}/")

    low = [i for i in invoices if i.confidence < args.min_confidence]
    return 2 if low or len(invoices) < len(pdfs) else 0


if __name__ == "__main__":
    sys.exit(main())
