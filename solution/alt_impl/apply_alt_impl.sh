#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
if [ -f workspace/internal/app/journal.go ]; then
  echo "Alternative solution already applied."
  exit 0
fi
if git apply --check solution/alt_impl/alt_impl.patch 2>/dev/null; then
  git apply solution/alt_impl/alt_impl.patch
else
  patch -p1 --forward < solution/alt_impl/alt_impl.patch
fi
echo "Alternative solution applied."
