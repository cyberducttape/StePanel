"""Validate the machine-readable project quota report used by install smoke."""

import csv
import io
import sys


def verify_project_hard_limit(report, project_id, expected_hard_kib):
    reader = csv.DictReader(io.StringIO(report))
    required = {"Project", "BlockHardLimit"}
    if reader.fieldnames is None or not required.issubset(reader.fieldnames):
        raise ValueError(f"repquota CSV has unexpected columns: {reader.fieldnames!r}")

    matches = [row for row in reader if row.get("Project") == f"#{project_id}"]
    if len(matches) != 1:
        raise ValueError(
            f"repquota returned {len(matches)} records for project {project_id}"
        )

    try:
        actual_hard_kib = int(matches[0]["BlockHardLimit"])
    except (KeyError, TypeError, ValueError) as error:
        raise ValueError(
            f"repquota returned an invalid hard limit: {matches[0]!r}: {error}"
        ) from error

    if actual_hard_kib != expected_hard_kib:
        raise ValueError(
            f"project {project_id} hard limit is {actual_hard_kib} KiB; "
            f"expected {expected_hard_kib} KiB"
        )
    return actual_hard_kib


def verify_xfs_enospc_is_project_quota_exhaustion(
    report, project_id, expected_hard_kib, global_free_bytes, requested_bytes
):
    reader = csv.DictReader(io.StringIO(report))
    required = {"Project", "BlockUsed", "BlockHardLimit"}
    if reader.fieldnames is None or not required.issubset(reader.fieldnames):
        raise ValueError(f"repquota CSV has unexpected columns: {reader.fieldnames!r}")

    matches = [row for row in reader if row.get("Project") == f"#{project_id}"]
    if len(matches) != 1:
        raise ValueError(
            f"repquota returned {len(matches)} records for project {project_id}"
        )

    try:
        actual_used_kib = int(matches[0]["BlockUsed"])
        actual_hard_kib = int(matches[0]["BlockHardLimit"])
    except (KeyError, TypeError, ValueError) as error:
        raise ValueError(
            f"repquota returned invalid project block usage: {matches[0]!r}: {error}"
        ) from error

    if actual_hard_kib != expected_hard_kib:
        raise ValueError(
            f"project {project_id} hard limit is {actual_hard_kib} KiB; "
            f"expected {expected_hard_kib} KiB"
        )
    if actual_used_kib > expected_hard_kib:
        raise ValueError(
            f"project {project_id} usage is {actual_used_kib} KiB, above its "
            f"{expected_hard_kib} KiB hard limit"
        )
    if global_free_bytes < requested_bytes:
        raise ValueError(
            f"filesystem has only {global_free_bytes} bytes free for a "
            f"{requested_bytes}-byte write; physical space exhaustion is possible"
        )
    remaining_quota_bytes = (expected_hard_kib - actual_used_kib) * 1024
    if remaining_quota_bytes >= requested_bytes:
        raise ValueError(
            f"project {project_id} has {remaining_quota_bytes} quota bytes left "
            f"for a {requested_bytes}-byte write; project quota exhaustion is not proven"
        )
    return remaining_quota_bytes


def verify_concurrent_quota_rejection(
    report,
    project_id,
    expected_hard_kib,
    global_free_bytes_before,
    global_free_bytes_after,
    requested_bytes,
    allocated_bytes,
):
    """Prove concurrent write rejection came from the project hard limit."""
    concurrent_requested_bytes = 2 * requested_bytes
    # Keep enough headroom before the writers start for both attempts plus
    # another full pair. This avoids treating a nearly full filesystem as a
    # quota test even if repquota reports a configured project limit.
    minimum_free_before = 2 * concurrent_requested_bytes
    if global_free_bytes_before < minimum_free_before:
        raise ValueError(
            f"filesystem had only {global_free_bytes_before} bytes free before "
            f"two {requested_bytes}-byte writes; at least {minimum_free_before} "
            "bytes are required to rule out physical space exhaustion"
        )
    if global_free_bytes_after < concurrent_requested_bytes:
        raise ValueError(
            f"filesystem had only {global_free_bytes_after} bytes free after "
            f"two {requested_bytes}-byte writes; at least {concurrent_requested_bytes} "
            "bytes must remain to rule out concurrent physical space exhaustion"
        )
    remaining = verify_xfs_enospc_is_project_quota_exhaustion(
        report,
        project_id,
        expected_hard_kib,
        global_free_bytes_after,
        requested_bytes,
    )
    if allocated_bytes < requested_bytes - remaining:
        raise ValueError(
            f"concurrent files account for only {allocated_bytes} allocated bytes; "
            f"at least {requested_bytes - remaining} bytes must have consumed "
            "the project quota"
        )
    if allocated_bytes > expected_hard_kib * 1024:
        raise ValueError(
            f"concurrent files account for {allocated_bytes} allocated bytes, "
            f"above the {expected_hard_kib * 1024}-byte project hard limit"
        )
    return remaining


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    if len(argv) != 2 or not argv[0].isdigit() or not argv[1].isdigit():
        print("usage: project_quota_report.py PROJECT_ID EXPECTED_HARD_KIB", file=sys.stderr)
        return 64
    project_id, expected_hard_kib = argv[0], int(argv[1])
    try:
        actual_hard_kib = verify_project_hard_limit(
            sys.stdin.read(), project_id, expected_hard_kib
        )
    except ValueError as error:
        print(error, file=sys.stderr)
        return 1
    print(f"project {project_id} hard limit verified as {actual_hard_kib} KiB")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
