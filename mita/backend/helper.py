import json
import os
import subprocess


HELPER_BIN_DEFAULT = "/usr/local/bin/mita-helper"
_run = subprocess.run
TIMEOUT = 600


def helper_bin():
    return os.environ.get("MITA_HELPER_BIN") or HELPER_BIN_DEFAULT


def run(command, payload):
    try:
        done = _run([helper_bin(), command], input=json.dumps(payload).encode(),
                              capture_output=True, timeout=TIMEOUT, check=False)
    except (OSError, subprocess.TimeoutExpired):
        raise OSError("The Mita helper did not run. Check the Mita image.") from None
    try:
        answer = json.loads(done.stdout)
    except ValueError:
        answer = None
    if not isinstance(answer, dict):
        print(f"[web] mita-helper {command} failed: {done.stderr.decode(errors='replace')[:500]}", flush=True)
        raise OSError("The Mita helper failed. Check the Mita logs.")
    if done.returncode == 0:
        return answer.get("result")
    error = str(answer.get("error", f"{command} failed"))
    raise ValueError(error) if answer.get("kind") == "invalid" else OSError(error)
