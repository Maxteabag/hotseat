"""Collect notices from the exact modules linked into the release binaries."""
import os
from pathlib import Path
import subprocess

modules = {}
for system in ("linux", "darwin"):
    for arch in ("amd64", "arm64"):
        env = dict(os.environ, GOOS=system, GOARCH=arch, CGO_ENABLED="0")
        rows = subprocess.check_output(
            ["go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}}|{{.Dir}}{{end}}{{end}}", "./cmd/hotseat"],
            env=env, text=True,
        )
        for row in rows.splitlines():
            if row:
                name, folder = row.split("|", 1)
                modules[name] = Path(folder)
goroot = Path(subprocess.check_output(["go", "env", "GOROOT"], text=True).strip())
modules["Go runtime and standard library"] = goroot
parts = []
for name, folder in sorted(modules.items()):
    files = sorted(p for p in folder.iterdir() if p.is_file() and
                   p.name.upper().startswith(("LICENSE", "LICENCE", "COPYING", "NOTICE")))
    if not files:
        raise SystemExit(f"Missing licence for {name}")
    for file in files:
        parts.append(f"{name} — {file.name}\n\n{file.read_text(encoding='utf-8').strip()}\n")
Path("THIRD_PARTY_NOTICES").write_text("\n".join(parts), encoding="utf-8")
print("Included notices for", len(modules), "modules including Go")
