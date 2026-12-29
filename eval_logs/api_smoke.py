#!/usr/bin/env python3
"""Run a short live API smoke sequence against a solved workspace."""

import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
WORKSPACE = ROOT / "workspace"


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def call(base, method, path, body=None, headers=None):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    final_headers = dict(headers or {})
    if body is not None:
        final_headers.setdefault("Content-Type", "application/json")
    request = urllib.request.Request(base + path, data=data, headers=final_headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=10) as response:
            return response.status, json.loads(response.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        return exc.code, json.loads(exc.read().decode("utf-8"))


def show(label, status, payload):
    print(f"{label} status={status}")
    print(json.dumps(payload, indent=2, sort_keys=True))


def main():
    go = shutil.which("go") or "/usr/local/go/bin/go"
    with tempfile.TemporaryDirectory(prefix="order-ledger-smoke-") as temp:
        binary = Path(temp) / "order-ledger"
        env = os.environ.copy()
        env.update({"GOPROXY": "off", "GOSUMDB": "off"})
        build = subprocess.run([go, "build", "-o", str(binary), "./cmd/server"], cwd=WORKSPACE, env=env, capture_output=True, text=True, timeout=120)
        if build.returncode != 0:
            print(build.stdout)
            print(build.stderr)
            return build.returncode
        port = free_port()
        env["PORT"] = str(port)
        env["ORDER_LEDGER_DATA_FILE"] = str(Path(temp) / "ledger.state")
        process = subprocess.Popen([str(binary)], cwd=WORKSPACE, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        base = f"http://127.0.0.1:{port}"
        try:
            deadline = time.time() + 15
            while True:
                try:
                    status, payload = call(base, "GET", "/health")
                    break
                except OSError:
                    if time.time() > deadline:
                        raise
                    time.sleep(0.05)
            show("GET /health", status, payload)
            status, preview = call(base, "GET", "/api/v2/migrations/orders/preview")
            show("GET /api/v2/migrations/orders/preview", status, preview)
            status, report = call(base, "POST", "/api/v2/migrations/orders/run", {}, {"X-Actor": "smoke-ops"})
            show("POST /api/v2/migrations/orders/run", status, report)
            status, summary = call(base, "GET", "/api/v2/orders/summary")
            show("GET /api/v2/orders/summary", status, summary)
            body = {
                "external_ref": "EXT-SMOKE-1",
                "customer_ref": "CUST-SMOKE",
                "currency": "USD",
                "items": [{"sku": "NOTEBOOK-A5", "quantity": 2, "unit_price_cents": 1900}],
            }
            status, created = call(base, "POST", "/api/v2/orders", body, {"X-Actor": "smoke-ops", "Idempotency-Key": "smoke-create-1"})
            show("POST /api/v2/orders", status, created)
            status, moved = call(
                base,
                "POST",
                f"/api/v2/orders/{created['id']}/transition",
                {"to_status": "authorized", "reason": "smoke check"},
                {"X-Actor": "smoke-ops", "If-Match": "1"},
            )
            show("POST transition", status, moved)
            status, ledger = call(base, "GET", "/api/v2/ledger?type=ORDER_TRANSITION&limit=5")
            show("GET /api/v2/ledger?type=ORDER_TRANSITION", status, ledger)
            status, verified = call(base, "GET", "/api/v2/ledger/verify")
            show("GET /api/v2/ledger/verify", status, verified)
            ok = (
                preview.get("checksum") == report.get("checksum")
                and summary.get("total_orders") == 238
                and created.get("total_cents") == 4613
                and moved.get("status") == "authorized"
                and verified.get("valid") is True
            )
            print(f"api smoke result: {'pass' if ok else 'fail'}")
            return 0 if ok else 1
        finally:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)


if __name__ == "__main__":
    sys.exit(main())
