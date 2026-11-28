#!/usr/bin/env bash
# Usage: scripts/frontend-only.sh BASE_COMMIT HEAD_COMMIT
# Exits 0 when every file changed between the two commits takes effect without rebuilding
# the Docker images: the admin frontend (bind-mounted from the checkout by compose.yaml),
# its Node tests and documentation. Exits 1 otherwise, or when BASE is not a known commit.
# CI uses it to skip the image build; deploy-compose.sh uses it to skip `--build`.
set -euo pipefail

base=${1:?Pass the base commit}
head=${2:?Pass the head commit}
FRONTEND_ONLY='^(mita/web/|tests/[^/]+\.mjs$|README\.md$|mita/CHANGELOG\.md$)'

[[ $base =~ ^[a-f0-9]{40}$ && ! $base =~ ^0+$ ]] || exit 1
git cat-file -e "$base^{commit}" 2>/dev/null || exit 1
changed=$(git diff --name-only "$base" "$head")
[[ -z $changed ]] && exit 0
! grep -qvE "$FRONTEND_ONLY" <<<"$changed"
