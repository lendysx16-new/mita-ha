#!/usr/bin/env bash
set -euo pipefail

revision=${1:?Pass the validated commit SHA}
[[ $revision =~ ^[a-f0-9]{40}$ ]] || exit 2
IFS= read -r digest
if [[ $digest != frontend-only ]]; then
    [[ $digest =~ ^sha256:[a-f0-9]{64}$ ]] || exit 2
    IFS= read -r actor
    IFS= read -r token
    [[ -n $actor && -n $token ]] || exit 2
fi
built_file=.git/mita-deployed-build

if [[ $(git branch --show-current) != main || -n $(git rev-parse --show-prefix) ]]; then
    echo "Deploy from the root of a checkout on branch main." >&2
    exit 1
fi
if [[ -n $(git status --porcelain --untracked-files=no) ]]; then
    echo "Commit or remove tracked server changes before deploying." >&2
    exit 1
fi
if [[ ! -r .env ]]; then
    echo "The server checkout needs a readable .env file." >&2
    exit 1
fi

git fetch --no-tags origin refs/heads/main
if [[ $(git rev-parse FETCH_HEAD) != "$revision" ]]; then
    echo "Skipping superseded commit $revision. Deployments only apply the validated tip of main."
    exit 0
fi
if ! git merge-base --is-ancestor HEAD "$revision"; then
    echo "The server checkout has diverged from the validated revision." >&2
    exit 1
fi
if [[ $digest == frontend-only ]]; then
    built=$(cat -- "$built_file" 2>/dev/null || true)
    if [[ -z $built ]] || ! bash scripts/frontend-only.sh "$built" "$revision"; then
        echo "The server needs a backend image. Run Validate manually on main." >&2
        exit 1
    fi
else
    image="ghcr.io/lendysx16-new/mita-ha@$digest"
    (
        DOCKER_CONFIG=$(mktemp -d)
        export DOCKER_CONFIG
        trap 'rm -rf -- "$DOCKER_CONFIG"' EXIT
        printf '%s\n' "$token" | docker login ghcr.io --username "$actor" --password-stdin
        docker pull "$image"
    )
    unset token
    if [[ $(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image") != "$revision" ]]; then
        echo "The published image does not match the validated commit." >&2
        exit 1
    fi
fi

git merge --ff-only "$revision"
docker compose config --quiet
if [[ $digest != frontend-only ]]; then
    target=$(docker compose config --images backend)
    running=$(docker compose ps -q backend)
    if [[ -n $running ]]; then
        docker image tag "$(docker inspect -f '{{.Image}}' "$running")" "$target:previous"
    fi
    docker image tag "$image" "$target"
fi
bash scripts/start-compose.sh --no-build
printf '%s\n' "$revision" > "$built_file"
docker compose ps
