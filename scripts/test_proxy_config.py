#!/usr/bin/env python3
"""Exercise runtime proxy configuration with an isolated real Codex service.

Build ./codex-bg first; CB_TEST_BINARY and CB_TEST_CODEX override the binaries.
No model request is made. Proxy URLs point only to local closed ports; the test
never reads production credentials or changes the production service. Files,
HOME and runtime are beneath installer-data/tmp, with a report in reports.
"""

import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import subprocess
import tempfile
import time
import traceback


PROJECT = Path(__file__).resolve().parents[1]
BINARY = Path(os.environ.get("CB_TEST_BINARY", PROJECT / "codex-bg"))
CODEX = Path(os.environ.get(
    "CB_TEST_CODEX",
    "/home/coder/.codex/packages/standalone/releases/0.163.0-x86_64-unknown-linux-musl/bin/codex",
))
TEMP = PROJECT / "installer-data/tmp"
TEMP.mkdir(parents=True, exist_ok=True)
ROOT = Path(tempfile.mkdtemp(prefix="px-", dir=TEMP))
# Short paths keep the real Codex Unix socket below Linux's 107-byte limit.
TEST_HOME, RUNTIME, INSTALLER = (ROOT / name for name in ("h", "r", "i"))
CODEX_HOME = TEST_HOME / ".codex"
ENV_FILE = CODEX_HOME / ".env"
SETTINGS = TEST_HOME / ".local/share/code-server/User/settings.json"
EXTENSIONS = TEST_HOME / ".local/share/code-server/extensions"
ENTRYPOINT = TEST_HOME / "entrypoint.d"
OTHER_SETTINGS = [
    TEST_HOME / ".config/Code/User/settings.json",
    TEST_HOME / ".vscode-server/data/Machine/settings.json",
]
BIN = ROOT / "bin"
for directory in (TEST_HOME, INSTALLER, CODEX_HOME, BIN, EXTENSIONS, SETTINGS.parent):
    directory.mkdir(parents=True, exist_ok=True)
(BIN / "git").write_text("#!/bin/sh\nexit 1\n")
(BIN / "git").chmod(0o700)

PROXY_SECRET = "isolated-proxy-password"
AUTH_FIXTURE = "isolated-auth-value-never-a-real-token"
# Reserve local TCP ports without listening: no production proxy is contacted,
# and another process cannot acquire these ports while the test is running.
RESERVED_PORTS = [socket.socket() for _ in range(3)]
for reserved in RESERVED_PORTS:
    reserved.bind(("127.0.0.1", 0))
FIRST_PROXY = f"http://fixture-user:{PROXY_SECRET}@127.0.0.1:{RESERVED_PORTS[0].getsockname()[1]}"
SECOND_PROXY = f"http://fixture-user:{PROXY_SECRET}@127.0.0.1:{RESERVED_PORTS[1].getsockname()[1]}"
OLD_PROXY = f"http://127.0.0.1:{RESERVED_PORTS[2].getsockname()[1]}"
ENV = {
    "HOME": str(TEST_HOME), "CODEX_HOME": str(CODEX_HOME),
    "PATH": f"{BIN}:/usr/bin:/bin", "LANG": "C.UTF-8",
    "TMPDIR": str(ROOT), "USER": str(os.getuid()),
    # Codex's dotenv loading must not leave these inherited values in charge.
    "HTTP_PROXY": OLD_PROXY, "HTTPS_PROXY": OLD_PROXY, "ALL_PROXY": OLD_PROXY,
    "http_proxy": OLD_PROXY, "https_proxy": OLD_PROXY, "all_proxy": OLD_PROXY,
    "NO_PROXY": "inherited.fixture.invalid", "no_proxy": "inherited.fixture.invalid",
}
RESULT = {"root": str(ROOT), "checks": [], "commands": [], "success": False}
PROXY_KEYS = ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy")


def safe(text):
    return str(text).replace(PROXY_SECRET, "[redacted]").replace(AUTH_FIXTURE, "[redacted]")


def check(name, condition):
    RESULT["checks"].append({"name": name, "pass": bool(condition)})
    if not condition:
        raise AssertionError(name)


def command(*args, installed=False, allowed=(0,), timeout=60):
    binary = RUNTIME / "codex-bg" if installed else BINARY
    base = [str(binary), "--home", str(TEST_HOME), "--runtime", str(RUNTIME)]
    cwd = TEST_HOME if installed else INSTALLER
    if not installed:
        base += ["--installer-dir", str(INSTALLER)]
    completed = subprocess.run(
        [*base, *args], cwd=cwd, env={**ENV, "PWD": str(cwd)},
        stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=timeout,
    )
    RESULT["commands"].append({
        "args": [safe(arg) for arg in args], "installed_binary": installed,
        "code": completed.returncode, "stdout": safe(completed.stdout), "stderr": safe(completed.stderr),
    })
    # Inspect raw output before redacting the report; do not print any leaked value.
    if any(secret in completed.stdout + completed.stderr for secret in (PROXY_SECRET, AUTH_FIXTURE)):
        raise AssertionError("CLI exposed fixture credentials")
    if allowed is not None and completed.returncode not in allowed:
        raise AssertionError(safe(f"{args}: rc={completed.returncode}\n{completed.stdout}\n{completed.stderr}"))
    return completed


def state():
    return json.loads((RUNTIME / "state.json").read_text())


def core_pids():
    return (
        json.loads((RUNTIME / "run/supervisor.json").read_text())["pid"],
        json.loads((RUNTIME / "run/control.json").read_text())["child"]["pid"],
    )


def wait_recovered_child(previous, timeout=20):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        control = json.loads((RUNTIME / "run/control.json").read_text())
        child = control.get("child")
        if control.get("status") == "running" and child and child["pid"] != previous:
            return core_pids()
        time.sleep(0.1)
    raise AssertionError("isolated child did not recover after test SIGKILL")


def process_env(pid):
    return dict(item.split(b"=", 1) for item in (Path("/proc") / str(pid) / "environ").read_bytes().split(b"\0") if b"=" in item)


def own_processes():
    found = []
    for entry in Path("/proc").iterdir():
        if not entry.name.isdecimal() or int(entry.name) == os.getpid():
            continue
        try:
            env = process_env(int(entry.name))
            if env.get(b"HOME") == str(TEST_HOME).encode() and env.get(b"CODEX_HOME") == str(CODEX_HOME).encode():
                found.append(int(entry.name))
        except (OSError, ProcessLookupError):
            pass
    return found


def env_values():
    values = {}
    for line in ENV_FILE.read_text().splitlines():
        if "=" not in line or line.lstrip().startswith("#"):
            continue
        key, raw = line.split("=", 1)
        tokens = shlex.split(raw, comments=True)
        values[key.removeprefix("export ").strip()] = " ".join(tokens)
    return values


def jsonc(path):
    # Strip comments without interpreting slashes inside quoted proxy URLs.
    raw, out, index, quoted = path.read_text(), [], 0, False
    while index < len(raw):
        char = raw[index]
        if quoted:
            out.append(char)
            if char == "\\" and index + 1 < len(raw):
                index += 1
                out.append(raw[index])
            elif char == '"':
                quoted = False
        elif char == '"':
            out.append(char)
            quoted = True
        elif raw[index:index + 2] == "//":
            end = raw.find("\n", index + 2)
            index = len(raw) if end < 0 else end
            out.append("\n")
        elif raw[index:index + 2] == "/*":
            end = raw.find("*/", index + 2)
            if end < 0:
                raise ValueError("fixture JSONC has an unclosed comment")
            index = end + 1
            out.append(" ")
        else:
            out.append(char)
        index += 1
    return json.loads(re.sub(r",\s*([}\]])", r"\1", "".join(out)))


def fingerprints(paths):
    return {str(path): hashlib.sha256(path.read_bytes()).hexdigest() for path in paths}


try:
    check("built CLI and real Codex are available", BINARY.is_file() and CODEX.is_file())
    ENV_FILE.write_text(
        "# existing user environment\n"
        f"CODEX_FIXTURE_AUTH='{AUTH_FIXTURE}'\n"
        f"HTTP_PROXY='{OLD_PROXY}' # original user proxy\n"
        "NO_PROXY='internal.fixture.invalid,localhost'\n"
        "USER_SETTING=original\n"
    )
    ENV_FILE.chmod(0o600)
    SETTINGS.write_text(
        '{\n  // existing editor comment\n  "editor.fontSize": 14,\n'
        '  "http.proxySupport": "on",\n  "http.fetchAdditionalSupport": false,\n}\n'
    )
    for path in OTHER_SETTINGS:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text('{"editor.fontSize": 22, "http.proxy": "http://unchosen.invalid:7890"}\n')
    other_before = fingerprints(OTHER_SETTINGS)
    original_settings = jsonc(SETTINGS)
    original_env = env_values()

    command("install", "--codex", str(CODEX), "--backend", "container",
            "--entrypoint-dir", str(ENTRYPOINT), "--extension-root", str(EXTENSIONS),
            "--codex-proxy", FIRST_PROXY, "--ide-settings", str(SETTINGS), "--yes")
    first_pids = core_pids()
    values = env_values()
    check("installation writes all six runtime proxy variants", all(values.get(key) == FIRST_PROXY for key in PROXY_KEYS))
    check("installation keeps auth fixture and custom no-proxy domains", values.get("CODEX_FIXTURE_AUTH") == AUTH_FIXTURE and
          all(host in values["NO_PROXY"].split(",") for host in ("internal.fixture.invalid", "localhost", "127.0.0.1", "::1")))
    settings = jsonc(SETTINGS)
    check("installation sets selected IDE proxy and fetch support", settings.get("http.proxy") == FIRST_PROXY and
          settings.get("http.proxySupport") == "override" and settings.get("http.fetchAdditionalSupport") is True)
    check("installation preserves JSONC comments and editor values", "// existing editor comment" in SETTINGS.read_text() and
          settings["editor.fontSize"] == 14)
    check("installation does not touch local or other remote IDE", fingerprints(OTHER_SETTINGS) == other_before)
    child_env = process_env(first_pids[1])
    check("actual Codex child overrides inherited old proxy", all(child_env.get(key.encode()) == FIRST_PROXY.encode() for key in PROXY_KEYS))
    check("actual child uses configured no-proxy instead of inherited value", b"internal.fixture.invalid" in child_env.get(b"NO_PROXY", b"") and
          b"inherited.fixture.invalid" not in child_env.get(b"NO_PROXY", b""))

    config_paths = [ENV_FILE, SETTINGS, RUNTIME / "state.json", *OTHER_SETTINGS]
    before = fingerprints(config_paths)
    command("proxy-config", "set", "--codex-proxy", SECOND_PROXY, "--ide-settings", str(SETTINGS), "--dry-run")
    check("proxy preview does not change files or core PID", fingerprints(config_paths) == before and core_pids() == first_pids)
    result = command("proxy-config", "set", "--codex-proxy", SECOND_PROXY, "--ide-settings", str(SETTINGS), allowed=None)
    check("noninteractive proxy configuration requires explicit yes", "--yes" in result.stderr and
          fingerprints(config_paths) == before and core_pids() == first_pids)
    command("proxy-config", "set", "--codex-proxy", SECOND_PROXY, "--ide-settings", str(SETTINGS), "--yes")
    check("confirmed set synchronizes files without restarting the core", core_pids() == first_pids and
          all(env_values().get(key) == SECOND_PROXY for key in PROXY_KEYS) and jsonc(SETTINGS)["http.proxy"] == SECOND_PROXY)
    check("existing child keeps its environment until explicit restart", process_env(first_pids[1]).get(b"HTTP_PROXY") == FIRST_PROXY.encode())
    command("restart", "--yes")
    second_pids = core_pids()
    check("explicit idle restart creates a new core child", second_pids != first_pids)
    check("restarted real Codex uses the new configured proxy", all(process_env(second_pids[1]).get(key.encode()) == SECOND_PROXY.encode() for key in PROXY_KEYS))

    # User edits unrelated fields after installation. Restoration is per key,
    # not a whole-file overwrite of the historical snapshot.
    ENV_FILE.write_text(ENV_FILE.read_text().replace("USER_SETTING=original", "USER_SETTING=user-edited") + "USER_ADDED=keep-me\n")
    SETTINGS.write_text(SETTINGS.read_text().replace('"editor.fontSize": 14', '"editor.fontSize": 18').replace("{\n", '{\n  "files.autoSave": "afterDelay",\n', 1))
    before_restore = fingerprints(config_paths)
    command("proxy-config", "restore", "--dry-run")
    check("restore preview preserves current configuration and PIDs", fingerprints(config_paths) == before_restore and core_pids() == second_pids)

    saved_backup = ROOT / "saved-installer-backups"
    shutil.copytree(INSTALLER / "installer-data/backups", saved_backup)
    shutil.rmtree(INSTALLER)
    check("removing disposable installer keeps the actual core alive", core_pids() == second_pids and not INSTALLER.exists())
    denied_restore = command("proxy-config", "restore", "--yes", installed=True, allowed=None)
    check("missing installer originals refuse restoration before changing config",
          denied_restore.returncode != 0 and fingerprints(config_paths) == before_restore
          and core_pids() == second_pids and not INSTALLER.exists())
    command("restart", "--yes", installed=True)
    second_pids = core_pids()
    check("proxy-enabled backend restarts without installer backups",
          all(process_env(second_pids[1]).get(key.encode()) == SECOND_PROXY.encode() for key in PROXY_KEYS)
          and not INSTALLER.exists())
    # Explicitly supply our test's saved recovery materials, then test restoration.
    shutil.copytree(saved_backup, INSTALLER / "installer-data/backups")
    command("proxy-config", "restore", "--yes", installed=True)
    restored_env, restored_settings = env_values(), jsonc(SETTINGS)
    check("runtime binary restores proxy once original backups are supplied", restored_env.get("HTTP_PROXY") == original_env["HTTP_PROXY"] and
          restored_env.get("NO_PROXY") == original_env["NO_PROXY"] and all(key not in restored_env for key in PROXY_KEYS if key != "HTTP_PROXY"))
    check("restoration restores original IDE proxy fields", "http.proxy" not in restored_settings and
          restored_settings["http.proxySupport"] == original_settings["http.proxySupport"] and
          restored_settings["http.fetchAdditionalSupport"] == original_settings["http.fetchAdditionalSupport"])
    check("restore preserves unrelated subsequent user edits and auth", restored_env.get("CODEX_FIXTURE_AUTH") == AUTH_FIXTURE and
          restored_env.get("USER_SETTING") == "user-edited" and restored_env.get("USER_ADDED") == "keep-me" and
          restored_settings.get("editor.fontSize") == 18 and restored_settings.get("files.autoSave") == "afterDelay" and
          "// existing editor comment" in SETTINGS.read_text())
    check("restore leaves running core unchanged and clears proxy registration", core_pids() == second_pids and not state().get("codex_proxy"))
    shutil.rmtree(INSTALLER)
    check("restored configuration no longer depends on installer records", not INSTALLER.exists())
    check("other IDE files remain unchanged through restore", fingerprints(OTHER_SETTINGS) == other_before)

    # The existing supervisor keeps running across proxy restore. Simulate only
    # its isolated child's crash so automatic recovery must reread the cleared
    # selection instead of retaining the supervisor's stale in-memory proxy.
    check("crash fixture PID still belongs to this isolated HOME", second_pids[1] in own_processes())
    os.kill(second_pids[1], signal.SIGKILL)
    recovered_pids = wait_recovered_child(second_pids[1])
    check("automatic child recovery keeps the original supervisor", recovered_pids[0] == second_pids[0])
    recovered_env = process_env(recovered_pids[1])
    check("recovery after proxy restore uses original inherited environment", all(recovered_env.get(key.encode()) == OLD_PROXY.encode() for key in PROXY_KEYS))
    check("automatic recovery still does not recreate installer", not INSTALLER.exists())

    final_configs = fingerprints([ENV_FILE, SETTINGS, *OTHER_SETTINGS])
    command("uninstall", "--yes", installed=True)
    time.sleep(0.3)
    check("normal uninstall preserves the original and later user configuration", fingerprints([ENV_FILE, SETTINGS, *OTHER_SETTINGS]) == final_configs)
    check("normal uninstall leaves no isolated core process", not own_processes())
    check("normal uninstall removes executable, runtime socket and startup hook", not (RUNTIME / "codex-bg").exists() and
          not (RUNTIME / "run").exists() and
          not any(ENTRYPOINT.glob("*codex-bg*")))
    check("no operation recreates the deleted installer", not INSTALLER.exists())
    RESULT["success"] = True
except BaseException:
    RESULT["error"] = safe(traceback.format_exc())
finally:
    remaining = own_processes()
    for sig in (signal.SIGTERM, signal.SIGKILL):
        for pid in own_processes():
            try:
                os.kill(pid, sig)
            except ProcessLookupError:
                pass
        if own_processes():
            time.sleep(0.3)
    RESULT["cleanup"] = {"terminated_pids": remaining, "remaining_pids": own_processes()}
    for reserved in RESERVED_PORTS:
        reserved.close()
    report = PROJECT / "installer-data/reports/proxy-config-integration.json"
    report.parent.mkdir(parents=True, exist_ok=True)
    encoded = json.dumps(RESULT, indent=2, ensure_ascii=False)
    (ROOT / "result.json").write_text(encoded)
    report.write_text(encoded)
    print(json.dumps({key: RESULT.get(key) for key in ("success", "checks", "error", "cleanup")}, indent=2, ensure_ascii=False))
    print(f"Report: {report}")
    raise SystemExit(0 if RESULT["success"] else 1)
