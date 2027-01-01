"""Install a Release bundle in isolation and exercise its embedded CLI and core."""

import contextlib
import hashlib
import json
import os
from pathlib import Path
import plistlib
import subprocess
import sys
import tempfile
import time


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def output(*args):
    return subprocess.check_output(args, text=True, timeout=30, stderr=subprocess.STDOUT).strip()


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def inspect(bundle):
    """Check the final copies, including the extension loaded outside the main app."""
    share = bundle / "Contents/PlugIns/TasklineShare.appex"
    versions = []
    executables = {"helper": bundle / "Contents/Helpers/taskline"}
    for kind, container, suffix in (("app", bundle, ""), ("share", share, ".share")):
        contents = container / "Contents"
        info = plistlib.loads((contents / "Info.plist").read_bytes())
        require(info["CFBundleIdentifier"] == "com.stokaro.taskline" + suffix, kind + " identifier")
        require(info["LSMinimumSystemVersion"] in ("26.0", "26.0.0"), kind + " deployment target")
        versions.append((info["CFBundleShortVersionString"], info["CFBundleVersion"]))
        executables[kind] = contents / "MacOS" / info["CFBundleExecutable"]
    require(versions[0] == versions[1], "app and Share versions differ")
    output("codesign", "--verify", "--deep", "--strict", bundle)
    output("codesign", "--verify", "--strict", share)
    output("codesign", "--verify", "--strict", executables["helper"])
    adhoc = "Signature=adhoc" in output("codesign", "-dv", bundle).splitlines()
    binaries = {}
    for kind, binary in executables.items():
        archs = output("lipo", "-archs", binary).split()
        require("arm64" in archs, kind + " lacks arm64")
        binaries[kind] = {"architectures": archs, "sha256": sha256(binary)}
    return {"version": versions[0][0], "build": versions[0][1], "ad_hoc": adhoc,
            "binaries": binaries, "supported": {"macOS": "26.0+", "architectures": ["arm64"]}}


def probe(base, helper, replace):
    """Reach a private store through the installed binary only, without an account."""
    data, runtime = base / "data", base / "run"
    for path in (data, runtime):
        path.mkdir(mode=0o700)
    env = dict(os.environ, TASKLINE_DATA_DIR=str(data), TASKLINE_RUNTIME_DIR=str(runtime))
    backup, archive = base / "backup.sqlite", base / "export.json"

    def cli(*args):
        return json.loads(subprocess.check_output([helper, *args, "--json"], env=env, timeout=30))

    def tasks():
        return cli("task", "list")["tasks"]

    @contextlib.contextmanager
    def serving():
        with subprocess.Popen([helper, "core", "serve-local"], env=env,
                              stdout=subprocess.DEVNULL) as core:
            try:
                deadline = time.monotonic() + 30
                while core.poll() is None and time.monotonic() < deadline:
                    if subprocess.run([helper, "task", "list"], env=env, timeout=10,
                                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0:
                        break
                    time.sleep(0.1)
                else:
                    raise RuntimeError("installed core failed to start")
                yield
            finally:
                core.terminate()
                try:
                    code = core.wait(timeout=20)
                except subprocess.TimeoutExpired:
                    core.kill()
                    raise
            require(code == 0, "core failed to shut down cleanly")

    with serving():
        require(not tasks(), "expected an isolated empty store")
        cli("task", "add", "Review the local release")
        before = tasks()
        require(len(before) == 1 and before[0]["id"] and before[0]["title"] == "Review the local release",
                "capture did not persist")
        schema = cli("store", "backup", backup)["schema_version"]
        exported = cli("store", "export", archive)
        manifest = json.loads(archive.read_bytes())["manifest"]
        require(exported["schema_version"] == schema == manifest["schema_version"], "schema mismatch")
        require(manifest["tables"]["tasks"]["rows"] == 1, "task missing from export")

    replace()
    with serving():
        require(tasks() == before, "reinstall lost or changed the task")
        cli("task", "add", "Check the recovery copy")
        require(len(tasks()) == 2, "second capture failed")

    restored = cli("store", "restore", backup)
    require(restored["schema_version"] == schema and restored["store_id"] == manifest["store_id"],
            "restored a different store")
    require(Path(restored["recovery"]).is_file(), "missing pre-restore copy")
    restored_tasks = next(table for table in restored["tables"] if table["name"] == "tasks")
    require(restored_tasks["sha256"] == manifest["tables"]["tasks"]["sha256"], "task digest changed")
    with serving():
        require(tasks() == before, "restored tasks differ")
    return {"schema": schema, "verified": ["capture", "backup", "export", "reinstall", "restore"]}


def helper_modules(info):
    """Record the modules actually linked into the installed helper."""
    require(info["Path"] == "github.com/stokaro/taskline/cmd/taskline", "wrong helper")
    settings = {item["Key"]: item["Value"] for item in info["Settings"]}
    for key, expected in (("GOOS", "darwin"), ("GOARCH", "arm64"),
                          ("CGO_ENABLED", "1"), ("-trimpath", "true")):
        require(settings.get(key) == expected, "unexpected helper setting " + key)
    modules = {}
    for dep in info["Deps"]:
        name = dep["Path"]
        require(name and name not in modules and not dep.get("Replace"), "ambiguous module " + name)
        require(dep["Version"] and dep["Sum"].startswith("h1:"), "unversioned module " + name)
        modules[name] = {"version": dep["Version"], "sum": dep["Sum"]}
    require(modules, "no helper modules")
    return modules


def verify(source, base, helper_hash):
    installed = base / "Applications/Taskline.app"
    installed.parent.mkdir()
    original = inspect(source)

    def stage():
        copy = base / "staging" / installed.name
        copy.parent.mkdir(exist_ok=True)
        output("ditto", source, copy)
        require(inspect(copy) == original, "staging changed the bundle")
        return copy

    def replace():
        # Leave the first installation usable until a complete copy is ready.
        candidate = stage()
        installed.rename(base / "previous.app")
        candidate.rename(installed)
        require(inspect(installed) == original, "replacement changed the bundle")

    stage().rename(installed)
    require(inspect(installed) == original, "installation changed the bundle")
    helper = installed / "Contents/Helpers/taskline"
    modules = helper_modules(json.loads(output("go", "version", "-m", "-json", helper)))
    result = probe(base, helper, replace)
    return dict(original, **result, tree=output("git", "rev-parse", "HEAD^{tree}"),
                commit=output("git", "rev-parse", "HEAD"), helper_modules=modules,
                swift=output("xcrun", "swiftc", "--version"),
                macOS_sdk=output("xcrun", "--sdk", "macosx", "--show-sdk-version"),
                macOS=output("sw_vers", "-productVersion"), hardware=output("sysctl", "-n", "hw.model"),
                xcode=output("xcodebuild", "-version"), go=output("go", "version"),
                xcodegen=output("xcodegen", "--version"), helper_before_signing_sha256=helper_hash)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="tl-", dir="/tmp") as directory:
        report = verify(Path(sys.argv[1]), Path(directory).resolve(), sys.argv[2])
    encoded = json.dumps(report, indent=2, sort_keys=True)
    Path(sys.argv[3]).write_text(encoded + "\n", encoding="utf-8")
    print(encoded)
