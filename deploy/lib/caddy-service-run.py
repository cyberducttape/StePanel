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
import shlex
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
    environment_files = []
    for line in result.stdout.splitlines():
        key, sep, value = line.partition("=")
        if sep and key == "EnvironmentFiles" and value:
            environment_files.append(value)
        elif sep and key in PROPERTIES:
            properties[key] = value
    # systemctl show omits empty list/string properties (notably
    # EnvironmentFiles when the packaged unit has no environment file).
    for optional in set(PROPERTIES) - {"NeedDaemonReload", "ExecStart"}:
        properties.setdefault(optional, "")
    properties["EnvironmentFiles"] = environment_files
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
    try:
        tokens = shlex.split(raw)
    except ValueError as exc:
        raise PreflightError("cannot parse caddy.service Environment property") from exc
    for token in tokens:
        if re.search(r"\\(?:x0[0-9a-fA-F]|x7[fF]|[nrt])", token):
            raise PreflightError(
                "caddy.service Environment contains an encoded control character that cannot be reproduced safely"
            )
        name, sep, value = token.partition("=")
        if not sep or not name:
            raise PreflightError("cannot parse caddy.service Environment property")
        values.append((name, value))
    return values


def environment_files(entries):
    files = []
    for raw in entries:
        match = re.fullmatch(r'((?:"(?:\\.|[^"])*"|.*?)?) \(ignore_errors=(yes|no)\)', raw)
        if not match:
            raise PreflightError("cannot parse caddy.service EnvironmentFiles property safely")
        raw_path = match.group(1)
        try:
            parsed_path = shlex.split(raw_path)
        except ValueError as exc:
            raise PreflightError("cannot parse caddy.service EnvironmentFile path safely") from exc
        if len(parsed_path) != 1:
            raise PreflightError("cannot parse caddy.service EnvironmentFile path safely")
        path = parsed_path[0]
        if "\x00" in path or "\n" in path or "\r" in path:
            raise PreflightError("caddy.service EnvironmentFile path contains a control character")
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
                try:
                    property_words = shlex.split(props[prop])
                except ValueError as exc:
                    raise PreflightError(f"cannot parse caddy.service {prop} property") from exc
                if len(property_words) != 1:
                    raise PreflightError(f"cannot parse caddy.service {prop} property")
                value = property_words[0]
                if "\x00" in value or "\n" in value or "\r" in value:
                    raise PreflightError(f"caddy.service {prop} contains a control character")
                run.append(f"--property={key}={value}")
        files = [
            ("-" if optional else "") + path
            for path, optional in environment_files(props["EnvironmentFiles"])
        ]
        for path in files:
            # systemd-run accepts each EnvironmentFile path as one property;
            # preserve literal path characters instead of unit-list escaping.
            run.append(f"--property=EnvironmentFile={path}")
        for name, value in environment_assignments(props["Environment"]):
            run.append(f"--setenv={name}={value}")
        if props["UnsetEnvironment"].strip():
            try:
                unset = shlex.split(props["UnsetEnvironment"])
            except ValueError as exc:
                raise PreflightError("cannot parse caddy.service UnsetEnvironment property") from exc
            if any(re.search(r"\\(?:x0[0-9a-fA-F]|x7[fF]|[nrt])", value) for value in unset):
                raise PreflightError(
                    "caddy.service UnsetEnvironment contains an encoded control character that cannot be reproduced safely"
                )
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
