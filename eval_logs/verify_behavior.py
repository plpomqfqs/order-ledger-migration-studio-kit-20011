#!/usr/bin/env python3
"""Behavior verifier for the order ledger migration task.

The suite builds the workspace service, drives HTTP routes, checks the
console contract, restarts the process against a temporary data file, and
recomputes migration and ledger hashes from public responses.
"""

import concurrent.futures
import hashlib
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
GENESIS = "0" * 64

passed = 0
failed = 0
failures = []


def check(name, condition, detail=""):
    global passed, failed
    if condition:
        passed += 1
        print(f"PASS {name}")
    else:
        failed += 1
        failures.append(name)
        suffix = f" :: {detail}" if detail else ""
        print(f"FAIL {name}{suffix}")


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


class Server:
    def __init__(self, binary, data_file=None):
        self.binary = binary
        self.data_file = data_file
        self.port = free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        self.process = None

    def start(self):
        env = os.environ.copy()
        env["PORT"] = str(self.port)
        if self.data_file:
            env["ORDER_LEDGER_DATA_FILE"] = str(self.data_file)
        else:
            env.pop("ORDER_LEDGER_DATA_FILE", None)
        self.process = subprocess.Popen(
            [str(self.binary)],
            cwd=WORKSPACE,
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        deadline = time.time() + 15
        while time.time() < deadline:
            if self.process.poll() is not None:
                output = self.process.stdout.read() if self.process.stdout else ""
                raise RuntimeError(f"server exited early: {output}")
            try:
                status, _, _, _ = self.request("GET", "/health")
                if status == 200:
                    return
            except OSError:
                pass
            time.sleep(0.05)
        raise RuntimeError("server did not become healthy")

    def stop(self):
        if self.process and self.process.poll() is None:
            self.process.terminate()
            try:
                self.process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=5)
        self.process = None

    def request(self, method, path, body=None, headers=None, raw_body=None):
        data = raw_body
        final_headers = dict(headers or {})
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            final_headers.setdefault("Content-Type", "application/json")
        req = urllib.request.Request(self.base + path, data=data, headers=final_headers, method=method)
        started = time.perf_counter()
        try:
            with urllib.request.urlopen(req, timeout=10) as resp:
                raw = resp.read().decode("utf-8")
                status = resp.status
                response_headers = {key.lower(): value for key, value in resp.headers.items()}
        except urllib.error.HTTPError as exc:
            raw = exc.read().decode("utf-8")
            status = exc.code
            response_headers = {key.lower(): value for key, value in exc.headers.items()}
        elapsed = time.perf_counter() - started
        try:
            parsed = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            parsed = {"raw": raw}
        return status, response_headers, parsed, elapsed


def error_code(payload):
    if isinstance(payload, dict):
        error = payload.get("error")
        if isinstance(error, dict):
            return error.get("code")
        return payload.get("code")
    return None


def fetch_all_orders(server):
    orders = []
    cursor = None
    while True:
        path = "/api/v2/orders?limit=100"
        if cursor:
            path += "&cursor=" + urllib.request.quote(cursor)
        status, _, payload, _ = server.request("GET", path)
        if status != 200 or not isinstance(payload, dict):
            return orders
        orders.extend(payload.get("orders", []))
        cursor = payload.get("next_cursor")
        if not cursor:
            return orders


def event_hash(event):
    text = "|".join([
        str(event["seq"]),
        event["order_id"],
        event["type"],
        event["from_status"],
        event["to_status"],
        event["actor"],
        event["reason"],
        event["occurred_at"],
        event["prev_hash"],
    ])
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def build_binary(temp_dir):
    go = shutil.which("go") or "/usr/local/go/bin/go"
    binary = Path(temp_dir) / "order-ledger"
    env = os.environ.copy()
    env["GOPROXY"] = "off"
    env["GOSUMDB"] = "off"
    result = subprocess.run(
        [go, "build", "-o", str(binary), "./cmd/server"],
        cwd=WORKSPACE,
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    if result.returncode != 0:
        print(result.stdout)
        print(result.stderr)
        raise RuntimeError("go build failed")
    return binary


def main():
    with tempfile.TemporaryDirectory(prefix="order-ledger-verify-") as temp_dir:
        binary = build_binary(temp_dir)
        data_file = Path(temp_dir) / "ledger.state"
        server = Server(binary, data_file)
        try:
            server.start()

            status, headers, payload, _ = server.request("GET", "/health", headers={"X-Request-ID": "verify-request-1"})
            check("health and supplied request id", status == 200 and payload.get("status") == "ok" and payload.get("migrated") is False and headers.get("x-request-id") == "verify-request-1", str(payload))
            status, headers, _, _ = server.request("GET", "/health")
            check("generated request id", status == 200 and bool(headers.get("x-request-id")))

            status, _, html_payload, _ = server.request("GET", "/")
            html = html_payload.get("raw", "") if isinstance(html_payload, dict) else ""
            console_bits = ['id="actor"', 'id="migration-state"', 'id="preview-migration"', 'id="run-migration"', 'id="verify-ledger"', 'id="create-external"', 'id="create-customer"', 'id="create-currency"', 'id="create-sku"', 'id="create-quantity"', 'id="create-price"', 'id="create-discount"', 'id="create-tax"', 'id="create-key"', 'id="create-order"', 'id="status-filter"', 'id="currency-filter"', 'id="apply-filters"', 'id="next-page"', 'id="orders-table"', 'id="selected-order"', 'id="transition-status"', 'id="transition-reason"', 'id="apply-transition"', 'id="ledger-table"', 'id="ledger-result"', 'id="order-summary"', 'role="alert"', "/api/v2/migrations/orders/status", "/api/v2/migrations/orders/preview", "/api/v2/migrations/orders/run", "/api/v2/orders/summary", "/api/v2/ledger/verify", "/api/v2/orders?", "/transition", "/ledger"]
            check("operations console contract", status == 200 and isinstance(html, str) and all(bit in html for bit in console_bits))

            status, _, payload, _ = server.request("GET", "/api/v1/orders")
            legacy = payload.get("orders", []) if isinstance(payload, dict) else []
            by_id = {order.get("id"): order for order in legacy if isinstance(order, dict)}
            check("legacy seed list", status == 200 and payload.get("count") == 240 and len(legacy) == 240 and bool(legacy) and legacy[0].get("id") == "ORD-1001")
            check("legacy fixtures preserved", by_id.get("ORD-1002", {}).get("external_ref") == "EXT-9001" and by_id.get("ORD-1003", {}).get("status_code") == "X" and by_id.get("ORD-1004", {}).get("subtotal") == "19.995")

            status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/status")
            check("migration status before run", status == 200 and payload.get("state") == "not_started" and payload.get("scanned") == 0 and payload.get("quarantine") == [] and payload.get("completed_at") is None, str(payload))
            status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify")
            check("empty ledger verification", status == 200 and payload == {"valid": True, "events": 0, "head_hash": GENESIS}, str(payload))

            status, _, preview, _ = server.request("GET", "/api/v2/migrations/orders/preview")
            if not isinstance(preview, dict):
                preview = {}
            check("migration preview is a dry run", status == 200 and preview.get("state") == "preview" and preview.get("scanned") == 240 and preview.get("migrated") == 238 and preview.get("quarantined") == 2 and preview.get("completed_at") is None and len(preview.get("checksum", "")) == 64, str(preview))
            status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/status")
            check("migration preview does not mutate state", status == 200 and payload.get("state") == "not_started")
            status, _, payload, _ = server.request("GET", "/api/v2/orders/summary")
            check("canonical summary gated before migration", status == 409 and error_code(payload) == "MIGRATION_REQUIRED", str(payload))
            status, _, payload, _ = server.request("GET", "/api/v2/ledger")
            check("global ledger empty before migration", status == 200 and payload.get("events") == [] and payload.get("count") == 0 and payload.get("next_after_seq") is None, str(payload))
            status, _, payload, _ = server.request("GET", "/api/v2/ledger?limit=0")
            check("global ledger rejects invalid limit", status == 400 and error_code(payload) == "INVALID_PAGINATION", str(payload))
            status, _, payload, _ = server.request("GET", "/api/v2/ledger?type=ORDER_DELETED")
            check("global ledger rejects unknown type", status == 400 and error_code(payload) == "INVALID_FILTER", str(payload))

            status, _, payload, _ = server.request("GET", "/api/v2/orders")
            check("canonical list gated before migration", status == 409 and error_code(payload) == "MIGRATION_REQUIRED", str(payload))
            create_probe = {"external_ref": "EXT-GATED-1", "customer_ref": "CUST-GATED", "currency": "USD", "items": [{"sku": "NOTEBOOK-A5", "quantity": 1, "unit_price_cents": 1900}]}
            status, _, payload, _ = server.request("POST", "/api/v2/orders", create_probe, {"X-Actor": "ops", "Idempotency-Key": "gated-key-1"})
            check("canonical create gated before migration", status == 409 and error_code(payload) == "MIGRATION_REQUIRED", str(payload))

            status, _, payload, _ = server.request("POST", "/api/v2/migrations/orders/run", {})
            check("migration requires actor", status == 401 and error_code(payload) == "ACTOR_REQUIRED", str(payload))
            status, _, payload, _ = server.request("POST", "/api/v2/migrations/orders/run", {"unexpected": True}, {"X-Actor": "ops"})
            check("migration rejects unknown fields", status == 400 and error_code(payload) == "INVALID_JSON", str(payload))

            status, _, report, _ = server.request("POST", "/api/v2/migrations/orders/run", {}, {"X-Actor": "ops-migration"})
            if not isinstance(report, dict):
                report = {}
            quarantine = {(item.get("id"), item.get("reason")) for item in report.get("quarantine", []) if isinstance(item, dict)}
            check("migration counts and quarantine", status == 200 and report.get("state") == "completed" and report.get("scanned") == 240 and report.get("migrated") == 238 and report.get("quarantined") == 2 and quarantine == {("ORD-1002", "duplicate_external_ref"), ("ORD-1003", "unknown_status")}, str(report))
            check("migration report completion fields", report.get("already_completed") is False and bool(report.get("completed_at")) and len(report.get("checksum", "")) == 64)

            check("migration preview matches actual run", preview.get("checksum") == report.get("checksum") and preview.get("total_cents") == report.get("total_cents") and preview.get("quarantine") == report.get("quarantine"))
            status, _, payload, _ = server.request("GET", "/health")
            check("health reports migrated", status == 200 and payload.get("migrated") is True)
            status, _, rerun, _ = server.request("POST", "/api/v2/migrations/orders/run", {}, {"X-Actor": "ops-migration"})
            if not isinstance(rerun, dict):
                rerun = {}
            check("migration rerun is idempotent", status == 200 and rerun.get("already_completed") is True and rerun.get("checksum") == report.get("checksum") and rerun.get("total_cents") == report.get("total_cents"))
            status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/preview")
            check("migration preview after completion", status == 200 and payload.get("state") == "completed" and payload.get("already_completed") is True and payload.get("checksum") == report.get("checksum"))
            status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify")
            check("migration ledger event count", status == 200 and payload.get("valid") is True and payload.get("events") == 238, str(payload))

            orders = fetch_all_orders(server)
            lines = []
            for order in sorted(orders, key=lambda item: item.get("id", "") if isinstance(item, dict) else ""):
                lines.append("|".join([str(order.get("id", "")), str(order.get("external_ref", "")), str(order.get("status", "")), str(order.get("total_cents", "")), str(order.get("created_at", ""))]))
            checksum = hashlib.sha256("\n".join(lines).encode("utf-8")).hexdigest()
            check("migration checksum recomputes", len(orders) == 238 and checksum == report.get("checksum"))
            check("migration total recomputes", sum(order.get("total_cents", 0) for order in orders if isinstance(order, dict)) == report.get("total_cents"))

            status, _, summary, _ = server.request("GET", "/api/v2/orders/summary")
            expected_status = {}
            expected_currency = {}
            for order in orders:
                expected_status[order["status"]] = expected_status.get(order["status"], 0) + 1
                expected_currency[order["currency"]] = expected_currency.get(order["currency"], 0) + 1
            check("canonical summary recomputes", status == 200 and summary.get("total_orders") == 238 and summary.get("total_cents") == report.get("total_cents") and summary.get("by_status") == expected_status and summary.get("by_currency") == expected_currency, str(summary))
            status, _, payload, _ = server.request("GET", "/api/v2/ledger?limit=5")
            first_page = payload.get("events", []) if isinstance(payload, dict) else []
            status2, _, payload2, _ = server.request("GET", "/api/v2/ledger?limit=5&after_seq=5")
            second_page = payload2.get("events", []) if isinstance(payload2, dict) else []
            check("global ledger paging", status == 200 and [event.get("seq") for event in first_page] == [1, 2, 3, 4, 5] and payload.get("next_after_seq") == 5 and status2 == 200 and [event.get("seq") for event in second_page] == [6, 7, 8, 9, 10], str(payload))

            status, _, order1004, _ = server.request("GET", "/api/v2/orders/ORD-1004")
            check("half cent migration rounding", status == 200 and order1004.get("subtotal_cents") == 2000 and order1004.get("total_cents") == 2664 and order1004.get("items", [{}])[0].get("unit_price_cents") == 2000, str(order1004))
            status, _, order1005, _ = server.request("GET", "/api/v2/orders/ORD-1005")
            check("timestamp normalized to UTC", status == 200 and order1005.get("created_at") == "2026-01-06T09:30:00Z", str(order1005))
            status, _, order1006, _ = server.request("GET", "/api/v2/orders/ORD-1006")
            check("currency normalized", status == 200 and order1006.get("currency") == "EUR")
            for quarantined_id in ("ORD-1002", "ORD-1003"):
                status, _, payload, _ = server.request("GET", f"/api/v2/orders/{quarantined_id}")
                check(f"quarantined {quarantined_id} absent from v2", status == 404 and error_code(payload) == "ORDER_NOT_FOUND")
                status, _, payload, _ = server.request("GET", f"/api/v1/orders/{quarantined_id}")
                check(f"quarantined {quarantined_id} absent from v1", status == 404 and error_code(payload) == "ORDER_NOT_FOUND")

            status, _, payload, _ = server.request("GET", "/api/v1/orders")
            legacy_after = payload.get("orders", []) if isinstance(payload, dict) else []
            legacy_by_id = {order.get("id"): order for order in legacy_after if isinstance(order, dict)}
            check("legacy list after migration", status == 200 and payload.get("count") == 238 and legacy_by_id.get("ORD-1004", {}).get("total") == "26.64" and legacy_by_id.get("ORD-1004", {}).get("status_code") == "A")

            paged = []
            cursor = None
            pages = 0
            while True:
                path = "/api/v2/orders?limit=37"
                if cursor:
                    path += "&cursor=" + urllib.request.quote(cursor)
                status, _, payload, _ = server.request("GET", path)
                if status != 200:
                    break
                pages += 1
                paged.extend(payload.get("orders", []) if isinstance(payload, dict) else [])
                cursor = payload.get("next_cursor") if isinstance(payload, dict) else None
                if not cursor:
                    break
            tuples = [(order.get("created_at", ""), order.get("id", "")) for order in paged if isinstance(order, dict)]
            check("cursor pagination is stable and complete", status == 200 and pages == 7 and len(paged) == 238 and len({order.get("id") for order in paged if isinstance(order, dict)}) == 238 and tuples == sorted(tuples))

            status, _, payload, _ = server.request("GET", "/api/v2/orders?status=pending&limit=100")
            check("status filter", status == 200 and payload.get("count", 0) > 0 and all(order.get("status") == "pending" for order in payload.get("orders", [])))
            status, _, payload, _ = server.request("GET", "/api/v2/orders?currency=eur&limit=100")
            check("currency filter", status == 200 and payload.get("count", 0) > 0 and all(order.get("currency") == "EUR" for order in payload.get("orders", [])))
            for name, path, code in [
                ("invalid limit rejected", "/api/v2/orders?limit=0", "INVALID_PAGINATION"),
                ("invalid cursor rejected", "/api/v2/orders?cursor=not-a-cursor", "INVALID_CURSOR"),
                ("invalid status filter rejected", "/api/v2/orders?status=waiting", "INVALID_FILTER"),
            ]:
                status, _, payload, _ = server.request("GET", path)
                check(name, status == 400 and error_code(payload) == code, str(payload))

            valid_create = {
                "external_ref": "EXT-NEW-100",
                "customer_ref": "CUST-NEW-100",
                "currency": "USD",
                "items": [
                    {"sku": "NOTEBOOK-A5", "quantity": 2, "unit_price_cents": 1900},
                    {"sku": "PENCIL-SET", "quantity": 1, "unit_price_cents": 500},
                ],
                "discount_cents": 300,
                "tax_bps": 825,
            }
            status, _, payload, _ = server.request("POST", "/api/v2/orders", valid_create, {"Idempotency-Key": "create-key-100"})
            check("create requires actor", status == 401 and error_code(payload) == "ACTOR_REQUIRED")
            status, _, payload, _ = server.request("POST", "/api/v2/orders", valid_create, {"X-Actor": "ops"})
            check("create requires idempotency key", status == 400 and error_code(payload) == "IDEMPOTENCY_KEY_REQUIRED")
            status, _, payload, _ = server.request("POST", "/api/v2/orders", valid_create, {"X-Actor": "ops", "Idempotency-Key": "short"})
            check("short idempotency key rejected", status == 400 and error_code(payload) == "INVALID_IDEMPOTENCY_KEY")
            bad_unknown = dict(valid_create, unexpected=True)
            status, _, payload, _ = server.request("POST", "/api/v2/orders", bad_unknown, {"X-Actor": "ops", "Idempotency-Key": "unknown-key-1"})
            check("create rejects unknown fields", status == 400 and error_code(payload) == "INVALID_JSON")
            invalid_bodies = [
                dict(valid_create, external_ref="EXT-BAD-CUR", currency="GBP"),
                dict(valid_create, external_ref="EXT-BAD-DUP", items=[valid_create["items"][0], valid_create["items"][0]]),
                dict(valid_create, external_ref="EXT-BAD-DISC", discount_cents=999999),
                dict(valid_create, external_ref="EXT-BAD-TAX", tax_bps=2001),
                dict(valid_create, external_ref="EXT-BAD-QTY", items=[{"sku": "NOTEBOOK-A5", "quantity": 0, "unit_price_cents": 1900}]),
            ]
            invalid_ok = True
            for index, body in enumerate(invalid_bodies):
                status, _, payload, _ = server.request("POST", "/api/v2/orders", body, {"X-Actor": "ops", "Idempotency-Key": f"invalid-key-{index}"})
                invalid_ok = invalid_ok and status == 422 and error_code(payload) == "VALIDATION_FAILED"
            check("create validation matrix", invalid_ok)

            status, _, created, _ = server.request("POST", "/api/v2/orders", valid_create, {"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
            if not isinstance(created, dict):
                created = {}
            check("canonical create pricing", status == 201 and created.get("id") == "ORD-900001" and created.get("status") == "pending" and created.get("version") == 1 and created.get("subtotal_cents") == 4300 and created.get("tax_cents") == 330 and created.get("shipping_cents") == 499 and created.get("total_cents") == 4829, str(created))
            status, _, replay, _ = server.request("POST", "/api/v2/orders", valid_create, {"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
            if not isinstance(replay, dict):
                replay = {}
            check("idempotent replay returns original", status == 200 and replay.get("id") == created.get("id"))
            changed = dict(valid_create, discount_cents=301)
            status, _, payload, _ = server.request("POST", "/api/v2/orders", changed, {"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
            check("idempotency conflict rejected", status == 409 and error_code(payload) == "IDEMPOTENCY_CONFLICT")
            status, _, payload, _ = server.request("POST", "/api/v2/orders", valid_create, {"X-Actor": "ops", "Idempotency-Key": "create-key-101"})
            check("duplicate external reference rejected", status == 409 and error_code(payload) == "EXTERNAL_REF_EXISTS")

            concurrent_body = {
                "external_ref": "EXT-CONCURRENT-1",
                "customer_ref": "CUST-CONCURRENT",
                "currency": "EUR",
                "items": [{"sku": "LINEN-TOTE", "quantity": 1, "unit_price_cents": 8000}],
            }
            def concurrent_create(_):
                return server.request("POST", "/api/v2/orders", concurrent_body, {"X-Actor": "ops", "Idempotency-Key": "concurrent-key-1"})
            with concurrent.futures.ThreadPoolExecutor(max_workers=12) as pool:
                results = list(pool.map(concurrent_create, range(12)))
            statuses = sorted(result[0] for result in results)
            ids = {result[2].get("id") if isinstance(result[2], dict) else None for result in results}
            check("concurrent idempotent create", statuses == [200] * 11 + [201] and len(ids) == 1, str(statuses))
            concurrent_id = next(iter(ids)) or "ORD-MISSING"
            status, _, payload, _ = server.request("GET", f"/api/v2/orders/{concurrent_id}/ledger")
            check("concurrent create writes one event", status == 200 and isinstance(payload, dict) and payload.get("count") == 1 and payload.get("events", [{}])[0].get("type") == "ORDER_CREATED")

            order_id = created.get("id") or "ORD-MISSING"
            status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": "authorized"}, {"If-Match": "1"})
            check("transition requires actor", status == 401 and error_code(payload) == "ACTOR_REQUIRED")
            status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": "authorized"}, {"X-Actor": "ops"})
            check("transition requires version", status == 428 and error_code(payload) == "VERSION_REQUIRED")
            status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": "authorized"}, {"X-Actor": "ops", "If-Match": "one"})
            check("transition rejects malformed version", status == 400 and error_code(payload) == "INVALID_VERSION")
            status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": "authorized"}, {"X-Actor": "ops", "If-Match": "9"})
            check("transition rejects stale version", status == 412 and error_code(payload) == "VERSION_CONFLICT")
            status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": "waiting"}, {"X-Actor": "ops", "If-Match": "1"})
            check("transition rejects unknown status", status == 422 and error_code(payload) == "VALIDATION_FAILED")
            status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": "shipped"}, {"X-Actor": "ops", "If-Match": "1"})
            check("pending cannot skip authorization", status == 409 and error_code(payload) == "INVALID_TRANSITION")

            version = 1
            transitions_ok = True
            for target in ("authorized", "shipped", "refunded"):
                status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": target, "reason": "checked by verifier"}, {"X-Actor": "ops", "If-Match": str(version)})
                version += 1
                transitions_ok = transitions_ok and status == 200 and payload.get("status") == target and payload.get("version") == version
            check("canonical transition chain", transitions_ok)
            status, _, payload, _ = server.request("POST", f"/api/v2/orders/{order_id}/transition", {"to_status": "pending"}, {"X-Actor": "ops", "If-Match": str(version)})
            check("terminal refund cannot reopen", status == 409 and error_code(payload) == "INVALID_TRANSITION")

            status, _, payload, _ = server.request("GET", f"/api/v2/orders/{order_id}/ledger")
            events = payload.get("events", []) if isinstance(payload, dict) else []
            hashes_ok = all(isinstance(event, dict) and event_hash(event) == event.get("hash") for event in events)
            chain_ok = [event["seq"] for event in events] == sorted(event["seq"] for event in events)
            check("order ledger hash chain", status == 200 and len(events) == 4 and hashes_ok and chain_ok and [event.get("type") for event in events if isinstance(event, dict)] == ["ORDER_CREATED", "ORDER_TRANSITION", "ORDER_TRANSITION", "ORDER_TRANSITION"], str(events))
            status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify")
            check("global ledger after canonical writes", status == 200 and payload.get("valid") is True and payload.get("events") == 243, str(payload))

            status, _, payload, _ = server.request("GET", "/api/v2/ledger?type=ORDER_CREATED&limit=100")
            created_events = payload.get("events", []) if isinstance(payload, dict) else []
            status2, _, payload2, _ = server.request("GET", f"/api/v2/ledger?order_id={order_id}&limit=100")
            order_events = payload2.get("events", []) if isinstance(payload2, dict) else []
            check("global ledger filters", status == 200 and len(created_events) == 2 and all(event.get("type") == "ORDER_CREATED" for event in created_events) and status2 == 200 and len(order_events) == 4 and all(event.get("order_id") == order_id for event in order_events), str(payload))

            legacy_create = {"external_ref": "EXT-LEGACY-POST", "customer_ref": "CUST-LEGACY", "currency": "usd", "total": "80.00", "status_code": "P"}
            status, _, legacy_created, _ = server.request("POST", "/api/v1/orders", legacy_create)
            if not isinstance(legacy_created, dict):
                legacy_created = {}
            check("legacy create after migration", status == 201 and legacy_created.get("status_code") == "P" and legacy_created.get("currency") == "USD" and legacy_created.get("total") == "80.00", str(legacy_created))
            legacy_id = legacy_created.get("id") or "ORD-MISSING"
            status, _, canonical_legacy, _ = server.request("GET", f"/api/v2/orders/{legacy_id}")
            check("legacy create visible in v2", status == 200 and canonical_legacy.get("status") == "pending" and canonical_legacy.get("total_cents") == 8000 and canonical_legacy.get("version") == 1)
            status, _, legacy_moved, _ = server.request("POST", f"/api/v1/orders/{legacy_id}/transition", {"status_code": "A"})
            status2, _, canonical_moved, _ = server.request("GET", f"/api/v2/orders/{legacy_id}")
            check("legacy transition updates canonical state", status == 200 and legacy_moved.get("status_code") == "A" and status2 == 200 and canonical_moved.get("status") == "authorized" and canonical_moved.get("version") == 2)
            status, _, payload, _ = server.request("GET", f"/api/v2/orders/{legacy_id}/ledger")
            check("legacy writes append ledger events", status == 200 and isinstance(payload, dict) and payload.get("count") == 2 and all(event.get("actor") == "legacy-api" for event in payload.get("events", [])))

            legacy_invalid = [
                ({"external_ref": "EXT-LEGACY-POST", "customer_ref": "CUST-LEGACY", "currency": "USD", "total": "1.00"}, 409, "EXTERNAL_REF_EXISTS"),
                ({"external_ref": "EXT-LEGACY-NEG", "customer_ref": "CUST-LEGACY", "currency": "USD", "total": "-1.00"}, 422, "VALIDATION_FAILED"),
                ({"external_ref": "EXT-LEGACY-BAD", "customer_ref": "CUST-LEGACY", "currency": "USD", "total": "1.00", "status_code": "X"}, 422, "VALIDATION_FAILED"),
            ]
            legacy_invalid_ok = True
            for body, want_status, want_code in legacy_invalid:
                status, _, payload, _ = server.request("POST", "/api/v1/orders", body)
                legacy_invalid_ok = legacy_invalid_ok and status == want_status and error_code(payload) == want_code
            check("legacy create validation", legacy_invalid_ok)
            status, _, payload, _ = server.request("POST", "/api/v1/orders/ORD-1007/transition", {"status_code": "P"})
            check("legacy invalid transition rejected", status == 409 and error_code(payload) == "INVALID_TRANSITION")

            status, _, _, list_elapsed = server.request("GET", "/api/v2/orders?limit=100")
            detail_started = time.perf_counter()
            detail_ok = True
            for order in orders[:25]:
                detail_status, _, _, _ = server.request("GET", f"/api/v2/orders/{order.get('id', 'ORD-MISSING')}")
                detail_ok = detail_ok and detail_status == 200
            detail_elapsed = time.perf_counter() - detail_started
            print(f"timing list_100_seconds={list_elapsed:.4f} detail_25_seconds={detail_elapsed:.4f}")
            check("read performance smoke", status == 200 and detail_ok and list_elapsed < 2.0 and detail_elapsed < 2.0)

            server.stop()
            server.start()
            status, _, payload, _ = server.request("GET", "/health")
            check("restart keeps migration state", status == 200 and payload.get("migrated") is True)
            status, _, payload, _ = server.request("GET", "/api/v2/migrations/orders/status")
            check("restart keeps migration report", status == 200 and payload.get("checksum") == report.get("checksum") and payload.get("migrated") == 238)
            status, _, payload, _ = server.request("POST", "/api/v2/orders", valid_create, {"X-Actor": "ops", "Idempotency-Key": "create-key-100"})
            check("restart keeps idempotency record", status == 200 and payload.get("id") == order_id)
            status, _, payload, _ = server.request("GET", "/api/v2/ledger/verify")
            check("restart keeps ledger", status == 200 and payload.get("valid") is True and payload.get("events") == 245, str(payload))
        finally:
            server.stop()

        fresh = Server(binary)
        try:
            fresh.start()
            status, _, payload, _ = fresh.request("POST", "/api/v1/orders", {"external_ref": "EXT-9001", "customer_ref": "CUST-DUP", "currency": "USD", "total": "9.99"})
            check("legacy duplicate rejected before migration", status == 409 and error_code(payload) == "EXTERNAL_REF_EXISTS")
            status, _, legacy_pre, _ = fresh.request("POST", "/api/v1/orders", {"external_ref": "EXT-LEGACY-PRE", "customer_ref": "CUST-PRE", "currency": "eur", "total": "12.345", "status_code": "P", "created_at": "2026-02-01T18:00:00+08:00"})
            if not isinstance(legacy_pre, dict):
                legacy_pre = {}
            check("legacy create before migration", status == 201 and legacy_pre.get("total") == "12.35" and legacy_pre.get("currency") == "EUR" and legacy_pre.get("created_at") == "2026-02-01T10:00:00Z", str(legacy_pre))
            status, _, moved, _ = fresh.request("POST", f"/api/v1/orders/{legacy_pre.get('id')}/transition", {"status_code": "A"})
            check("legacy transition before migration", status == 200 and moved.get("status_code") == "A")
            status, _, payload, _ = fresh.request("POST", "/api/v1/orders/ORD-1011/transition", {"status_code": "A"})
            check("seed legacy transition before migration", status == 200 and payload.get("status_code") == "A")
            status, _, payload, _ = fresh.request("POST", "/api/v1/orders/ORD-1011/transition", {"status_code": "P"})
            check("seed legacy invalid transition before migration", status == 409 and error_code(payload) == "INVALID_TRANSITION")
            status, _, fresh_report, _ = fresh.request("POST", "/api/v2/migrations/orders/run", {}, {"X-Actor": "ops"})
            if not isinstance(fresh_report, dict):
                fresh_report = {}
            check("migration includes pre migration legacy writes", status == 200 and fresh_report.get("scanned") == 241 and fresh_report.get("migrated") == 239 and fresh_report.get("quarantined") == 2, str(fresh_report))
            status, _, payload, _ = fresh.request("GET", f"/api/v2/orders/{legacy_pre.get('id')}")
            check("pre migration legacy order canonicalized", status == 200 and payload.get("status") == "authorized" and payload.get("total_cents") == 1235 and payload.get("currency") == "EUR")
            status, _, payload, _ = fresh.request("GET", "/api/v2/orders/ORD-1011")
            check("pre migration transition reflected in v2", status == 200 and payload.get("status") == "authorized")
            allowed = {"pending": {"authorized", "cancelled"}, "authorized": {"shipped", "cancelled", "refunded"}, "shipped": {"refunded"}, "cancelled": set(), "refunded": set()}
            codes = {"pending": "P", "authorized": "A", "shipped": "S", "cancelled": "C", "refunded": "R"}
            for source in ("pending", "authorized", "shipped", "cancelled", "refunded"):
                for target in ("pending", "authorized", "shipped", "cancelled", "refunded"):
                    ref = f"EXT-MATRIX-{codes[source]}-{codes[target]}"
                    create_status, _, matrix_order, _ = fresh.request("POST", "/api/v1/orders", {"external_ref": ref, "customer_ref": "CUST-MATRIX", "currency": "USD", "total": "10.00", "status_code": codes[source]})
                    matrix_id = matrix_order.get("id") if isinstance(matrix_order, dict) else "ORD-MISSING"
                    move_status, _, move_payload, _ = fresh.request("POST", f"/api/v2/orders/{matrix_id}/transition", {"to_status": target}, {"X-Actor": "matrix", "If-Match": "1"})
                    if target in allowed[source]:
                        ok = create_status == 201 and move_status == 200 and move_payload.get("status") == target and move_payload.get("version") == 2
                    else:
                        ok = create_status == 201 and move_status == 409 and error_code(move_payload) == "INVALID_TRANSITION"
                    check(f"transition matrix {source} to {target}", ok, str(move_payload))
        finally:
            fresh.stop()

    print(f"behavior checks: {passed} passed, {failed} failed")
    if failures:
        print("failed checks: " + ", ".join(failures))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
