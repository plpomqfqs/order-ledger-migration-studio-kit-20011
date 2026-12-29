#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [ -f workspace/internal/store/store.go ]; then
  echo "Reference solution already applied."
  exit 0
fi
python3 solution/apply_solution.py solution/reference.patch
echo "Reference solution applied."
