#!/usr/bin/env python3
"""Write a secret-free, replaceable view derived from the install journal."""
import datetime
import json
import os
import re
import stat
import sys
import tempfile
import uuid

PHASES = [
    "host_discovery", "installation_profile", "dependency_preflight",
    "administrator_enrollment", "storage_and_notifications", "change_review",
    "installation_transaction", "first_login_verification", "first_website",
    "recovery_verification",
]


def derive_state(records, old, source_journal, installer_path="", settings_path=""):
    # Completion belongs to the active append-only journal. Carrying phase
    # claims forward from the previous derived snapshot can make a new install
    # or upgrade appear further along than its current transaction.
    completed = set()
    current = "host_discovery"
    attention = False
    profile = {}
    hostname = ""
    offsite_target = ""
    external_login_hostname = ""
    external_login_verified_at = ""
    for timestamp, phase, status, recovery, detail in records:
        if phase == "inventory" and status == "started":
            for key in ("os", "package_manager", "web_server", "database"):
                match = re.search(r"(?:^| )" + key + r"=([^ ]+)", detail)
                if match:
                    profile[key] = match.group(1)
            current = "host_discovery"
        elif phase == "preflight" and status == "complete":
            # Preflight does not verify alert delivery, public DNS, HTTPS, or
            # first login. Those phases need their own live evidence.
            completed.update({"host_discovery", "installation_profile", "dependency_preflight", "administrator_enrollment", "change_review"})
            match = re.search(r"(?:^| )panel_hostname=([^ ]+)", detail)
            if match:
                hostname = match.group(1)
                if external_login_hostname != hostname:
                    external_login_hostname = ""
                    external_login_verified_at = ""
            match = re.search(r"(?:^| )install_profile=([^ ]+)", detail)
            if match:
                profile["install_profile"] = match.group(1)
            match = re.search(r"(?:^| )offsite_target=([^ ]+)", detail)
            if match:
                offsite_target = match.group(1)
            current = "installation_transaction"
        elif phase == "dependency_installation" and status == "complete":
            current = "installation_transaction"
        elif phase == "commit" and status == "complete":
            completed.add("installation_transaction")
            current = "first_login_verification"
        elif phase == "verification" and status == "complete":
            # The journal records local core readiness only. Full first-login
            # verification also checks services, public DNS, and trusted HTTPS.
            current = "first_login_verification"
        elif (
            phase == "verification"
            and status == "external_login_verified"
            and "external_login=operator_confirmed_from_separate_network" in detail
            and hostname
        ):
            external_login_hostname = hostname
            external_login_verified_at = timestamp
        if recovery == "required" or (phase == "recovery" and status == "required"):
            attention = True
            current = "installation_transaction"
        elif phase == "recovery" and status == "acknowledged":
            attention = False
            current = "installation_transaction"

    pending = [phase for phase in PHASES if phase not in completed]
    if attention:
        state = "requires_attention"
    elif "installation_transaction" in completed:
        state = "core_ready" if any(p[1] == "verification" and p[2] == "complete" for p in records) else "partially_configured"
    elif records:
        state = "partially_configured"
    else:
        state = "not_started"
    needs_revalidation = [
        "public_dns", "trusted_https", "external_login",
        "offsite_backup_access", "notification_delivery", "restore_rehearsal",
    ]
    if external_login_hostname == hostname and external_login_verified_at:
        needs_revalidation.remove("external_login")
    result = {
        "schema_version": 1,
        "installation_id": old.get("installation_id") or str(uuid.uuid4()),
        "state": state,
        "current_phase": current,
        "completed_phases": [phase for phase in PHASES if phase in completed],
        "pending_phases": pending,
        "needs_revalidation": needs_revalidation,
        "updated_at": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "profile": profile,
        "panel_hostname": hostname,
        "offsite_target": offsite_target,
        "source_journal": source_journal,
        "installer_path": installer_path,
        "settings_path": settings_path,
    }
    if external_login_hostname == hostname and external_login_verified_at:
        result["external_login_hostname"] = external_login_hostname
        result["external_login_verified_at"] = external_login_verified_at
    return result


def main():
    if len(sys.argv) not in (2, 4):
        raise SystemExit("usage: update-install-state.py JOURNAL [INSTALLER SETTINGS]")
    journal = os.path.abspath(sys.argv[1])
    installer_path = sys.argv[2] if len(sys.argv) == 4 else ""
    settings_path = sys.argv[3] if len(sys.argv) == 4 else ""
    directory = os.path.dirname(os.path.dirname(journal))
    state_path = os.path.join(directory, "installation-state.json")
    st = os.lstat(journal)
    if not stat.S_ISREG(st.st_mode) or st.st_uid != 0 or st.st_mode & 0o077:
        raise SystemExit("unsafe installer journal")

    old = {}
    try:
        state_st = os.lstat(state_path)
        if stat.S_ISREG(state_st.st_mode) and state_st.st_uid == 0 and state_st.st_mode & 0o022 == 0:
            with open(state_path, "r", encoding="utf-8") as stream:
                old = json.load(stream)
    except (FileNotFoundError, json.JSONDecodeError, OSError):
        pass

    records = []
    with open(journal, "r", encoding="utf-8") as stream:
        for line in stream:
            columns = line.rstrip("\n").split("\t", 4)
            if len(columns) == 5:
                records.append(columns)

    result = derive_state(records, old, os.path.basename(journal), installer_path, settings_path)
    payload = (json.dumps(result, sort_keys=True, indent=2) + "\n").encode()
    fd, temporary = tempfile.mkstemp(prefix=".installation-state.", dir=directory)
    try:
        os.fchown(fd, 0, 0)
        os.fchmod(fd, 0o644)
        with os.fdopen(fd, "wb") as stream:
            stream.write(payload)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, state_path)
        dirfd = os.open(directory, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0))
        try:
            os.fsync(dirfd)
        finally:
            os.close(dirfd)
    finally:
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass


if __name__ == "__main__":
    main()
