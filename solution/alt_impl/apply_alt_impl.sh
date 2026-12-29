#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
if [ -f workspace/internal/app/journal.go ]; then
  echo "Alternative solution already applied."
  exit 0
fi
python3 solution/apply_solution.py solution/alt_impl/alt_impl.patch
echo "Alternative solution applied."
