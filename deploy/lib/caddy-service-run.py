#!/usr/bin/env python3
"""Run a Caddy check with caddy.service's effective systemd environment.

Environment is read from systemd after daemon-reload. EnvironmentFile contents
are deliberately not parsed here: the transient systemd unit loads those same
files so systemd applies its own quoting, optional-file, and precedence rules.
If a service uses manager-inherited PassEnvironment, this helper refuses to
guess because a transient unit would otherwise validate a different config.
"""

import os
import pwd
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
    "SupplementaryGroups",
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
    """Decode the C escapes systemctl uses in ExecStart's path field."""
    def decode(match):
        token = match.group(0)
        if token.startswith("\\x"):
            return chr(int(token[2:], 16))
        return {"\\\\": "\\", "\\s": " ", "\\n": "\n", "\\t": "\t"}.get(token, token)

    return re.sub(r"\\x[0-9a-fA-F]{2}|\\\\|\\s|\\n|\\t", decode, value)


def systemd_show_words(raw, property_name):
    """Decode systemctl's shell-quoted display of a string-array property.

    systemctl uses quoting for display only. This parser implements that
    quoting without performing shell expansion or command substitution.
    Backslash escapes in double quotes are decoded without shell evaluation.
    Doubled backslashes remain literal backslashes, while encoded control
    characters are decoded so callers can reject them.
    """
    words = []
    current = []
    quote = None
    active = False
    i = 0
    while i < len(raw):
        char = raw[i]
        if quote is None:
            # systemctl's shell display separates words with ASCII
            # whitespace. Unicode whitespace can be a literal path character
            # (for example U+00A0) and must not split a value.
            if char in " \t\n\r\v\f":
                if active:
                    words.append("".join(current))
                    current = []
                    active = False
                i += 1
                continue
            if char in ("'", '"'):
                quote = char
                active = True
                i += 1
                continue
            if char == "\\":
                i += 1
                if i >= len(raw):
                    raise PreflightError(f"cannot parse caddy.service {property_name} property")
                current.append(raw[i])
                active = True
                i += 1
                continue
            current.append(char)
            active = True
            i += 1
            continue

        if char == quote:
            quote = None
            i += 1
            continue
        if char == "\\" and quote == '"' and i + 1 < len(raw):
            escaped = raw[i + 1]
            # Decode systemctl's C-style escapes without invoking a shell.
            if escaped == "x" and i + 3 < len(raw):
                digits = raw[i + 2 : i + 4]
                if re.fullmatch(r"[0-9a-fA-F]{2}", digits):
                    current.append(chr(int(digits, 16)))
                    i += 4
                    continue
            decoded = {
                '"': '"',
                "\\": "\\",
                "$": "$",
                "`": "`",
                "a": "\a",
                "b": "\b",
                "f": "\f",
                "n": "\n",
                "r": "\r",
                "t": "\t",
                "v": "\v",
            }.get(escaped)
            if decoded is not None:
                current.append(decoded)
                i += 2
                continue
        current.append(char)
        i += 1

    if quote is not None:
        raise PreflightError(f"cannot parse caddy.service {property_name} property")
    if active:
        words.append("".join(current))
    return words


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
    tokens = systemd_show_words(raw, "Environment")
    for token in tokens:
        if any(ord(char) < 32 or ord(char) == 127 for char in token):
            raise PreflightError(
                "caddy.service Environment contains a control character that cannot be reproduced safely"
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
        # systemd v255 prints EnvironmentFiles paths literally, including
        # spaces and quotes. Parsing them with shell rules can change the path.
        path = raw_path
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
    # --property parses list values using systemd's unit-word grammar. Escape
    # word delimiters, quotes, and backslashes; percent is literal here.
    value = value.replace("\\", "\\\\").replace('"', '\\"').replace("'", "\\'")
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
                value = props[prop]
                if "\x00" in value or "\n" in value or "\r" in value:
                    raise PreflightError(f"caddy.service {prop} contains a control character")
                if prop == "WorkingDirectory" and value.startswith("!"):
                    # systemctl show uses ! for WorkingDirectory=-; the
                    # transient D-Bus property expects the original dash.
                    value = "-" + value[1:]
                run.append(f"--property={key}={value}")
        # systemd supplies HOME from the service user's passwd entry when
        # SetLoginEnvironment is enabled (the default).  systemd-run does not
        # reliably reproduce that default, so Caddy can otherwise try to
        # create its local CA below the caller's working directory.  Keep an
        # explicit unit Environment=HOME intact; EnvironmentFiles are still
        # passed through and retain systemd's normal precedence.
        environment = environment_assignments(props["Environment"])
        if (props["User"] and props["SetLoginEnvironment"] != "no"
                and not any(name == "HOME" for name, _ in environment)):
            try:
                service_home = pwd.getpwnam(props["User"]).pw_dir
            except KeyError as exc:
                raise PreflightError(
                    f"cannot determine the home directory for caddy.service user {props['User']}"
                ) from exc
            if service_home and not any(char in service_home for char in "\x00\n\r"):
                run.append(f"--property=Environment=HOME={service_home}")
        files = [
            ("-" if optional else "") + path
            for path, optional in environment_files(props["EnvironmentFiles"])
        ]
        for path in files:
            # systemd-run accepts each EnvironmentFile path as one property;
            # preserve literal path characters instead of unit-list escaping.
            run.append(f"--property=EnvironmentFile={path}")
        for name, value in environment:
            run.append(f"--setenv={name}={value}")
        supplementary_groups = systemd_show_words(
            props["SupplementaryGroups"], "SupplementaryGroups"
        )
        if supplementary_groups:
            run.append(systemd_property_words("SupplementaryGroups", supplementary_groups))
        if props["UnsetEnvironment"].strip():
            unset = systemd_show_words(props["UnsetEnvironment"], "UnsetEnvironment")
            if any(any(ord(char) < 32 or ord(char) == 127 for char in value) for value in unset):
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
