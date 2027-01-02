#!/usr/bin/env bash
# Check that a Caddy binary answers every new connection while its
# configuration is reloaded again and again, as it is when domains are added.
# Unpatched Caddy closes connections that are in their TLS handshake or sending
# their first request; see the reload patch in scripts/build-caddy.sh. Needs no
# root and no network. Connections reset by the closed listening socket are an
# error only when net.ipv4.tcp_migrate_req is on, as the installer sets it.
#
# usage: test-caddy-reload-continuity.sh CADDY_BINARY [SECONDS]
set -Eeuo pipefail

caddy=${1:?usage: test-caddy-reload-continuity.sh CADDY_BINARY [SECONDS]}
duration=${2:-15}
[[ -x $caddy ]] || { echo "not an executable Caddy binary: $caddy" >&2; exit 64; }
[[ $duration =~ ^[1-9][0-9]{0,2}$ ]] || { echo "invalid duration: $duration" >&2; exit 64; }
work=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-caddy-reload.XXXXXX")
trap 'rm -rf -- "${work:?}"' EXIT
HOME=$work XDG_DATA_HOME=$work/data XDG_CONFIG_HOME=$work/config python3 - "$caddy" "$duration" "$work" <<'PY'
import collections, os, shutil, socket, ssl, subprocess, sys, threading, time

caddy, duration, work = sys.argv[1], int(sys.argv[2]), sys.argv[3]
held = [socket.socket() for _ in range(2)]
for s in held:
    s.bind(("127.0.0.1", 0))
http_port, https_port = (s.getsockname()[1] for s in held)
for s in held:
    s.close()
config, log = os.path.join(work, "Caddyfile"), os.path.join(work, "log")


def write_config(generation):
    text = (f"{{\n\tadmin unix/{work}/admin.sock\n\thttp_port {http_port}\n\thttps_port {https_port}\n"
            "\tlocal_certs\n\tskip_install_trust\n\tauto_https disable_redirects\n}\n"
            'http://site.localhost {\n\trespond "marker"\n}\nsite.localhost {\n\trespond "marker"\n}\n')
    text += "".join(f'http://new{i}.localhost {{\n\trespond "new"\n}}\n' for i in range(generation % 3))
    with open(config + ".new", "w") as out:
        out.write(text)
    os.replace(config + ".new", config)


def start():
    write_config(0)
    process = subprocess.Popen([caddy, "run", "--config", config, "--adapter", "caddyfile"],
                               stdout=open(log, "w"), stderr=subprocess.STDOUT)
    for _ in range(150):
        if process.poll() is not None:
            break
        if request("http")[0] == "ok" and request("https")[0] == "ok":
            return process
        time.sleep(0.1)
    process.kill()
    sys.exit("Caddy did not start for the reload check:\n" + open(log).read()[-2000:])


context = ssl.create_default_context()
context.check_hostname = False
context.verify_mode = ssl.CERT_NONE


def request(scheme):
    answer, phase = b"", "connect"
    try:
        port = http_port if scheme == "http" else https_port
        with socket.create_connection(("127.0.0.1", port), timeout=10) as connection:
            if scheme == "https":
                phase = "handshake"
                connection = context.wrap_socket(connection, server_hostname="site.localhost")
            phase = "response"
            connection.sendall(b"GET / HTTP/1.1\r\nHost: site.localhost\r\nConnection: close\r\n\r\n")
            while chunk := connection.recv(65536):
                answer += chunk
    except OSError as error:
        return ("reset" if isinstance(error, ConnectionResetError) else "error"), f"{phase}: {error!r}"
    return ("ok", "") if b"marker" in answer else ("unanswered", f"{answer[:80]!r}")


def request_h2():
    result = subprocess.run(
        ["curl", "--noproxy", "*", "-sSk", "--http2", "--max-time", "10", "--resolve",
         f"site.localhost:{https_port}:127.0.0.1", "-w", " %{http_version}",
         f"https://site.localhost:{https_port}/"], capture_output=True, text=True)
    if result.stdout == "marker 2":
        return "ok", ""
    kind = {52: "unanswered", 35: "reset", 56: "reset"}.get(result.returncode, "error")
    return kind, f"curl {result.returncode}: {result.stderr.strip()} {result.stdout!r}"


clients = {"HTTP": lambda: request("http"), "HTTPS": lambda: request("https")}
if shutil.which("curl") and "HTTP2" in subprocess.run(["curl", "--version"], capture_output=True, text=True).stdout:
    clients["HTTP/2"] = request_h2
server = start()
counts, failures, stop, lock = collections.Counter(), {}, threading.Event(), threading.Lock()


def client(name):
    while not stop.is_set():
        kind, detail = clients[name]()
        with lock:
            counts[name, kind] += 1
            if kind != "ok":
                failures.setdefault((name, kind), detail)
        time.sleep(0.002)


threads = [threading.Thread(target=client, args=(name,)) for name in clients for _ in range(4)]
for thread in threads:
    thread.start()
reloads, deadline, problem = 0, time.monotonic() + duration, ""
while time.monotonic() < deadline and not problem:
    reloads += 1
    write_config(reloads)
    result = subprocess.run([caddy, "reload", "--config", config, "--adapter", "caddyfile"],
                            capture_output=True, text=True)
    if result.returncode:
        problem = "Caddy did not reload: " + result.stderr[-1000:]
    time.sleep(0.2)
stop.set()
for thread in threads:
    thread.join()
server.terminate()
try:
    server.wait(timeout=10)
except subprocess.TimeoutExpired:
    server.kill()
    problem = problem or "Caddy did not stop within 10 seconds"
try:
    migrate = open("/proc/sys/net/ipv4/tcp_migrate_req").read().strip() == "1"
except OSError:
    migrate = False
fatal = {key: detail for key, detail in failures.items() if key[1] != "reset" or migrate}
summary = ", ".join(f"{name} {kind} {count}" for (name, kind), count in sorted(counts.items()))
if problem or fatal:
    sys.exit(f"{problem or 'Caddy dropped requests while reloading'} ({reloads} reloads; {summary}); first: {fatal}")
if reloads < 3 or any(counts[name, "ok"] == 0 for name in clients):
    sys.exit(f"the reload check did not exercise Caddy ({reloads} reloads; {summary})")
print(f"Caddy answered every new connection across {reloads} reloads ({summary}; tcp_migrate_req {'on' if migrate else 'off'})")
PY
