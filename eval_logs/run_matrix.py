#!/usr/bin/env python3
"""Regenerate executed evidence logs for the clean-checkout gate, nop,
reference, alternative, clean apply, and negative controls."""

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
    "clean_environment.txt",
    "clean_apply.txt",
    "api_smoke.txt",
    "alpine_verify.txt",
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
    (LOG_DIR / name).write_text(text.rstrip() + "\n", encoding="utf-8")


def verifier_sections(repo, env, include_go_tests=False):
    sections = []
    if include_go_tests:
        code, output = run(["go", "test", "./..."], repo / "workspace", env)
        sections.append(("go tests", "cd workspace && go test ./...", code, output))
        if code != 0:
            return sections, code
    code, output = run(["sh", "eval_logs/run_verify.sh", "--workspace-only"], repo, env)
    sections.append(
        (
            "behavior verifier",
            "sh eval_logs/run_verify.sh --workspace-only",
            code,
            output,
        )
    )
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


def clean_apply_sections(base, env):
    """Apply both solutions with a PATH that has no patch or git executable."""
    restricted_bin = base / "restricted-bin"
    restricted_bin.mkdir()
    tools = {
        "bash": shutil.which("bash", path=env["PATH"]),
        "sh": shutil.which("sh", path=env["PATH"]),
        "python3": sys.executable,
        "dirname": shutil.which("dirname", path=env["PATH"]),
        "go": shutil.which("go", path=env["PATH"]) or "/usr/local/go/bin/go",
    }
    for name, target in tools.items():
        if not target or not Path(target).exists():
            raise RuntimeError(f"required clean-apply tool is unavailable: {name}")
        (restricted_bin / name).symlink_to(target)

    restricted_env = env.copy()
    restricted_env.update(
        {
            "PATH": str(restricted_bin),
            "CGO_ENABLED": "0",
            "GOFLAGS": "-mod=mod",
            "GOPROXY": "off",
            "GOSUMDB": "off",
            "GOCACHE": str(base / "go-cache"),
            "GOPATH": str(base / "go-path"),
        }
    )

    sections = []
    probe = (
        "command -v patch || echo patch=absent; "
        "command -v git || echo git=absent; "
        "command -v python3; command -v go"
    )
    code, output = run(["bash", "-c", probe], ROOT, restricted_env)
    output = output.replace(str(restricted_bin), "<restricted-bin>")
    sections.append(
        (
            "restricted PATH probe",
            "PATH=<restricted-bin> bash -c 'command -v patch; command -v git; command -v python3; command -v go'",
            code,
            output,
        )
    )
    if code != 0 or "patch=absent" not in output or "git=absent" not in output:
        return sections, 1

    for label, script in [
        ("reference", "solution/solve.sh"),
        ("alternative", "solution/alt_impl/apply_alt_impl.sh"),
    ]:
        repo = base / f"clean-{label}"
        copy_repo(repo)
        code, output = run(["bash", script], repo, restricted_env)
        sections.append(
            (f"clean {label} apply", f"PATH=<restricted-bin> bash {script}", code, output)
        )
        if code != 0:
            return sections, code
        more, code = verifier_sections(repo, restricted_env, include_go_tests=True)
        for title, command, section_code, section_output in more:
            sections.append(
                (
                    f"clean {label} {title}",
                    f"PATH=<restricted-bin> {command}",
                    section_code,
                    section_output,
                )
            )
        if code != 0:
            return sections, code
    return sections, 0


def alpine_verify_sections(base, env):
    """Run the default clean-checkout gate with only sh, dirname, and go."""
    restricted_bin = base / "alpine-restricted-bin"
    restricted_bin.mkdir()
    tools = {
        "sh": shutil.which("sh", path=env["PATH"]),
        "dirname": shutil.which("dirname", path=env["PATH"]),
        "go": shutil.which("go", path=env["PATH"]) or "/usr/local/go/bin/go",
    }
    for name, target in tools.items():
        if not target or not Path(target).exists():
            raise RuntimeError(f"required Alpine verify tool is unavailable: {name}")
        (restricted_bin / name).symlink_to(target)

    restricted_env = {
        "PATH": str(restricted_bin),
        "HOME": str(base / "alpine-home"),
        "GOCACHE": str(base / "alpine-go-cache"),
        "GOPATH": str(base / "alpine-go-path"),
        "TMPDIR": str(base / "alpine-tmp"),
    }
    for key in ("HOME", "GOCACHE", "GOPATH", "TMPDIR"):
        Path(restricted_env[key]).mkdir(parents=True, exist_ok=True)

    repo = base / "alpine-clean-checkout"
    copy_repo(repo)
    probe = (
        "command -v python3 || echo python3=absent; "
        "command -v bash || echo bash=absent; "
        "command -v patch || echo patch=absent; "
        "command -v git || echo git=absent; "
        "command -v sh; command -v dirname; command -v go; go version"
    )
    sections = []
    code, output = run(["sh", "-c", probe], repo, restricted_env)
    output = output.replace(str(restricted_bin), "<restricted-bin>")
    sections.append(
        (
            "restricted PATH probe",
            "PATH=<restricted-bin> sh -c 'command -v python3 || echo python3=absent; "
            "command -v bash || echo bash=absent; "
            "command -v patch || echo patch=absent; "
            "command -v git || echo git=absent; "
            "command -v sh; command -v dirname; command -v go; go version'",
            code,
            output,
        )
    )
    if code != 0 or any(
        marker not in output
        for marker in (
            "python3=absent",
            "bash=absent",
            "patch=absent",
            "git=absent",
        )
    ):
        return sections, 1

    code, output = run(["sh", "eval_logs/run_verify.sh"], repo, restricted_env)
    output = output.replace(str(restricted_bin), "<restricted-bin>")
    sections.append(
        (
            "clean checkout end-to-end gate",
            "PATH=<restricted-bin> sh eval_logs/run_verify.sh",
            code,
            output,
        )
    )
    return sections, code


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
    go_bin = shutil.which("go", path=env.get("PATH", ""))
    go_dir = str(Path(go_bin).parent) if go_bin else "/usr/local/go/bin"
    env["PATH"] = go_dir + ":" + env.get("PATH", "")
    failures = []
    with tempfile.TemporaryDirectory(prefix="order-ledger-matrix-", dir=Path.home() / "work") as temp:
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

        if code == 0:
            clean_sections = []
            clean_env = env.copy()
            clean_env.update({"GOPROXY": "off", "GOSUMDB": "off", "GOFLAGS": "-mod=mod"})
            for command, cwd in [
                (["go", "version"], reference),
                (["go", "env", "GOPROXY", "GOSUMDB", "GOFLAGS"], reference),
                (["go", "list", "-m", "all"], reference / "workspace"),
                ([sys.executable, "--version"], reference),
            ]:
                clean_code, clean_output = run(command, cwd, clean_env)
                label = " ".join(command)
                if cwd.name == "workspace":
                    label = "cd workspace && " + label
                clean_sections.append(("clean environment", label, clean_code, clean_output))
                if clean_code != 0:
                    failures.append("clean environment capture failed")
                    break
            write_log("clean_environment.txt", clean_sections)
            smoke_code, smoke_output = run([sys.executable, "eval_logs/api_smoke.py"], reference, env)
            write_log("api_smoke.txt", [("api smoke", "python3 eval_logs/api_smoke.py", smoke_code, smoke_output)])
            print(f"api smoke exit_code={smoke_code}")
            if smoke_code != 0:
                failures.append("api smoke failed")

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

        sections, clean_code = clean_apply_sections(base, env)
        write_log("clean_apply.txt", sections)
        print(f"clean apply exit_code={clean_code}")
        if clean_code != 0:
            failures.append("clean apply failed")

        sections, alpine_code = alpine_verify_sections(base, env)
        write_log("alpine_verify.txt", sections)
        print(f"alpine clean checkout exit_code={alpine_code}")
        if alpine_code != 0:
            failures.append("alpine clean checkout gate failed")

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
                'func (s *Store) RunMigration(actor string) (domain.MigrationReport, error) {\n\ts.mu.Lock()\n\tdefer s.mu.Unlock()\n\tif s.state.Migration.State == "completed" {',
                'func (s *Store) RunMigration(actor string) (domain.MigrationReport, error) {\n\ts.mu.Lock()\n\tdefer s.mu.Unlock()\n\tif false && s.state.Migration.State == "completed" {',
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
            code, output = run(
                ["sh", "eval_logs/run_verify.sh", "--workspace-only"], repo, env
            )
            negative_sections.append(
                (
                    name,
                    f"control {index}: {name} then sh eval_logs/run_verify.sh --workspace-only",
                    code,
                    output,
                )
            )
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
    print(
        "matrix result: clean checkout gate passed, nop workspace-only failed, "
        "reference passed, alternative passed, clean apply passed, "
        "4 negative controls failed, license scan passed"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
