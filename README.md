# Order ledger migration studio

This repository packages one expert Go microservice refactoring and migration
task. The initial workspace is a legacy order API with decimal money text,
one letter status codes, duplicate external references, an unknown status,
mixed currency case, and offset timestamps. The assignment is to build a
canonical v2 order ledger beside the v1 contract, with an idempotent
migration, integer cent money, a migration preview, canonical summary, optimistic
concurrency, a hash chained event ledger with global paging, file backed
restart persistence, and an operations console served by the same Go process.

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
The solution directory holds solve.sh with reference.patch, a standard
library patch applier, and a second valid implementation under
solution/alt_impl.
The eval_logs directory holds the behavior verifier, matrix runner, license
checker, executed logs, and SPDX inventory.
The docs directory holds migration design notes, an operator runbook, and
an OpenAPI 3.1 contract. The GitHub Actions workflow verifies checksums,
licenses, the evidence matrix, the container build, and the compose file.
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
sh eval_logs/run_verify.sh
```

The verifier entrypoint is pure sh plus Go standard library
(eval_logs/verify_behavior.go): no python3, patch, or git is required, so
it runs in a clean Go Alpine container as well as on a host checkout.

For the container stack, docker compose up --build starts the service on port
8080 with a named data volume. The Dockerfile is single-stage
golang:1.23-alpine and copies the task package to /app, so the final image
retains the Go toolchain on PATH and docker compose exec app sh
eval_logs/run_verify.sh can find go inside the running container. The image
builds with the Go standard library only, so module downloads are not part of
the build.

## Evidence

The eval_logs directory contains real captured output for the unmodified
workspace, the reference implementation, the alternative implementation, four
negative controls, an API smoke run, the clean environment, and a restricted
PATH clean apply run. In that run, patch and git are absent while both
implementations apply, pass Go tests, and pass all 108 behavior checks. It also
contains the SPDX inventory, the license scan, and alpine_verify.txt, a
restricted PATH capture (only sh, dirname, and go; python3, bash, patch,
and git absent) showing the unmodified workspace at 5 passed and 103
failed and both implementations at 108 of 108. Regenerate the matrix with python3 eval_logs/run_matrix.py, then verify
hashes with sha256sum -c SHA256SUMS. Docker was not available in the authoring
sandbox, so no container build timing is claimed there. The Dockerfile build
steps were mirrored locally with the installed Go toolchain, and the compose
healthcheck uses the binary healthcheck subcommand.
