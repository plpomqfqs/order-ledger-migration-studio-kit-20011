#!/bin/sh
# Pure Go + sh verification entrypoint: no python3, patch, or git required.
# Default mode runs the clean-checkout baseline/reference/alternative
# end-to-end gate in temporary directories and exits 0 only when all three
# stages match their expected results. Pass --workspace-only to grade only
# the current workspace.
set -eu
cd "$(dirname "$0")/.."
PATH="/usr/local/go/bin:${PATH:-/usr/bin:/bin}"
export PATH
GOPROXY=off
GOSUMDB=off
CGO_ENABLED=0
export GOPROXY GOSUMDB CGO_ENABLED
if [ -z "${HOME:-}" ]; then
  HOME=/tmp
  export HOME
fi
if [ -z "${GOCACHE:-}" ]; then
  GOCACHE=/tmp/order-ledger-go-cache
  export GOCACHE
fi
if [ -z "${GOPATH:-}" ]; then
  GOPATH=/tmp/order-ledger-go
  export GOPATH
fi
exec go run eval_logs/verify_behavior.go "$@"
