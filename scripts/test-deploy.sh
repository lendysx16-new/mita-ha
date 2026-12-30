#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export PATH="$work/bin:$PATH" LOG="$work/docker.log"
mkdir -p "$work/bin" "$work/repo/scripts"
cp scripts/{deploy-compose,frontend-only,start-compose}.sh "$work/repo/scripts/"
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
echo "$*" >> "$LOG"
case "$*" in
    'login ghcr.io --username test --password-stdin')
        [[ $(cat) == dummy-token && -d $DOCKER_CONFIG ]] || exit 1
        echo "$DOCKER_CONFIG" > "$LOG.config" ;;
    "pull $IMAGE") ;;
    "image inspect "*"$IMAGE") echo "$LABEL" ;;
    'compose config --quiet'|'compose config --environment') ;;
    'compose config --images backend') echo test-backend ;;
    'compose ps -q backend') echo backend-id ;;
    'inspect -f {{.Image}} backend-id') echo running-image ;;
    'image tag running-image test-backend:previous'|"image tag $IMAGE test-backend") ;;
    'compose ps --all --quiet --orphans'|'compose ps') ;;
    'compose up -d --no-build --pull never --wait --wait-timeout 180') ;;
    *) echo "Unexpected command: docker $*" >&2; exit 1 ;;
esac
STUB
chmod +x "$work/bin/docker"
cd "$work/repo"
git init -q -b main
git remote add origin .
git add scripts
git -c user.name=test -c user.email=test@example.com commit -qm backend
touch .env
revision=$(git rev-parse HEAD)
digest=sha256:$(printf '%064d' 1)
export IMAGE="ghcr.io/lendysx16-new/mita-ha@$digest" LABEL=wrong
deploy() {
    printf '%s\n' "$1" test dummy-token | bash scripts/deploy-compose.sh "$revision"
}
if deploy latest || deploy frontend-only || [[ -e $LOG ]]; then exit 1; fi
if deploy "$digest"; then exit 1; fi
[[ ! -e .git/mita-deployed-build && ! -d $(cat "$LOG.config") ]] || exit 1
if grep -Eq 'image tag|compose up|dummy-token' "$LOG"; then exit 1; fi
export LABEL=$revision
deploy "$digest"
grep -Fx "image tag $IMAGE test-backend" "$LOG"
grep -F 'compose up -d --no-build --pull never' "$LOG"
[[ $(cat .git/mita-deployed-build) == "$revision" && ! -d $(cat "$LOG.config") ]] || exit 1
echo update > README.md
git add README.md
git -c user.name=test -c user.email=test@example.com commit -qm frontend
revision=$(git rev-parse HEAD)
> "$LOG"
deploy frontend-only
if grep -Eq 'login|pull ghcr|image tag|compose build' "$LOG"; then exit 1; fi
[[ $(cat .git/mita-deployed-build) == "$revision" ]] || exit 1
