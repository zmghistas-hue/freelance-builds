import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / "samples"))


@pytest.fixture(scope="session")
def sample_pdfs(tmp_path_factory):
    import make_samples

    out = tmp_path_factory.mktemp("pdfs")
    return {p.name: p for p in make_samples.main(str(out))}
