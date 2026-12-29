#!/bin/sh
# Pure Go + sh verification entrypoint: no python3, patch, or git required,
# so it runs in a clean Go Alpine container as well as on a host checkout.
set -eu
cd "$(dirname "$0")/.."
PATH="/usr/local/go/bin:$PATH"
export PATH
GOPROXY=off
GOSUMDB=off
CGO_ENABLED=0
export GOPROXY GOSUMDB CGO_ENABLED
if [ -z "${HOME:-}" ]; then
  HOME=/tmp
  export HOME
fi
exec go run eval_logs/verify_behavior.go
