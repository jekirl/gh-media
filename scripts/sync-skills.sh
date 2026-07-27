#!/usr/bin/env bash
set -euo pipefail

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source_file="$root_dir/skills/github-media/SKILL.md"

for target in \
  "$root_dir/.agents/skills/github-media/SKILL.md" \
  "$root_dir/.claude/skills/github-media/SKILL.md"
do
  mkdir -p "$(dirname "$target")"
  cp "$source_file" "$target"
done
