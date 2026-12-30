#!/usr/bin/env bash
set -euo pipefail

docker compose config --quiet
start="$PWD/scripts/start-compose.sh"
export COMPOSE_PROJECT_NAME="mita-migration-$$"
export TEST_IMAGE=${1:?Pass the backend image}
work=$(mktemp -d)
cd "$work"
mkdir .git
cat > compose.yaml <<'YAML'
services:
  backend:
    image: ${TEST_IMAGE}
    environment:
      MITA_ADMIN_PASSWORD: migration-smoke-password-123456
    volumes:
      - data:/data
volumes:
  data:
YAML
cat > legacy.yaml <<'YAML'
services:
  mita: &stub
    image: ${TEST_IMAGE}
    command: ["sleep", "600"]
    healthcheck:
      disable: true
  hysteria2: *stub
  unrelated: *stub
YAML

cleanup() {
    docker compose -f compose.yaml -f legacy.yaml down -v
    rm -rf -- "$work"
}
trap cleanup EXIT

docker compose run --rm -T backend /usr/local/bin/mita-helper init-backend
docker compose -f compose.yaml -f legacy.yaml up -d --wait
sentinel=$(docker compose -f compose.yaml -f legacy.yaml ps -q unrelated)
before=$(docker compose exec -T backend sha256sum /data/users.json /data/settings.json)
bash "$start" --no-build
after=$(docker compose exec -T backend sha256sum /data/users.json /data/settings.json)
[[ "$before" == "$after" ]]
[[ $(docker inspect -f '{{.State.Running}}' "$sentinel") == true ]]
[[ -z $(docker compose -f compose.yaml -f legacy.yaml ps -aq mita hysteria2) ]]
tar -tzf .git/mita-pre-mihomo.* | grep -Fx users.json
echo "Mihomo migration smoke test passed"
