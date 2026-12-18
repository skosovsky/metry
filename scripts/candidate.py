"""Build the file proxy in dependency order and check the external graph."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import zipfile

state = Path(sys.argv[1])
version = (state / "version").read_text().strip()
paths = (state / "module-paths").read_text().splitlines()
dirs = dict(zip(paths, map(Path, (state / "modules").read_text().splitlines()), strict=True))
if not dirs or len(paths) != len(dirs):
    sys.exit("invalid inventory")


def go(directory, *args):
    return subprocess.check_output(["go", *args], cwd=directory, text=True).strip()


pending = {}
for path, directory in dirs.items():
    mod = json.loads(go(directory, "mod", "edit", "-json"))
    if mod["Module"]["Path"] != path or mod.get("Replace"):
        sys.exit(f"wrong path or replacement in {directory}")
    pending[path] = []
    for dep in mod.get("Require") or []:
        if dep["Path"] in dirs:
            if dep["Version"] != version:
                sys.exit("wrong internal version")
            pending[path].append(dep["Path"])

while pending:
    path = next((p for p, deps in pending.items() if not pending.keys() & set(deps)), None)
    if not path:
        sys.exit("cyclic internal module dependencies")
    directory = dirs[path]
    for dep in pending.pop(path):
        go(directory, "mod", "download", dep)
    escaped = re.sub("[A-Z]", lambda m: "!" + m[0].lower(), path)
    proxy = state / "proxy" / escaped / "@v"
    proxy.mkdir(parents=True, exist_ok=True)
    (proxy / "list").write_text(version + "\n")
    (proxy / (version + ".info")).write_text(json.dumps(
        {"Version": version, "Time": "2026-01-01T00:00:00Z"}))
    (proxy / (version + ".mod")).write_bytes((directory / "go.mod").read_bytes())
    with zipfile.ZipFile(proxy / (version + ".zip"), "w") as archive:
        for parent, children, files in os.walk(directory):
            base = Path(parent)
            children[:] = [n for n in children if n not in (".git", "vendor")
                           and not (base / n / "go.mod").exists()]
            for name in files:
                file = base / name
                if file.is_file() and not file.is_symlink():
                    archive.write(file, f"{path}@{version}/{file.relative_to(directory)}")
        if directory != Path(".") and not (directory / "LICENSE").exists() and Path("LICENSE").exists():
            archive.write("LICENSE", f"{path}@{version}/LICENSE")

consumer = state / "consumer"
consumer.mkdir(exist_ok=True)
(consumer / "go.mod").write_text("module consumer.invalid/probe\n")
for path in paths:
    go(consumer, "mod", "edit", f"-require={path}@{version}")
    go(consumer, "mod", "download", path)
(consumer / "probe.go").write_text(f'package probe\nimport _ "{paths[0]}"\n')
go(consumer, "build", "-mod=mod", ".")
graph = go(consumer, "list", "-mod=mod", "-m", "all")
print(graph)
if "=>" in graph or not all(f"{p} {version}" in graph.splitlines() for p in paths):
    sys.exit("consumer did not select candidate")
