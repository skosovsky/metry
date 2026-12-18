"""Compare Go discovery with selection, retaining the actual test event stream."""
import collections
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile

profile, prefix = sys.argv[1:]
tag = "" if profile in ("bench", "cover") else profile
race = [] if profile in ("bench", "cover", "fuzz") else ["-race"]
flags = [*race, "-count=1"]
if profile == "fuzz":
    prefix = "Fuzz"
elif profile == "bench":
    prefix = "Benchmark"
scope = ["-tags=" + tag] if tag else []


def discover(tags):
    names = set()
    if not subprocess.check_output(["go", "list", *race, *tags, "./..."], text=True).strip():
        return names
    result = subprocess.check_output(
        ["go", "test", "-json", *flags, *tags, "-list=^(Test|Example|Fuzz|Benchmark)", "./..."], text=True)
    for line in result.splitlines():
        event = json.loads(line)
        name = event.get("Output", "").strip()
        if name.startswith(("Test", "Example", "Fuzz", "Benchmark")) and len(name.split()) == 1:
            names.add((event["Package"], name))
    return names


def files(tags, mode=race):
    template = ('{{$p := .ImportPath}}{{$d := .Dir}}'
                '{{range .TestGoFiles}}{{println $p $d .}}{{end}}'
                '{{range .XTestGoFiles}}{{println $p $d .}}{{end}}')
    data = subprocess.check_output(["go", "list", *mode, *tags, "-f", template, "./..."], text=True)
    return set(data.splitlines())


inventory = discover(scope)
ordinary = discover([]) if tag else set()
selected = {test for test in inventory if test[1].startswith(prefix) and (profile == "bench" or not test[1].startswith("Benchmark"))}
for pkg, name in sorted(inventory):
    print(profile or "unit", pkg, name, "selected" if (pkg, name) in selected else "excluded")
missing = inventory - ordinary - selected if tag else set()
def declarations(entries):
    for entry in entries:
        package, filename = entry.split(" ", 1)
        directory, name = filename.rsplit(" ", 1)
        source = (Path(directory) / name).read_text()
        for function in re.findall(r"(?m)^\s*func\s+(\w+)\s*\(", source):
            yield package, function


if tag:
    # A tagged definition can replace a !tag test with the same package and name.
    specific = set(declarations(files(scope) - files([])))
    missing.update((specific & inventory) - selected)
if not profile:
    # Seed runs under -race do not exercise a campaign or benchmark.
    targets = {key for key in inventory if key[1].startswith(("Fuzz", "Benchmark"))}
    if targets:
        race_only = targets.intersection(declarations(files([]) - files([], [])))
        if race_only:
            sys.exit(f"targets outside bench/fuzz profiles: {sorted(race_only)}")
if profile == "fuzz":
    missing.update(key for key in ordinary - inventory if key[1].startswith("Fuzz"))
if missing:
    sys.exit(f"tagged tests outside {prefix}: {sorted(missing)}")

def run(args, required):
    counts = collections.Counter()
    finished = set()
    with subprocess.Popen(["go", "test", "-json", *flags, *scope, *args],
                          stdout=subprocess.PIPE, text=True) as proc:
        for line in proc.stdout:
            print(line, end="")
            event = json.loads(line)
            if "Test" not in event:
                continue
            action = event["Action"]
            # Go emits run and measurement output without a per-benchmark pass.
            if profile == "bench" and action == "run":
                finished.add((event["Package"], event["Test"]))
            if action in ("pass", "fail", "skip"):
                counts[action] += 1
                finished.add((event["Package"], event["Test"]))
        status = proc.wait()
    print(profile or "unit", "exit", status, "events", dict(counts),
          "excluded", len(inventory - selected))
    if status:
        sys.exit(status)
    if required - finished:
        sys.exit(f"missing results: {sorted(required - finished)}")
    if counts["skip"]:
        sys.exit("required test skipped")


if profile == "fuzz":
    for pkg, name in sorted(selected):
        run(["-run=^$", "-fuzz=^" + name + "$", "-fuzztime=30s", "-timeout=90s", pkg], {(pkg, name)})
    if not selected:
        print("fuzz: no targets", "excluded", len(inventory))
elif profile == "bench":
    run(["-run=^$", "-bench=.", "-benchmem", "./..."], selected)
elif profile == "cover":
    with tempfile.TemporaryDirectory() as directory:
        output = directory + "/coverage.out"
        run(["-coverprofile=" + output, "./..."], selected)
        subprocess.run(["go", "tool", "cover", "-func=" + output], check=True)
else:
    run(["-timeout=30m", "-run=^" + prefix, "./..."], selected)
