#!/usr/bin/env python3
"""Prove rclone persists an OAuth refresh using its service-owned config."""

import configparser
import getpass
import json
import os
import pwd
import subprocess
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs


REMOTE = "oauth-refresh-test"
OLD_ACCESS = "expired-stepanel-smoke-access"
OLD_REFRESH = "stepanel-smoke-refresh"
NEW_ACCESS = "refreshed-stepanel-smoke-access"
NEW_REFRESH = "refreshed-stepanel-smoke-refresh"


class TokenHandler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        form = parse_qs(self.rfile.read(length).decode("utf-8"))
        if form.get("grant_type") != ["refresh_token"] or form.get("refresh_token") != [OLD_REFRESH]:
            self.send_error(400, "unexpected OAuth refresh request")
            return

        self.server.refresh_requests += 1
        body = json.dumps({
            "access_token": NEW_ACCESS,
            "token_type": "Bearer",
            "expires_in": 3600,
            "refresh_token": NEW_REFRESH,
        }).encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_args):
        pass


def run(config_path: Path, service_user: str) -> None:
    if not config_path.is_file() or config_path.is_symlink():
        raise RuntimeError("managed rclone configuration is unavailable or unsafe")
    if config_path.stat().st_mode & 0o077:
        raise RuntimeError("managed rclone configuration is not private")

    server = ThreadingHTTPServer(("127.0.0.1", 0), TokenHandler)
    server.refresh_requests = 0
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        token_url = f"http://127.0.0.1:{server.server_address[1]}/token"
        expired = json.dumps({
            "access_token": OLD_ACCESS,
            "token_type": "Bearer",
            "refresh_token": OLD_REFRESH,
            "expiry": "2020-01-01T00:00:00Z",
        }, separators=(",", ":"))
        with config_path.open("a", encoding="utf-8") as config_file:
            config_file.write(
                f"\n[{REMOTE}]\n"
                "type = drive\n"
                "config_is_local = false\n"
                "client_id = stepanel-smoke-client\n"
                "client_secret = stepanel-smoke-secret\n"
                f"token_url = {token_url}\n"
                f"token = {expired}\n"
            )
            config_file.flush()
            os.fsync(config_file.fileno())

        command = [
            "rclone",
            "--config", str(config_path),
            "--timeout", "4s", "--contimeout", "2s",
            "lsf", f"{REMOTE}:",
        ]
        if os.geteuid() == 0:
            command = [
                "runuser", "-u", service_user, "--", "env",
                f"RCLONE_CONFIG={config_path}", *command,
            ]
        elif service_user != getpass.getuser():
            raise RuntimeError("non-root smoke runs must use the current service user")

        result = subprocess.run(
            command,
            capture_output=True,
            text=True,
            timeout=20,
            check=False,
        )
        if server.refresh_requests != 1:
            diagnostic = result.stderr.strip()[-1200:]
            raise RuntimeError(
                f"rclone sent {server.refresh_requests} OAuth refresh requests, expected 1"
                + (f": {diagnostic}" if diagnostic else "")
            )
        parser = configparser.ConfigParser()
        if not parser.read(config_path, encoding="utf-8") or REMOTE not in parser:
            raise RuntimeError("refreshed OAuth remote was not retained in the config")
        token = json.loads(parser[REMOTE]["token"])
        if token.get("access_token") != NEW_ACCESS or token.get("refresh_token") != NEW_REFRESH:
            raise RuntimeError(
                "rclone did not persist the refreshed OAuth token pair "
                f"(access updated={token.get('access_token') == NEW_ACCESS}, "
                f"refresh updated={token.get('refresh_token') == NEW_REFRESH})"
            )
        if token.get("access_token") == OLD_ACCESS or token.get("refresh_token") == OLD_REFRESH:
            raise RuntimeError("expired OAuth tokens remained in the saved config")
        saved_config = config_path.stat()
        if saved_config.st_uid != pwd.getpwnam(service_user).pw_uid or saved_config.st_mode & 0o077:
            raise RuntimeError("OAuth refresh changed the managed config owner or private permissions")

        # The mock access token is intentionally not accepted by Google, so
        # the Drive API listing is expected to fail after token refresh. The
        # refresh request and saved token pair are the persistence evidence.
        if result.returncode == 0:
            raise RuntimeError("mock OAuth token unexpectedly authenticated to Google Drive")
        print(
            f"PASS: rclone refreshed an expired OAuth token as {service_user} "
            "and persisted both tokens in the managed config"
        )
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)


def main() -> int:
    if len(sys.argv) not in (2, 3):
        print("usage: rclone-oauth-refresh-smoke.py RCLONE_CONFIG [SERVICE_USER]", file=sys.stderr)
        return 64
    try:
        run(Path(sys.argv[1]), sys.argv[2] if len(sys.argv) == 3 else "stepanel")
    except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"rclone OAuth refresh smoke failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
