"""Build the Go helper once for local Python test runs."""
import atexit
import os
import shutil
import subprocess
import tempfile
from pathlib import Path


def ensure_helper():
    if os.environ.get("MITA_HELPER_BIN"):
        return
    go = shutil.which("go")
    if go is None:
        raise RuntimeError("Install Go or set MITA_HELPER_BIN to a built mita/helper binary")
    source = Path(__file__).resolve().parents[1] / "mita" / "helper"
    out = tempfile.mkdtemp(prefix="mita-helper-")
    atexit.register(shutil.rmtree, out, ignore_errors=True)
    binary = os.path.join(out, "mita-helper")
    subprocess.run([go, "build", "-o", binary, "."], cwd=source, check=True)
    os.environ["MITA_HELPER_BIN"] = binary
