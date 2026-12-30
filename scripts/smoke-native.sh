#!/usr/bin/env bash
set -euo pipefail

backend_image=${1:?usage: smoke-native.sh BACKEND_IMAGE [DATA_DIR]}
data_dir=${2:-}
curl_image=curlimages/curl:8.11.1
password=mita-smoke-admin-password-123456
volume=mita-smoke-$$
backend=""

if [[ -n "$data_dir" ]]; then
  mount="$data_dir:/data"
else
  docker volume create "$volume" >/dev/null
  mount="$volume:/data"
fi

cleanup() {
  local status=$?
  if [[ $status -ne 0 ]]; then
    [[ -n "$backend" ]] && { echo "--- backend logs"; docker logs "$backend" 2>&1 | tail -60; }
  fi
  docker rm -f "$backend" >/dev/null 2>&1 || true
  [[ -z "$data_dir" ]] && docker volume rm "$volume" >/dev/null 2>&1 || true
  exit $status
}
trap cleanup EXIT

backend=$(docker run -d -v "$mount" \
  -e MITA_ADMIN_PASSWORD="$password" \
  -e MITA_SUBSCRIPTION_BASE_URL=http://127.0.0.1:8099 \
  "$backend_image")

healthy=false
for _ in $(seq 1 60); do
  if docker exec "$backend" /usr/local/bin/mita-helper healthcheck >/dev/null 2>&1; then
    healthy=true
    break
  fi
  sleep 1
done
$healthy || { echo "backend never became healthy" >&2; exit 1; }


api() {
  docker run --rm --network "container:$backend" "$curl_image" -sS "$@"
}

status=$(api -o /dev/null -w '%{http_code}' http://127.0.0.1:8098/api/state)
[[ "$status" == 401 ]] || { echo "unauthenticated /api/state returned $status" >&2; exit 1; }

state=$(api -f -u "admin:$password" http://127.0.0.1:8098/api/state)
grep -q '"users"' <<<"$state" || { echo "/api/state has no users: $state" >&2; exit 1; }

username=smoke$$
created=""
for _ in $(seq 1 30); do
  response=$(api -u "admin:$password" -H 'Content-Type: application/json' \
    -d "{\"username\": \"$username\"}" -w '\n%{http_code}' http://127.0.0.1:8098/api/users)
  code=${response##*$'\n'}
  if [[ "$code" == 2* ]]; then
    created=${response%$'\n'*}
    break
  fi
  if [[ "$code" != 503 ]]; then
    echo "creating a user returned $code: ${response%$'\n'*}" >&2
    exit 1
  fi
  sleep 1
done
[[ -n "$created" ]] || { echo "creating a user kept returning 503" >&2; exit 1; }

token_path=$(grep -o '/sub/[A-Za-z0-9_-]*' <<<"$created" | head -1)
[[ -n "$token_path" ]] || token_path=$(api -f -u "admin:$password" http://127.0.0.1:8098/api/state | grep -o '/sub/[A-Za-z0-9_-]*' | tail -1)
[[ -n "$token_path" ]] || { echo "no subscription URL for $username" >&2; exit 1; }

profile=$(api -f "http://127.0.0.1:8099$token_path")
grep -q '^proxies:' <<<"$profile" || { echo "subscription is not a Clash profile: ${profile:0:300}" >&2; exit 1; }

status=$(api -o /dev/null -w '%{http_code}' http://127.0.0.1:8099/sub/not-a-real-token-000000)
[[ "$status" == 404 ]] || { echo "unknown subscription token returned $status" >&2; exit 1; }

device=$(api -f -H 'X-HWID: 0123456789ABCDEF' -H 'X-Device-Model: SmokePhone' "http://127.0.0.1:8099$token_path?raw=1")
grep -q 'SmokePhone' <<<"$device"
grep -q 'name: AUTO' <<<"$device"
repeat=$(api -f -H 'X-HWID: 0123456789ABCDEF' "http://127.0.0.1:8099$token_path?raw=1")
[[ "$repeat" == "$device" ]]
api -f -u "admin:$password" http://127.0.0.1:8098/api/traffic | grep -q "$username"
echo "Mihomo backend smoke test passed"
