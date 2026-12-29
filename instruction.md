# Order ledger migration studio

You inherit a small Go order service that still speaks a legacy dialect.
Orders carry one letter status codes, decimal money text, mixed currency
case, and timestamps with offsets. The operations team needs a canonical v2
ledger without breaking the v1 clients that still read and write orders.

All records are synthetic. The seed is fixed at 720011 and contains 240
legacy orders. Two rows are deliberately unsafe to migrate: ORD-1002 repeats
the external reference of ORD-1001, and ORD-1003 carries unknown status code
X. ORD-1004 has a half cent subtotal, ORD-1005 has a plus eight hour offset,
and ORD-1006 stores its currency in lower case. The service logical clock
starts at 2027-02-01T09:00:00Z so migration, creation, and ledger times
reproduce on any machine.

Refactor the inherited handler centred code into clear internal packages.
Keep cmd/server thin. The exact package layout is yours, but domain rules,
storage, and HTTP translation should not collapse back into one handler file.
Use only the Go standard library. The finished service must run offline.

## Runtime contract

The server listens on PORT, defaulting to 8080. When
ORDER_LEDGER_DATA_FILE is set, state must survive a process restart through
that local file. Without the variable, a fresh process starts from the seed.
The binary also supports a healthcheck subcommand that calls the local
health route and exits zero only on HTTP 200.

GET /health returns status ok, service order-ledger, and a migrated boolean.
Every response carries X-Request-ID. A caller supplied value is echoed. When
the caller omits it, the service generates a non empty value.

V2 errors use an envelope with error.code and error.message. Legacy v1
errors keep top level code and error fields.

## Migration workflow

GET /api/v2/migrations/orders/status is available before migration. It
reports state not_started, zero counts, an empty quarantine list, total_cents
zero, an empty checksum, and completed_at null.

GET /api/v2/migrations/orders/preview is a dry run. Before migration it
returns state preview with the same scanned, migrated, quarantined,
quarantine, total_cents, and checksum values the real run will produce, with
completed_at null and already_completed false. It creates no orders, appends
no events, and leaves health migrated false. After migration it returns the
completed report with already_completed true.

POST /api/v2/migrations/orders/run requires X-Actor. A missing actor returns
401 with code ACTOR_REQUIRED. The request body may be empty or an empty JSON
object. Unknown fields return 400 with code INVALID_JSON.

Migration scans legacy rows in ID order. Status codes map as follows: P to
pending, A to authorized, S to shipped, C to cancelled, and R to refunded.
Currency is uppercased. Created times are converted to UTC. Each money
component is converted from decimal text to integer cents with half up
rounding, so 19.995 becomes 2000 cents. Canonical total_cents equals
subtotal_cents minus discount_cents plus tax_cents plus shipping_cents.
Item unit prices use the same half up conversion.

The earliest row wins a duplicated external reference. Later duplicates are
quarantined with reason duplicate_external_ref. Unknown status codes are
quarantined with reason unknown_status. With only the seed present, migration
scans 240 rows, migrates 238, quarantines 2, and excludes ORD-1002 and
ORD-1003 from canonical and post migration legacy reads.

The migration report contains state completed, scanned, migrated,
quarantined, quarantine entries with id, external_ref, and reason,
total_cents across migrated orders, checksum, completed_at, and
already_completed. The checksum is the SHA-256 hex digest of newline joined
lines in ID order. Each line is id, external_ref, canonical status,
total_cents, and UTC created_at joined by vertical bars. There is no final
newline in the hashed text.

Running migration again returns the same report with already_completed true.
It creates no orders and no ledger events. Before migration, v2 order reads
and v2 order creation return 409 with code MIGRATION_REQUIRED. Migration
status, migration run, health, legacy routes, and the console remain open.

Each migrated order starts at version 1 and receives one ORDER_MIGRATED
ledger event. Events form one global hash chain in migration ID order.

## Canonical orders

GET /api/v2/orders lists migrated and newly created orders in created_at and
then id order. It supports status and currency filters, limit, and cursor.
Limit defaults to 50 and must be an integer from 1 to 100. Invalid limits
return 400 with code INVALID_PAGINATION. A malformed cursor returns 400 with
code INVALID_CURSOR. An unknown status filter returns 400 with code
INVALID_FILTER. The response contains orders, count for the returned page,
and next_cursor, which is null on the last page. Following cursors must not
repeat or skip an order.

GET /api/v2/orders/summary returns total_orders, total_cents, by_status
counts for all five canonical statuses, and by_currency counts. Before
migration it returns 409 MIGRATION_REQUIRED.

GET /api/v2/orders/{id} returns one canonical order or 404 with code
ORDER_NOT_FOUND. A canonical order contains id, external_ref, customer_ref,
status, currency, items, subtotal_cents, discount_cents, tax_cents,
shipping_cents, total_cents, version, created_at, and updated_at. Items
contain sku, quantity, and unit_price_cents.

POST /api/v2/orders requires migration, X-Actor, and Idempotency-Key. Missing
actor returns 401 ACTOR_REQUIRED. Missing key returns 400
IDEMPOTENCY_KEY_REQUIRED. Keys must contain 8 to 128 characters, otherwise
400 INVALID_IDEMPOTENCY_KEY.

The create body contains external_ref, customer_ref, currency, items, and
optional discount_cents and tax_bps. External and customer references use 3
to 64 letters, digits, dots, underscores, or hyphens. Currency is USD or EUR
for new v2 orders. Items contain 1 to 50 rows. Each sku uses 2 to 40 letters,
digits, dots, underscores, or hyphens. Quantity is 1 to 999. Unit price cents
is 0 to 100000000. Duplicate skus in one request are rejected. Discount cents
defaults to zero and cannot exceed the subtotal. Tax bps defaults to 825 and
must be 0 to 2000. Validation failures return 422 with code VALIDATION_FAILED.
Malformed JSON and unknown fields return 400 INVALID_JSON.

Money stays in integer cents. Tax is half up rounding of subtotal minus
discount multiplied by tax_bps and divided by 10000. Shipping is 499 cents
when subtotal minus discount is below 7500 cents, and zero at or above 7500.
Total is subtotal minus discount plus tax plus shipping. A new order is
pending at version 1, receives the next ORD-900001 style ID, and appends an
ORDER_CREATED event.

External references are unique across canonical orders. A fresh key with an
existing external reference returns 409 EXTERNAL_REF_EXISTS. Replaying the
same idempotency key with the same body returns 200 and the original order.
Reusing the key with a different body returns 409 IDEMPOTENCY_CONFLICT.
Twelve concurrent requests with one key and one body create exactly one
order and one creation event. One response is 201 and the rest are 200.

## Transitions and ledger

POST /api/v2/orders/{id}/transition requires X-Actor and If-Match. The body
contains to_status and optional reason up to 200 characters. Missing actor
returns 401 ACTOR_REQUIRED. Missing If-Match returns 428 VERSION_REQUIRED.
A malformed version returns 400 INVALID_VERSION. A stale version returns 412
VERSION_CONFLICT. Unknown target status returns 422 VALIDATION_FAILED.

Allowed moves are pending to authorized, pending to cancelled, authorized to
shipped, authorized to cancelled, authorized to refunded, and shipped to
refunded. Every other move, including staying in place and leaving cancelled
or refunded, returns 409 INVALID_TRANSITION. A successful transition
increments version by one, updates updated_at from the logical clock, and
appends one ORDER_TRANSITION event.

GET /api/v2/orders/{id}/ledger returns that order events in sequence order.
GET /api/v2/ledger lists global events in sequence order. It supports
order_id and type filters, limit from 1 to 100 with default 50, and after_seq
for paging. The response contains events, count, and next_after_seq, which is
null on the last page. Invalid limit or after_seq values return 400
INVALID_PAGINATION. An unknown type returns 400 INVALID_FILTER. Before
migration the global ledger list is empty.
GET /api/v2/ledger/verify recomputes the full chain and returns valid, events,
and head_hash. Before migration it returns valid true, zero events, and the
genesis hash of 64 zero characters.

Each event contains seq, order_id, type, from_status, to_status, actor,
reason, occurred_at, prev_hash, and hash. Sequence starts at 1 with no gaps.
Hash input is seq, order_id, type, from_status, to_status, actor, reason,
occurred_at, and prev_hash joined by vertical bars. The digest is SHA-256
hex. Creation and migration use an empty from_status. Migration reason is
legacy migration. Creation reason is order created. Transition reason is the
caller supplied reason, or empty when omitted.

## Legacy compatibility

GET /api/v1/orders and GET /api/v1/orders/{id} keep the legacy field names,
including status_code and decimal total text. Before migration they expose
all 240 seed rows in ID order. After migration they expose canonical orders
only, still in ID order, with status mapped back to one letter and total
formatted with exactly two decimal places.

POST /api/v1/orders accepts external_ref, customer_ref, currency, total, and
optional status_code and created_at. It validates references, a known status
code, a three letter currency, a non negative decimal total, and a parseable
timestamp. Invalid input returns 422 VALIDATION_FAILED in the legacy error
shape. A duplicate external reference returns 409 EXTERNAL_REF_EXISTS. Before
migration, a valid legacy create is included when migration later runs.
After migration, it creates a canonical order and an ORDER_CREATED event with
actor legacy-api, and the order is visible through v2.

POST /api/v1/orders/{id}/transition accepts status_code. It enforces the same
state machine as v2, using actor legacy-api and no If-Match requirement.
After migration it increments version and appends an ORDER_TRANSITION event
with reason legacy transition. Before migration it updates the legacy row so
the later migration sees the new status. Invalid moves return 409
INVALID_TRANSITION in the legacy error shape.

## Operations console

GET / serves an operations console from the Go process. It contains an actor
input with id actor, a migration state region with id migration-state, a
preview button with id preview-migration, a run button with id run-migration,
a verify button with id verify-ledger, create fields with ids create-external,
create-customer, create-currency, create-sku, create-quantity, create-price,
create-discount, create-tax, and create-key, a create button with id
create-order, filter controls with ids status-filter, currency-filter,
apply-filters, and next-page, an orders table with id orders-table, a selected
order region with id selected-order, transition controls with ids
transition-status, transition-reason, and apply-transition, a ledger table
with id ledger-table, a ledger result region with id ledger-result, a summary
region with id order-summary, and an alert region with role alert.

The page script calls migration status on load, calls preview from the preview
button, sends X-Actor when running migration, and loads canonical orders and
the summary after migration. Staff can filter and page orders, create an order
with an idempotency key, select a row to load its ledger, and apply a
transition using the selected version as If-Match. Successful writes refresh
orders, summary, and the selected ledger. Server errors surface in the alert
region. The verify button calls the ledger verify route.

## Verification

Run the clean-checkout end-to-end gate from the repository root:

```bash
sh eval_logs/run_verify.sh
```

The default command copies the workspace into temporary directories and
leaves the checkout unchanged. Stage A asserts the unmodified baseline
reproduces 5 passed and 103 failed. Stage B applies
solution/reference.patch with a pure Go parser, then runs go vet, go test,
and all 108 behavior checks. Stage C applies
solution/alt_impl/alt_impl.patch the same way, then runs go test and all
108 behavior checks. The command exits 0 only when the baseline fails as
expected and both implementations pass 108 of 108.

To grade only the current workspace, run:

```bash
sh eval_logs/run_verify.sh --workspace-only
```

The entrypoint is pure sh plus Go (eval_logs/verify_behavior.go, standard
library only): it needs no python3, patch, or git, so it also runs inside a
clean Go Alpine container. The shipped Dockerfile is single-stage
golang:1.23-alpine, copies the task package to /app, and keeps go on PATH in
the final image, so the same command works with docker compose exec app.

The behavior checks are behavior only. They build the workspace service,
drive HTTP routes, restart the process against a temporary data file, and
check the console contract. They do not inspect package names or source
layout. Any architecture that honours the contract passes in workspace-only
mode. Skipping quarantine, idempotency, optimistic concurrency, hash
chaining, or legacy compatibility fails.
