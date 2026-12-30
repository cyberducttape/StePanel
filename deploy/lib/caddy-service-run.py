#!/usr/bin/env python3
"""Run a Caddy check with caddy.service's effective systemd environment.

Environment is read from systemd after daemon-reload. EnvironmentFile contents
are deliberately not parsed here: the transient systemd unit loads those same
files so systemd applies its own quoting, optional-file, and precedence rules.
If a service uses manager-inherited PassEnvironment, this helper refuses to
guess because a transient unit would otherwise validate a different config.
"""

import os
import re
import shutil
import subprocess
import sys
import uuid

SERVICE = "caddy.service"
PROPERTIES = (
    "Environment",
    "EnvironmentFiles",
    "User",
    "Group",
    "WorkingDirectory",
    "RootDirectory",
    "RootImage",
    "PassEnvironment",
    "UnsetEnvironment",
    "SetLoginEnvironment",
    "NeedDaemonReload",
    "ExecStart",
)


class PreflightError(Exception):
    pass


def systemd_unescape(value):
    def decode(match):
        token = match.group(0)
        if token.startswith("\\x"):
            return chr(int(token[2:], 16))
        escapes = {"\\\\": "\\", "\\s": " ", "\\n": "\n", "\\t": "\t"}
        return escapes.get(token, token)

    return re.sub(r"\\x[0-9a-fA-F]{2}|\\\\|\\s|\\n|\\t", decode, value)


def split_systemd_words(value):
    # systemctl show encodes spaces inside property values as \x20, so literal
    # spaces delimit entries. Decode only after splitting.
    return [systemd_unescape(part) for part in value.split() if part]


def get_service_properties():
    result = subprocess.run(
        ["systemctl", "show", SERVICE, "--no-pager", "--property=" + ",".join(PROPERTIES)],
        check=False,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=10,
    )
    if result.returncode:
        detail = result.stderr.strip() or f"systemctl exited {result.returncode}"
        raise PreflightError(f"cannot inspect {SERVICE}: {detail}")
    properties = {}
    for line in result.stdout.splitlines():
        key, sep, value = line.partition("=")
        if sep and key in PROPERTIES:
            properties[key] = value
    # systemctl show omits empty list/string properties (notably
    # EnvironmentFiles when the packaged unit has no environment file).
    for optional in set(PROPERTIES) - {"NeedDaemonReload", "ExecStart"}:
        properties.setdefault(optional, "")
    missing = set(PROPERTIES) - set(properties)
    if missing:
        raise PreflightError(
            f"systemd did not report {', '.join(sorted(missing))} for {SERVICE}"
        )
    if properties["NeedDaemonReload"] not in ("no", ""):
        raise PreflightError(
            f"{SERVICE} has unapplied unit changes; run systemctl daemon-reload and retry"
        )
    if properties["PassEnvironment"].strip():
        raise PreflightError(
            f"{SERVICE} uses PassEnvironment; its manager-inherited environment cannot be reproduced safely"
        )
    if properties["RootDirectory"].strip():
        raise PreflightError(
            f"{SERVICE} uses RootDirectory; validate its Caddy configuration from the service root before retrying"
        )
    if properties["RootImage"].strip():
        raise PreflightError(
            f"{SERVICE} uses RootImage; validate its Caddy configuration from the service image before retrying"
        )
    return properties


def environment_assignments(raw):
    values = []
    for token in split_systemd_words(raw):
        name, sep, value = token.partition("=")
        if not sep or not name:
            raise PreflightError("cannot parse caddy.service Environment property")
        values.append((name, value))
    return values


def environment_files(raw):
    if not raw:
        return []
    matches = list(re.finditer(r"(.*?) \(ignore_errors=(yes|no)\)(?: |$)", raw))
    if not matches or "".join(match.group(0) for match in matches).strip() != raw.strip():
        raise PreflightError("cannot parse caddy.service EnvironmentFiles property safely")
    files = []
    for match in matches:
        path = systemd_unescape(match.group(1))
        if not path:
            raise PreflightError("caddy.service reported an empty EnvironmentFile path")
        files.append((path, match.group(2) == "yes"))
    return files


def service_binary_matches(raw, binary):
    paths = re.findall(r"(?:^|[;{ ])path=([^ ;}]+)", raw)
    if not paths or any(os.path.realpath(systemd_unescape(path)) != binary for path in paths):
        raise PreflightError(
            "the caddy executable in PATH does not match caddy.service ExecStart"
        )


def escape_systemd_value(value):
    # Preserve paths and values with whitespace or literal percent characters
    # when systemd-run parses the transient unit property.
    value = value.replace("\\", "\\\\").replace("%", "%%")
    value = (
        value.replace(" ", "\\x20")
        .replace("\t", "\\x09")
        .replace("\n", "\\x0a")
        .replace("\r", "\\x0d")
    )
    return value


def systemd_property(name, value):
    return f"--property={name}={escape_systemd_value(value)}"


def systemd_property_words(name, values):
    # List-valued systemd properties use literal spaces between entries.
    encoded = " ".join(escape_systemd_value(value) for value in values)
    return f"--property={name}={encoded}"


def main(argv):
    if not argv or argv[0] != "--":
        print("usage: caddy-service-run.py -- COMMAND [ARG ...]", file=sys.stderr)
        return 64
    command = argv[1:]
    if not command:
        print("missing command", file=sys.stderr)
        return 64
    binary = shutil.which(command[0])
    if not binary:
        print(f"Caddy check executable is unavailable: {command[0]}", file=sys.stderr)
        return 127
    command[0] = os.path.realpath(binary)

    try:
        props = get_service_properties()
        service_binary_matches(props["ExecStart"], command[0])
        run = [
            "systemd-run",
            "--quiet",
            "--wait",
            "--collect",
            "--pipe",
            f"--unit=stepanel-caddy-preflight-{os.getpid()}-{uuid.uuid4().hex[:8]}",
            "--service-type=exec",
            "--property=ProtectHome=true",
            "--property=RuntimeMaxSec=30s",
            "--property=TimeoutStartSec=30s",
        ]
        for prop, key in (("User", "User"), ("Group", "Group"),
                          ("WorkingDirectory", "WorkingDirectory"),
                          ("SetLoginEnvironment", "SetLoginEnvironment")):
            if props[prop]:
                run.append(systemd_property(key, systemd_unescape(props[prop])))
        files = [
            ("-" if optional else "") + path
            for path, optional in environment_files(props["EnvironmentFiles"])
        ]
        if files:
            run.append(systemd_property_words("EnvironmentFile", files))
        for name, value in environment_assignments(props["Environment"]):
            run.append(f"--setenv={name}={value}")
        if props["UnsetEnvironment"].strip():
            unset = split_systemd_words(props["UnsetEnvironment"])
            run.append(systemd_property_words("UnsetEnvironment", unset))
        run.extend(["--", *command])
        result = subprocess.run(
            run,
            check=False,
            timeout=45,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
    except subprocess.TimeoutExpired:
        print("Timed out while validating Caddy under its service environment.", file=sys.stderr)
        return 124
    except (OSError, PreflightError) as exc:
        print(f"Cannot reproduce caddy.service environment safely: {exc}", file=sys.stderr)
        return 1

    sys.stdout.buffer.write(result.stdout)
    sys.stderr.buffer.write(result.stderr)
    return result.returncode


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
