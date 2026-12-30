#!/usr/bin/env python3
"""List Caddy-read paths hidden by ProtectHome=true."""

import json
import posixpath
import sys
from pathlib import Path

PROTECTED = ("/home", "/root", "/run/user")
PATH_FIELDS = {
    "root",
    "filename",
    "certificate",
    "cert",
    "key",
    "certificate_file",
    "cert_file",
    "key_file",
    "load_folders",
    "client_certificate_file",
    "client_certificate_key_file",
    "root_ca_pem_files",
    "pem_files",
    "trusted_roots_pem_files",
    "template_file",
    "file_root",
    "insecure_secrets_log",
}
UNIX_PREFIXES = ("unix/", "unixgram/", "unixpacket/")


def path_value(value):
    for prefix in UNIX_PREFIXES:
        if value.startswith(prefix):
            return value[len(prefix) :]
    if value.startswith("file://"):
        return value[len("file://") :]
    return value


def unresolved_leading_path_placeholder(value):
    # Adapted Caddy JSON may still contain request-time placeholders (for
    # example {http.vars.site_root}). A leading placeholder has no known safe
    # prefix, so it must not bypass ProtectHome validation. Placeholders after
    # a literal path prefix, such as /srv/{host}/site, remain valid.
    return path_value(value).startswith("{")


def hidden_path(value):
    value = path_value(value)
    if unresolved_leading_path_placeholder(value):
        return True

    # Check both lexical and resolved paths. Lexical checking matters when a
    # path under /home is a symlink to somewhere visible; resolved checking
    # catches aliases outside /home that point into a protected tree.
    normalized = "/" + value.lstrip("/")
    candidates = {normalized, posixpath.normpath(normalized)}
    try:
        candidates.add(str(Path(normalized).resolve(strict=False)))
    except (OSError, RuntimeError):
        return True
    return any(
        candidate == root or candidate.startswith(root + "/")
        for candidate in candidates
        for root in PROTECTED
    )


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
        if field in PATH_FIELDS or node.startswith(UNIX_PREFIXES):
            if unresolved_leading_path_placeholder(node):
                result.append(f"unresolved Caddy environment path: {node}")
            elif hidden_path(node):
                result.append(node)
    return result


try:
    config = json.load(sys.stdin)
except (json.JSONDecodeError, UnicodeDecodeError) as exc:
    print(f"invalid Caddy adapted JSON: {exc}", file=sys.stderr)
    sys.exit(2)

for path in sorted(set(find_paths(config))):
    print(path)
