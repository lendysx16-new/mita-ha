#!/usr/bin/env bash
set -euo pipefail

site=
cert_dir=
while IFS='=' read -r name value; do
    case "$name" in
        MITA_PUBLIC_HOST) site=$value ;;
        CADDY_CERT_DIR) cert_dir=$value ;;
    esac
done < <(docker compose config --environment | grep -E '^(MITA_PUBLIC_HOST|CADDY_CERT_DIR)=')
if [[ -z $cert_dir && $site =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*$ ]]; then
    site=${site,,}
    for dir in /var/lib/caddy/.local/share/caddy/certificates/*/"$site"; do
        if [[ -f "$dir/$site.crt" && -f "$dir/$site.key" ]]; then
            export CADDY_CERT_DIR="$dir"
            break
        fi
    done
fi

if [[ ${1:-} == --no-build ]]; then
    exec docker compose up -d --no-build --wait --wait-timeout 180
fi
docker compose build
containers=$(docker compose ps --all --quiet --orphans)
legacy=()
status_volume=
for id in $containers; do
    service=$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.service" }}' "$id")
    case "$service" in
        mita|hysteria2) legacy+=("$id") ;;
        *) continue ;;
    esac
    if [[ $service == hysteria2 && $(docker inspect -f '{{.State.Running}}' "$id") == true ]]; then
        status_volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/run/hysteria2"}}{{.Name}}{{end}}{{end}}' "$id")
    fi
done

if (( ${#legacy[@]} )); then
    options=(--no-deps --rm -T)
    if [[ -n $status_volume ]]; then
        options+=(-v "$status_volume:/run/hysteria2:ro")
    fi
    docker compose run "${options[@]}" backend /usr/local/bin/mita-helper prepare-migration
    docker stop --time 30 "${legacy[@]}"
    docker compose stop --timeout 30 backend
    umask 077
    backup=$(mktemp .git/mita-pre-mihomo.XXXXXXXX)
    docker compose run --rm -T --no-deps --entrypoint /bin/sh backend -ec '
        cd /data
        set -- users.json settings.json mita-server.json
        for path in mita-state hysteria2-traffic.json; do
            if [ -e "$path" ]; then set -- "$@" "$path"; fi
        done
        tar -czf - "$@"
    ' > "$backup"
    echo "Saved pre-migration backup to $backup"
fi

docker compose up -d --no-build --wait --wait-timeout 180
if (( ${#legacy[@]} )); then
    docker rm "${legacy[@]}"
fi
