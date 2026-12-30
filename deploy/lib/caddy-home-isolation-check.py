#!/usr/bin/env python3
"""List Caddy-read paths hidden by ProtectHome=true."""

import json
import sys

PROTECTED = ("/home", "/root", "/run/user")
PATH_FIELDS = {
    "root",
    "filename",
    "certificate",
    "cert",
    "key",
    "ca",
    "certificate_file",
    "cert_file",
    "key_file",
    "load_folders",
}
UNIX_PREFIXES = ("unix/", "unixgram/", "unixpacket/")


def hidden_path(value):
    for prefix in UNIX_PREFIXES:
        if value.startswith(prefix):
            value = value[len(prefix) :]
            break
    if value.startswith("file://"):
        value = value[len("file://") :]
    return any(value == root or value.startswith(root + "/") for root in PROTECTED)


def find_paths(node, field=None, result=None):
    if result is None:
        result = []
    if isinstance(node, dict):
        for key, value in node.items():
            # FastCGI env values are sent to PHP-FPM; Caddy does not open them.
            if key == "env":
                continue
            find_paths(value, key, result)
    elif isinstance(node, list):
        for value in node:
            find_paths(value, field, result)
    elif isinstance(node, str):
        if (field in PATH_FIELDS or node.startswith(UNIX_PREFIXES)) and hidden_path(node):
            result.append(node)
    return result


try:
    config = json.load(sys.stdin)
except (json.JSONDecodeError, UnicodeDecodeError) as exc:
    print(f"invalid Caddy adapted JSON: {exc}", file=sys.stderr)
    sys.exit(2)

for path in sorted(set(find_paths(config))):
    print(path)
