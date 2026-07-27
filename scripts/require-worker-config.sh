#!/usr/bin/env bash
# wrangler.jsonc holds deployment-specific values and is gitignored, so a fresh
# clone does not have one. Fail with instructions rather than letting Wrangler
# report a missing config.
set -euo pipefail

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if [ ! -f "$root_dir/wrangler.jsonc" ]; then
  echo "wrangler.jsonc not found." >&2
  echo "Run: cp wrangler.example.jsonc wrangler.jsonc, then set the bucket name and PUBLIC_BASE_URL." >&2
  exit 1
fi
