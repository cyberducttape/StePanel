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
