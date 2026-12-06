#!/usr/bin/env python3
"""Print the slowest completed Go tests from a `go test -json` stream."""

import json
import sys


def main() -> int:
    failures_only = len(sys.argv) == 3 and sys.argv[1] == "--failures"
    path = sys.argv[-1]
    if len(sys.argv) not in {2, 3} or (len(sys.argv) == 3 and not failures_only):
        print(f"usage: {sys.argv[0]} [--failures] GO_TEST_JSON", file=sys.stderr)
        return 64
    completed = []
    output = []
    with open(path, encoding="utf-8") as stream:
        for line in stream:
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            if event.get("Action") in {"pass", "fail"} and event.get("Test"):
                completed.append((float(event.get("Elapsed") or 0), event["Action"], event["Test"], event.get("Package", "")))
            if event.get("Action") == "output" and event.get("Output"):
                output.append((event.get("Package", ""), event.get("Test", ""), event["Output"].rstrip()))
    if failures_only:
        failed = any(action == "fail" for _, action, _, _ in completed)
        if failed:
            print("Race test failure output:")
            for package, name, line in output:
                prefix = f"{package} {name}: " if name else f"{package}: "
                print(prefix + line)
        return 0
    if not completed:
        return 0
    print("Slowest completed tests in this race shard:")
    for elapsed, action, name, package in sorted(completed, reverse=True)[:10]:
        print(f"  {elapsed:7.2f}s  {action:4s}  {package}  {name}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
