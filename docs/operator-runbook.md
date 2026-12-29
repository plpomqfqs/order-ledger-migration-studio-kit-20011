# Operator runbook

## Before migration

Start the service with a data file or the compose volume. Check GET /health
and confirm migrated is false. Call GET /api/v2/migrations/orders/preview and
record scanned, migrated, quarantined, total_cents, checksum, and every
quarantine row. For the fixed seed, the preview scans 240 rows, migrates 238,
quarantines ORD-1002 for duplicate_external_ref and ORD-1003 for
unknown_status, totals 1470640 cents, and reports checksum
bedab5970ac3652194c7d8c38c0fe3613b683ac410c47af947179d94bfbbb463.

Do not edit legacy rows to make quarantine disappear. A duplicate external
reference needs an owner decision outside the migration. An unknown status
needs a mapping decision and a new task revision. The migration deliberately
keeps those rows out of canonical reads while preserving them in the report.

## Run and verify

Run POST /api/v2/migrations/orders/run with X-Actor set to the operator or
automation identity. Compare the completed report with the preview. Counts,
quarantine, total, and checksum must match exactly. Then read
GET /api/v2/orders/summary and GET /api/v2/ledger/verify. For the seed, the
summary reports 238 orders and 1470640 cents. The ledger contains 238
ORDER_MIGRATED events before any new canonical writes.

Running migration again is safe. It returns already_completed true, the same
checksum, and no new events. If a rerun changes the checksum or event count,
stop writes and treat the data file as suspect.

## Daily operation

Create orders with a stable Idempotency-Key per business attempt. Reuse the
same key and body for network retries. A changed body under the same key is a
client bug and returns IDEMPOTENCY_CONFLICT. Transition with the version read
from the order. A 412 response means another writer moved first; reload the
order, inspect its ledger, and decide again instead of forcing the move.

Use GET /api/v2/ledger with order_id, type, after_seq, and limit for audit
exports. Verify the full chain after imports, restores, or suspected manual
edits. The hash input is documented in instruction.md, so an external auditor
can recompute events without trusting the service valid flag.

## Backup and restore

Stop the process or snapshot the compose volume before copying the data file.
Restore by placing the file at ORDER_LEDGER_DATA_FILE and starting the same
binary. Check health, migration status, summary, and ledger verification
before accepting writes. The reference snapshot and alternative journal use
different file formats, so restore a file only into the implementation that
wrote it.

## Failure triage

MIGRATION_REQUIRED means canonical writes arrived before the run. Preview
first, then run migration. EXTERNAL_REF_EXISTS means the business reference is
already canonical; read the existing order instead of minting a second one.
INVALID_TRANSITION means the requested move is outside the state machine.
VERSION_CONFLICT means the caller acted on stale state. STORE_FAILED means
persistence failed and the in memory mutation was rolled back; fix the volume
or permissions before retrying.
