#!/usr/bin/env python3
"""Exercise the descriptor-rooted file helper's conditional-write contract."""
import hashlib
import pathlib
import re
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
SOURCE = (ROOT / "deploy/integrations/stepanel-filectl").read_text(encoding="utf-8")
match = re.search(r"filectl_python=\$\(cat <<'PY'\n(.*?)\nPY\n\)", SOURCE, re.S)
if not match:
    raise SystemExit("could not find embedded file helper Python source")
HELPER = match.group(1)

MAX_READ = 2 * 1024 * 1024
MAX_WRITE = 4 * 1024 * 1024
MAX_DOWNLOAD = 40 * 1024 * 1024 * 1024


def revision(data: bytes) -> str:
    return '"sha256-' + hashlib.sha256(data).hexdigest() + '"'


def write(
    root: pathlib.Path,
    expected: str,
    body: bytes,
    helper: str = HELPER,
) -> subprocess.CompletedProcess:
    return subprocess.run(
        [sys.executable, "-c", helper, "write", str(root), "page.php", ".", str(MAX_READ), str(MAX_WRITE), "5000", str(MAX_DOWNLOAD), expected],
        input=body,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        check=False,
    )


with tempfile.TemporaryDirectory(prefix="stepanel-file-revision-") as directory:
    root = pathlib.Path(directory)
    target = root / "page.php"
    target.write_bytes(b"newer saved version")

    stale = write(root, revision(b"version when editor opened"), b"stale overwrite")
    if stale.returncode == 0 or b"file changed since it was opened" not in stale.stderr:
        raise SystemExit(f"stale conditional write was not rejected: {stale.returncode} {stale.stderr!r}")
    if target.read_bytes() != b"newer saved version":
        raise SystemExit("stale conditional write replaced the current file")

    accepted = write(root, revision(target.read_bytes()), b"accepted update")
    if accepted.returncode != 0 or target.read_bytes() != b"accepted update":
        raise SystemExit(f"matching conditional write failed: {accepted.returncode} {accepted.stderr!r}")

    oversized = b"x" * (MAX_READ + 1)
    target.write_bytes(oversized)
    refused_large = write(root, revision(oversized), b"must not replace large file")
    if refused_large.returncode == 0 or b"file changed since it was opened" not in refused_large.stderr:
        raise SystemExit("conditional revision check did not reject an oversized current file")
    if target.stat().st_size != len(oversized):
        raise SystemExit("oversized current file was replaced")

    # Interpose an uncooperative SFTP/SSH/application-style writer exactly
    # after the helper hashes the opened revision and before its final
    # metadata revalidation. This proves the final check rejects the update.
    revalidation = "                latest_info = os.stat(leaf, dir_fd=parent, follow_symlinks=False)"
    if HELPER.count(revalidation) != 1:
        raise SystemExit("could not find the final file identity revalidation")
    external_write = (
        "                external_fd = os.open(leaf, os.O_WRONLY | os.O_TRUNC | os.O_NOFOLLOW, dir_fd=parent)\n"
        "                try:\n"
        "                    os.write(external_fd, b'external writer won')\n"
        "                    os.fsync(external_fd)\n"
        "                finally:\n"
        "                    os.close(external_fd)\n"
        + revalidation
    )
    raced_helper = HELPER.replace(revalidation, external_write)
    target.write_bytes(b"revision before external write")
    raced = write(
        root,
        revision(b"revision before external write"),
        b"conditional helper replacement",
        helper=raced_helper,
    )
    if raced.returncode == 0 or b"file changed since it was opened" not in raced.stderr:
        raise SystemExit(f"external-writer race was not rejected: {raced.returncode} {raced.stderr!r}")
    if target.read_bytes() != b"external writer won":
        raise SystemExit("conditional replacement overwrote the external writer")

print("file helper conditional revision contract passed")
