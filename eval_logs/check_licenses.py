#!/usr/bin/env python3
"""Scan declared dependencies and imports for license hygiene."""

import ast
import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
ALLOWED_BASES = {"golang:1.23-bookworm", "alpine:3.20"}
COPYLEFT = {"GPL", "AGPL", "LGPL", "MPL"}


def main():
    failures = []

    go_mod = (ROOT / "workspace" / "go.mod").read_text(encoding="utf-8")
    if re.search(r"(?m)^\s*require\b", go_mod):
        failures.append("workspace/go.mod declares a third party requirement")
    else:
        print("PASS go module has no third party requirements")
    if (ROOT / "workspace" / "go.sum").exists():
        failures.append("workspace/go.sum exists despite the standard library only rule")
    else:
        print("PASS no go.sum file is needed")

    go_imports = set()
    for path in list((ROOT / "workspace").rglob("*.go")) + list((ROOT / "eval_logs").glob("*.go")) + list((ROOT / "solution").rglob("*.patch")):
        text = path.read_text(encoding="utf-8", errors="ignore")
        go_imports.update(re.findall(r'(?m)^\+?\s*(?:[a-z_]+\s+)?"([a-z0-9_./-]+)"\s*$', text))
    external = sorted(item for item in go_imports if "." in item.split("/")[0] and not item.startswith("orderledger"))
    if external:
        failures.append("external Go imports found: " + ", ".join(external))
    else:
        print("PASS Go imports are standard library or local packages")

    python_imports = set()
    for path in list((ROOT / "eval_logs").glob("*.py")) + list((ROOT / "solution").glob("*.py")):
        tree = ast.parse(path.read_text(encoding="utf-8"))
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                python_imports.update(alias.name.split(".")[0] for alias in node.names)
            elif isinstance(node, ast.ImportFrom) and node.module:
                python_imports.add(node.module.split(".")[0])
    external_python = sorted(python_imports - set(sys.stdlib_module_names))
    if external_python:
        failures.append("external Python imports found: " + ", ".join(external_python))
    else:
        print("PASS Python imports are standard library only")

    dockerfile = (ROOT / "Dockerfile").read_text(encoding="utf-8")
    bases = re.findall(r"(?im)^FROM\s+(\S+)", dockerfile)
    if set(bases) != ALLOWED_BASES:
        failures.append("unexpected container bases: " + ", ".join(bases))
    else:
        print("PASS container bases are pinned and inventoried")

    inventory = json.loads((ROOT / "eval_logs" / "spdx_inventory.json").read_text(encoding="utf-8"))
    declared = {component["spdx"] for component in inventory["components"]}
    if declared & COPYLEFT or inventory["copyleft_dependencies"]:
        failures.append("SPDX inventory declares a copyleft dependency")
    else:
        print("PASS SPDX inventory has zero copyleft dependencies")

    license_text = (ROOT / "LICENSE").read_text(encoding="utf-8")
    provenance = (ROOT / "LICENSING.md").read_text(encoding="utf-8")
    if "MIT License" not in license_text:
        failures.append("LICENSE is not MIT")
    if "AI model training" not in provenance or "AI model" not in provenance or "evaluation" not in provenance:
        failures.append("LICENSING.md lacks the training and evaluation grant")
    if not failures:
        print("PASS MIT license and provenance grant are present")

    if (ROOT / "docs" / "openapi.yaml").is_file() and (ROOT / "solution" / "apply_solution.py").is_file():
        print("PASS OpenAPI contract and standard library patch applier are present")
    else:
        failures.append("OpenAPI contract or standard library patch applier is missing")

    print(f"license checks: {7 - len(failures)} passed, {len(failures)} failed")
    for failure in failures:
        print("FAIL " + failure)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
