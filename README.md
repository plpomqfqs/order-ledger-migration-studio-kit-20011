# Order ledger migration studio

This repository packages one expert Go microservice refactoring and migration
task. The initial workspace is a legacy order API with decimal money text,
one letter status codes, duplicate external references, an unknown status,
mixed currency case, and offset timestamps. The assignment is to build a
canonical v2 order ledger beside the v1 contract, with an idempotent
migration, integer cent money, optimistic concurrency, a hash chained event
ledger, file backed restart persistence, and an operations console served by
the same Go process.

The design centre is deterministic state verification. The seed contains 240
synthetic orders, the logical clock starts at a fixed instant, and the
behavior verifier drives only HTTP plus the console contract. Two different
correct implementations are included. The reference uses a snapshot store
with indexed order state. The alternative rebuilds state from an append only
JSON lines journal and sorts query results on read. Both pass the same suite,
while the unmodified workspace and four partial controls fail.

## Layout

The task.yaml and instruction.md files define the assignment.
The workspace directory holds the inherited Go service.
The solution directory holds solve.sh with reference.patch, plus a second
valid implementation under solution/alt_impl.
The eval_logs directory holds the behavior verifier, matrix runner, license
checker, executed logs, and SPDX inventory.
The docs directory holds migration design notes.
SHA256SUMS at the repository root covers every delivered file except itself.

## Run it

```bash
cd workspace
go test ./...
go run ./cmd/server
```

From the repository root, apply one implementation and run the suite:

```bash
bash solution/solve.sh
bash eval_logs/run_verify.sh
```

For the container stack, docker compose up --build starts the service on port
8080 with a named data volume. The image builds with the Go standard library
only, so module downloads are not part of the build.

## Evidence

The eval_logs directory contains real captured output for the unmodified
workspace, the reference implementation, the alternative implementation, and
four negative controls. It also contains the SPDX inventory and the license
scan. Regenerate the matrix with python3 eval_logs/run_matrix.py, then verify
hashes with sha256sum -c SHA256SUMS. Docker was not available in the authoring
sandbox, so no container build timing is claimed there. The Dockerfile build
steps were mirrored locally with the installed Go toolchain, and the compose
healthcheck uses the binary healthcheck subcommand.
