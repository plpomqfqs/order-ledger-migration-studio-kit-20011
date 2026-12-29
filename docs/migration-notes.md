# Migration design notes

The task is a strangler migration. Legacy clients keep their field names and
one letter status codes, while canonical clients receive integer cent money,
named statuses, versioned transitions, and a hash chained ledger. The seed
is small enough to inspect by hand and large enough for pagination, filters,
and concurrent idempotency checks to mean something.

## Invariants

Migration is a one way gate with a dry run preview. The preview computes the
same counts, quarantine, total, and checksum as the real run without creating
orders or events, so an operator can inspect the blast radius first. Before
the run, canonical order routes refuse work with MIGRATION_REQUIRED. The run
scans legacy rows in ID order, keeps the
earliest external reference, quarantines later duplicates and unknown status
codes, and records a checksum over the canonical result. A second run returns
the stored report and appends nothing.

Money never passes through binary floating point. Legacy decimal text is
parsed digit by digit with half up rounding at the third fractional digit.
New orders price tax from basis points with integer arithmetic and apply the
free shipping threshold to the discounted subtotal.

The canonical summary aggregates counts by status and currency from the same
state the list route exposes, which gives the console a cheap consistency
check after migration. Every canonical mutation appends one ledger event. Migration, creation, and
transition events share one sequence and one hash chain. The hash input is
published in instruction.md so an independent verifier can recompute it from
public responses.

Optimistic concurrency protects transitions. A caller must present the
version it read. Legacy transitions keep the older no version contract, but
they still obey the same state machine and still append events after
migration.

## Two storage shapes

The reference implementation stores a JSON snapshot and replaces it
atomically after each mutation. Orders live in maps keyed by ID and external
reference. Reads sort the canonical slice by created time and ID.

The alternative implementation stores an append only JSON lines journal.
Startup replays migration, creation, transition, and legacy write records
over the seed. Orders live in a slice, lookups are linear, and reads sort on
demand. The behavior verifier cannot tell the two apart, which is the point:
the contract is the API, not the storage layout.

## Failure behaviour

Validation failures name the field family without echoing private input.
Idempotency conflicts and duplicate external references are separate 409
codes because the operator response differs. Stale versions return 412 so a
client can reload and retry deliberately. Quarantined rows stay visible in
the migration report but disappear from order reads, which keeps bad legacy
data out of the canonical ledger without hiding that it existed.
