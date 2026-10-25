#!/usr/bin/env python3
"""Isolated CodexApp lifecycle smoke test with real Node/npm and a local registry.

Build ./codex-bg first. CB_TEST_NODE and CB_TEST_CODEX select existing binaries.
The npm packages are local fixtures, no model request or production service is used.
All generated files stay under installer-data/tmp; a summary is saved in reports.
"""

import base64
import hashlib
import http.server
import io
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import tarfile
import tempfile
import threading
import time
import traceback
import urllib.parse
import urllib.request


PROJECT = Path(__file__).resolve().parents[1]
BINARY = Path(os.environ.get("CB_TEST_BINARY", PROJECT / "codex-bg"))
NODE = Path(os.environ.get("CB_TEST_NODE", shutil.which("node") or "/missing/node"))
CODEX = Path(os.environ.get("CB_TEST_CODEX", "/home/coder/.codex/packages/standalone/current/codex"))
TEMP = PROJECT / "installer-data/tmp"
TEMP.mkdir(parents=True, exist_ok=True)
ROOT = Path(tempfile.mkdtemp(prefix="ca-", dir=TEMP))
# Keep the core Unix socket below Linux's 107-byte path limit.
TEST_HOME, RUNTIME, INSTALLER = (ROOT / name for name in ("h", "r", "i"))
for directory in (TEST_HOME, INSTALLER):
    directory.mkdir()
(TEST_HOME / ".codex").mkdir()
BIN = ROOT / "bin"
BIN.mkdir()
(BIN / "git").write_text("#!/bin/sh\nexit 1\n")
(BIN / "git").chmod(0o700)
ENV = {
    "HOME": str(TEST_HOME),
    "CODEX_HOME": str(TEST_HOME / ".codex"),
    "PATH": f"{BIN}:{NODE.parent}:/usr/bin:/bin",
    "LANG": "C.UTF-8",
    "TMPDIR": str(ROOT),
    "USER": str(os.getuid()),
    "npm_config_cache": str(INSTALLER / "installer-data/cache/npm"),
    "npm_config_userconfig": str(TEST_HOME / ".npmrc"),
    "npm_config_update_notifier": "false",
}
BASE = [str(BINARY), "--home", str(TEST_HOME), "--runtime", str(RUNTIME), "--installer-dir", str(INSTALLER)]
RESULT = {"root": str(ROOT), "checks": [], "commands": [], "success": False}
PACKAGES = {}
REGISTRY = None


def check(name, condition):
    RESULT["checks"].append({"name": name, "pass": bool(condition)})
    if not condition:
        raise AssertionError(name)


def command(*args, allowed=(0,), timeout=90):
    result = subprocess.run(
        [*BASE, *args], cwd=INSTALLER, env=ENV, stdin=subprocess.DEVNULL,
        capture_output=True, text=True, timeout=timeout,
    )
    RESULT["commands"].append({"args": args, "code": result.returncode,
                               "stdout": result.stdout, "stderr": result.stderr})
    if allowed is not None and result.returncode not in allowed:
        raise AssertionError(f"{args}: {result.returncode}\n{result.stdout}\n{result.stderr}")
    return result


def state():
    return json.loads((RUNTIME / "state.json").read_text())


def core_pids():
    return (
        json.loads((RUNTIME / "run/supervisor.json").read_text())["pid"],
        json.loads((RUNTIME / "run/control.json").read_text())["child"]["pid"],
    )


def tree_digest(root):
    result = {}
    for path in sorted(root.rglob("*")):
        if path.is_symlink():
            result[str(path.relative_to(root))] = "link:" + os.readlink(path)
        elif path.is_file():
            result[str(path.relative_to(root))] = hashlib.sha256(path.read_bytes()).hexdigest()
    return result


def web(port):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(f"http://127.0.0.1:{port}/", timeout=2) as response:
            return json.load(response)
    except (OSError, ValueError):
        return None


def own_processes():
    result = []
    for path in Path("/proc").iterdir():
        if not path.name.isdecimal() or int(path.name) == os.getpid():
            continue
        try:
            env = (path / "environ").read_bytes().split(b"\0")
            if f"HOME={TEST_HOME}".encode() in env and f"CODEX_HOME={ENV['CODEX_HOME']}".encode() in env:
                result.append(int(path.name))
        except (FileNotFoundError, ProcessLookupError, PermissionError):
            pass
    return result


def package(version):
    metadata = {"name": "codexapp", "version": version, "bin": {"codexapp": "cli.js"}}
    js = """#!/usr/bin/env node
const args = process.argv.slice(2);
if (args.includes('--help')) {
  console.log('codexapp --port --password --no-login --no-tunnel --no-open');
  process.exit(0);
}
const version = VERSION;
if (version === '0.1.92') process.exit(73);
require('node:http').createServer((req, res) => {
  res.setHeader('Content-Type', 'application/json');
  res.end(JSON.stringify({version,
    bridge: process.env.CODEXUI_CODEX_COMMAND,
    passwordOK: args[args.indexOf('--password')+1] === 'local-fixture-password',
    node: process.execPath}));
}).listen(Number(args[args.indexOf('--port')+1]), '127.0.0.1');
""".replace("VERSION", json.dumps(version))
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, content, mode in (("package.json", json.dumps(metadata), 0o644), ("cli.js", js, 0o755)):
            data = content.encode()
            entry = tarfile.TarInfo("package/" + name)
            entry.size, entry.mode = len(data), mode
            archive.addfile(entry, io.BytesIO(data))
    data = buffer.getvalue()
    metadata["dist"] = {
        "tarball": f"http://127.0.0.1:{REGISTRY.server_port}/codexapp/-/codexapp-{version}.tgz",
        "shasum": hashlib.sha1(data).hexdigest(),
        "integrity": "sha512-" + base64.b64encode(hashlib.sha512(data).digest()).decode(),
    }
    return metadata, data


class Registry(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def do_GET(self):
        path = urllib.parse.unquote(self.path.split("?", 1)[0]).rstrip("/")
        if path == "/codexapp":
            body = json.dumps({"name": "codexapp", "dist-tags": {"latest": "0.1.91"},
                               "versions": {version: item[0] for version, item in PACKAGES.items()}}).encode()
        elif path.startswith("/codexapp/-/codexapp-") and path.endswith(".tgz"):
            version = path[len("/codexapp/-/codexapp-"):-4]
            if version not in PACKAGES:
                self.send_error(404)
                return
            body = PACKAGES[version][1]
        else:
            version = path.removeprefix("/codexapp/")
            if version == "latest":
                version = "0.1.91"
            if version not in PACKAGES:
                self.send_error(404)
                return
            body = json.dumps(PACKAGES[version][0]).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/octet-stream" if path.endswith(".tgz") else "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


try:
    check("built CLI, real Node and real Codex exist", all(path.is_file() for path in (BINARY, NODE, CODEX)))
    check("npm is available beside selected Node", (NODE.parent / "npm").is_file())
    REGISTRY = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Registry)
    for version in ("0.1.90", "0.1.91", "0.1.92"):
        PACKAGES[version] = package(version)
    threading.Thread(target=REGISTRY.serve_forever, daemon=True).start()
    registry_url = f"http://127.0.0.1:{REGISTRY.server_port}"
    network = ("--npm-registry", registry_url, "--no-proxy")
    with socket.socket() as free_port:
        free_port.bind(("127.0.0.1", 0))
        port = free_port.getsockname()[1]
    password = ROOT / "fixture-password"
    password.write_text("local-fixture-password\n")
    password.chmod(0o600)
    external = TEST_HOME / "apps/codexapp"
    npm = subprocess.run(
        [str(NODE.parent / "npm"), "install", "--prefix", str(external), "--registry", registry_url,
         "--no-audit", "--no-fund", "--save-exact", "codexapp@0.1.90"],
        env=ENV, cwd=INSTALLER, capture_output=True, text=True, timeout=60,
    )
    check("external fixture installed by real npm", npm.returncode == 0)
    extensions = TEST_HOME / "extensions"
    extensions.mkdir()
    command("install", "--codex", str(CODEX), "--backend", "container",
            "--entrypoint-dir", str(TEST_HOME / "entrypoint.d"),
            "--extension-root", str(extensions), "--yes")
    command("component", "install", "node", "--path", str(NODE), "--no-shell", "--yes")
    command("component", "install", "codexapp", "--path", str(external / "node_modules/.bin/codexapp"),
            "--configure", "--port", str(port), "--password-file", str(password), "--yes")
    original_pids = core_pids()
    original_options = state()["components"]["codexapp"]["options"].copy()
    installed_password = RUNTIME / "components/codexapp/password"
    password_bytes = installed_password.read_bytes()
    check("external fixture starts with bridge and original password", web(port)["passwordOK"] and
          web(port)["bridge"] == str(RUNTIME / "codex"))
    original_tree = tree_digest(external)
    original_state = (RUNTIME / "state.json").read_bytes()
    command("component", "update", "codexapp", "--manage-external", "--dry-run", *network)
    check("preview does not change external package or state", tree_digest(external) == original_tree and
          (RUNTIME / "state.json").read_bytes() == original_state)
    result = command("component", "update", "codexapp", "--yes", *network, allowed=None)
    check("updating external package requires explicit authorization", result.returncode != 0 and
          tree_digest(external) == original_tree)
    result = command("component", "update", "codexapp", "--manage-external", *network, allowed=None)
    check("noninteractive update still needs confirmation", "--yes" in result.stderr and
          tree_digest(external) == original_tree and (RUNTIME / "state.json").read_bytes() == original_state)
    command("component", "update", "codexapp", "--manage-external", "--yes", *network)
    check("latest update serves candidate using real Node", web(port)["version"] == "0.1.91")
    check("update preserves bridge, password, port and Node", web(port)["bridge"] == str(RUNTIME / "codex") and
          web(port)["passwordOK"] and installed_password.read_bytes() == password_bytes and
          state()["components"]["codexapp"]["options"] == original_options)
    check("update keeps external ownership", state()["components"]["codexapp"]["ownership"] == "reused")
    updated_tree = tree_digest(external)
    command("component", "update", "codexapp", "--manage-external", "--yes", *network)
    check("same version does not rewrite installation", tree_digest(external) == updated_tree)
    result = command("component", "update", "codexapp", "--version", "0.1.92", "--manage-external",
                     "--yes", *network, allowed=None)
    check("unhealthy candidate reports failure and restores previous Web", result.returncode != 0 and
          web(port) is not None and web(port)["version"] == "0.1.91")
    check("failed update restores original package tree", tree_digest(external) == updated_tree)
    command("component", "stop", "codexapp", "--yes")
    command("component", "update", "codexapp", "--version", "0.1.90", "--manage-external", "--yes", *network)
    check("stopped Web remains stopped after version change", web(port) is None and
          state()["components"]["codexapp"]["version"] == "0.1.90")
    command("component", "start", "codexapp", "--yes")
    check("updated stopped version starts on request", web(port)["version"] == "0.1.90")
    command("component", "uninstall", "codexapp", "--yes")
    check("default external uninstall keeps npm package", (external / "node_modules/.bin/codexapp").exists() and
          "codexapp" not in state()["components"] and web(port) is None)
    command("component", "install", "codexapp", "--path", str(external / "node_modules/.bin/codexapp"),
            "--configure", "--port", str(port), "--password-file", str(password), "--yes")
    command("component", "uninstall", "codexapp", "--manage-external", "--dry-run")
    check("external uninstall preview preserves running Web", web(port) is not None)
    command("component", "uninstall", "codexapp", "--manage-external", "--yes")
    check("authorized external uninstall removes package", not (external / "node_modules/codexapp").exists() and
          "codexapp" not in state()["components"] and web(port) is None)
    command("component", "install", "codexapp", "--path", "managed", "--version", "0.1.90",
            "--port", str(port), "--password-file", str(password), "--yes", *network)
    command("component", "update", "codexapp", "--yes", *network)
    check("tool-installed package supports latest update", state()["components"]["codexapp"]["ownership"] == "managed"
          and web(port)["version"] == "0.1.91")
    check("all Web version changes leave shared backend processes unchanged", core_pids() == original_pids)
    before_core_update = state()["components"]["codexapp"]["options"].copy()
    before_core_password = installed_password.read_bytes()
    command("update", "--yes")
    after_core_pids = core_pids()
    check("explicit core update restarts the isolated backend", after_core_pids != original_pids)
    restored_web = web(port)
    check("core update restores configured Web and preserves bridge and password", restored_web is not None and
          restored_web["version"] == "0.1.91" and restored_web["bridge"] == str(RUNTIME / "codex") and
          restored_web["passwordOK"] and installed_password.read_bytes() == before_core_password and
          state()["components"]["codexapp"]["options"] == before_core_update)
    command("component", "uninstall", "codexapp", "--yes")
    check("tool-installed package is removed on uninstall", not (RUNTIME / "components/codexapp").exists())
    check("Web uninstall leaves updated shared backend processes unchanged", core_pids() == after_core_pids)
    command("component", "uninstall", "node", "--yes")
    check("external Node executable remains intact", NODE.is_file())
    command("uninstall", "--yes")
    time.sleep(0.3)
    check("normal cleanup leaves no isolated test process", not own_processes())
    RESULT["success"] = True
except BaseException:
    RESULT["error"] = traceback.format_exc()
finally:
    remaining = own_processes()
    for pid in remaining:
        try:
            os.kill(pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
    if remaining:
        time.sleep(0.3)
    for pid in own_processes():
        try:
            os.kill(pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    if REGISTRY is not None:
        REGISTRY.shutdown()
        REGISTRY.server_close()
    RESULT["cleanup"] = {"terminated_pids": remaining, "remaining_pids": own_processes()}
    (ROOT / "result.json").write_text(json.dumps(RESULT, indent=2))
    report = PROJECT / "installer-data/reports/codexapp-integration.json"
    report.parent.mkdir(parents=True, exist_ok=True)
    report.write_text(json.dumps(RESULT, indent=2))
    print(json.dumps({key: RESULT.get(key) for key in ("success", "checks", "error", "cleanup")}, indent=2))
    print(f"Report: {report}")
    raise SystemExit(0 if RESULT["success"] else 1)
