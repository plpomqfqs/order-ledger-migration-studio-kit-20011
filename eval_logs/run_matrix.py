#!/usr/bin/env python3
"""Regenerate executed evidence logs for nop, reference, alt, and controls."""

import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
LOG_DIR = ROOT / "eval_logs"
LOG_NAMES = {
    "unmodified_fail.txt",
    "patched_pass.txt",
    "alt_impl_pass.txt",
    "negative_suite.txt",
    "spdx_scan.txt",
    "container_mirror.txt",
}


def run(command, cwd, env=None, timeout=180):
    result = subprocess.run(
        command,
        cwd=cwd,
        env=env,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    output = result.stdout
    if result.stderr:
        output += result.stderr
    return result.returncode, output


def copy_repo(destination):
    def ignore(directory, names):
        ignored = []
        for name in names:
            if name == ".git" or name == "__pycache__":
                ignored.append(name)
            elif Path(directory) == LOG_DIR and name in LOG_NAMES:
                ignored.append(name)
            elif Path(directory) == ROOT and name == "SHA256SUMS":
                ignored.append(name)
        return ignored

    shutil.copytree(ROOT, destination, ignore=ignore)


def write_log(name, sections):
    text = ""
    for title, command, code, output in sections:
        text += f"$ {command}\n"
        text += output
        if output and not output.endswith("\n"):
            text += "\n"
        text += f"exit_code={code}\n\n"
    (LOG_DIR / name).write_text(text, encoding="utf-8")


def verifier_sections(repo, env, include_go_tests=False):
    sections = []
    if include_go_tests:
        code, output = run(["go", "test", "./..."], repo / "workspace", env)
        sections.append(("go tests", "cd workspace && go test ./...", code, output))
        if code != 0:
            return sections, code
    code, output = run(["bash", "eval_logs/run_verify.sh"], repo, env)
    sections.append(("behavior verifier", "bash eval_logs/run_verify.sh", code, output))
    return sections, code


def mutate(repo, relative, old, new):
    path = repo / relative
    text = path.read_text(encoding="utf-8")
    if old not in text:
        raise RuntimeError(f"mutation anchor missing in {relative}: {old}")
    path.write_text(text.replace(old, new, 1), encoding="utf-8")


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def container_mirror(repo, env):
    sections = []
    build_env = env.copy()
    build_env.update({"CGO_ENABLED": "0", "GOFLAGS": "-mod=mod", "GOPROXY": "off", "GOSUMDB": "off"})
    for command in (["go", "vet", "./..."], ["go", "test", "./..."]):
        code, output = run(command, repo / "workspace", build_env)
        sections.append(("container step", "cd workspace && " + " ".join(command), code, output))
        if code != 0:
            return sections, code
    binary = repo / "order-ledger-mirror"
    code, output = run(
        ["go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(binary), "./cmd/server"],
        repo / "workspace",
        build_env,
    )
    sections.append(("container build", "cd workspace && CGO_ENABLED=0 GOPROXY=off go build -trimpath -o order-ledger-mirror ./cmd/server", code, output))
    if code != 0:
        return sections, code
    port = free_port()
    server_env = build_env.copy()
    server_env["PORT"] = str(port)
    server_env.pop("ORDER_LEDGER_DATA_FILE", None)
    process = subprocess.Popen([str(binary)], cwd=repo, env=server_env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    try:
        deadline = time.time() + 10
        health_code = 1
        health_output = ""
        while time.time() < deadline:
            health_code, health_output = run([str(binary), "healthcheck"], repo, server_env, timeout=10)
            if health_code == 0:
                break
            time.sleep(0.1)
        sections.append(("healthcheck", "order-ledger-mirror healthcheck", health_code, health_output))
        return sections, health_code
    finally:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)


def main():
    env = os.environ.copy()
    env["PATH"] = "/usr/local/go/bin:" + env.get("PATH", "")
    failures = []
    with tempfile.TemporaryDirectory(prefix="order-ledger-matrix-") as temp:
        base = Path(temp)

        nop = base / "nop"
        copy_repo(nop)
        sections, code = verifier_sections(nop, env)
        write_log("unmodified_fail.txt", sections)
        print(f"nop exit_code={code}")
        if code == 0:
            failures.append("nop unexpectedly passed")

        reference = base / "reference"
        copy_repo(reference)
        code, output = run(["bash", "solution/solve.sh"], reference, env)
        sections = [("apply reference", "bash solution/solve.sh", code, output)]
        if code == 0:
            more, code = verifier_sections(reference, env, include_go_tests=True)
            sections.extend(more)
        write_log("patched_pass.txt", sections)
        print(f"reference exit_code={code}")
        if code != 0:
            failures.append("reference failed")

        if code == 0:
            sections, mirror_code = container_mirror(reference, env)
            write_log("container_mirror.txt", sections)
            print(f"container mirror exit_code={mirror_code}")
            if mirror_code != 0:
                failures.append("container mirror failed")

        alternative = base / "alternative"
        copy_repo(alternative)
        code, output = run(["bash", "solution/alt_impl/apply_alt_impl.sh"], alternative, env)
        sections = [("apply alternative", "bash solution/alt_impl/apply_alt_impl.sh", code, output)]
        if code == 0:
            more, code = verifier_sections(alternative, env, include_go_tests=True)
            sections.extend(more)
        write_log("alt_impl_pass.txt", sections)
        print(f"alternative exit_code={code}")
        if code != 0:
            failures.append("alternative failed")

        controls = [
            (
                "idempotency conflict skipped",
                "workspace/internal/store/store.go",
                "if record.Fingerprint != print {",
                "if false && record.Fingerprint != print {",
            ),
            (
                "shipped order can reopen",
                "workspace/internal/domain/order.go",
                'case "shipped":\n\t\treturn to == "refunded"',
                'case "shipped":\n\t\treturn to == "refunded" || to == "pending"',
            ),
            (
                "migration rerun appends events",
                "workspace/internal/store/store.go",
                'if s.state.Migration.State == "completed" {\n\t\treport := s.state.Migration',
                'if false && s.state.Migration.State == "completed" {\n\t\treport := s.state.Migration',
            ),
            (
                "half cent rounding truncated",
                "workspace/internal/domain/order.go",
                "if fraction[2] >= '5' {",
                "if fraction[2] > '9' {",
            ),
        ]
        negative_sections = []
        for index, (name, relative, old, new) in enumerate(controls, start=1):
            repo = base / f"negative-{index}"
            copy_repo(repo)
            code, output = run(["bash", "solution/solve.sh"], repo, env)
            if code != 0:
                negative_sections.append((name, f"control {index}: {name}", code, output))
                failures.append(f"negative control {index} setup failed")
                continue
            mutate(repo, relative, old, new)
            code, output = run(["bash", "eval_logs/run_verify.sh"], repo, env)
            negative_sections.append((name, f"control {index}: {name} then bash eval_logs/run_verify.sh", code, output))
            print(f"negative {index} exit_code={code}")
            if code == 0:
                failures.append(f"negative control {index} unexpectedly passed")
        write_log("negative_suite.txt", negative_sections)

    code, output = run([sys.executable, "eval_logs/check_licenses.py"], ROOT, env)
    write_log("spdx_scan.txt", [("license scan", "python3 eval_logs/check_licenses.py", code, output)])
    print(f"license exit_code={code}")
    if code != 0:
        failures.append("license scan failed")

    if failures:
        print("matrix failures: " + ", ".join(failures))
        return 1
    print("matrix result: nop failed, reference passed, alternative passed, 4 negative controls failed, license scan passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
