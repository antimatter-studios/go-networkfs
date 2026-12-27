#!/usr/bin/env bash
#
# docker-suite.sh — the whole suite inside a container, so the only thing this
# machine needs is Docker: no Go toolchain, no C compiler, no chore.
#
# The servers are started on the host and joined to a shared network; the
# runner joins the same network and reaches them BY NAME on their internal
# ports rather than through published ones. That is also what makes the
# pipeline reproducible, since CI runs this same image — what a contributor
# runs with `chore test` is what the `integration (containerised)` job runs.
#
# THE SERVERS COME DOWN HOWEVER THIS ENDS. A trap, not a sequence: an
# interrupted run used to leave six containers and a network behind, and the
# next run then failed on a port that was already bound.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

# shellcheck source=scripts/quiet-docker-build.sh
. "$REPO/scripts/quiet-docker-build.sh"

# THE SIBLING IS MOUNTED, BECAUSE ../rust-fs-core DOES NOT EXIST IN THERE.
#
# The container runs `chore test:ci`, which runs rust-fs-core's tier.sh in
# place from ../rust-fs-core. This checkout is mounted at /src, so that path is
# /rust-fs-core in there: the sibling beside this checkout is mounted exactly
# there. Read-only, because the suite has no business writing to a checkout
# every other project on the machine shares.
CORE_ROOT="$(cd "$REPO/../rust-fs-core" 2>/dev/null && pwd)" \
    || { echo "docker-suite.sh: no ../rust-fs-core beside this checkout; run 'chore siblings'." >&2; exit 1; }

# shellcheck source=scripts/test-env.sh
. "$REPO/scripts/test-env.sh"

command -v docker >/dev/null 2>&1 \
    || { echo "docker-suite.sh: docker is not installed — this task IS the container." >&2; exit 1; }

# IN CI THE WAIT FOR THEM IS BOUNDED. The verdict is known by then, and a slow
# disk made it cost the run: job 143483066146 was still removing containers
# 179 s after its suite had passed when its time limit cancelled it. What is
# left running goes with the runner, as it did then.
SERVERS_DOWN_SECONDS="${SERVERS_DOWN_SECONDS:-30}"
# How long each step of the stop took, and which one the bound cut short: a file of
# its own, which CI uploads with the other logs, so the budgeted output does not grow.
export SERVERS_DOWN_LOG="$REPO/tmp/logs/servers-down.log"
cleanup() {
    local down waited=0 step
    { mkdir -p "${SERVERS_DOWN_LOG%/*}" && : > "$SERVERS_DOWN_LOG"; } 2>/dev/null || true
    if [ -z "${CI:-}" ]; then
        scripts/servers.sh down >/dev/null 2>&1 || true
        return 0
    fi
    scripts/servers.sh down >/dev/null 2>&1 &
    down=$!
    while kill -0 "$down" 2>/dev/null; do
        if [ "$waited" -ge "$((SERVERS_DOWN_SECONDS * 5))" ]; then
            echo "docker-suite.sh: the servers did not go away in ${SERVERS_DOWN_SECONDS}s; left running"
            kill "$down" 2>/dev/null || true
            step="$(sed -n '$s/^[^ ]* \(.*\): start$/\1/p' "$SERVERS_DOWN_LOG" 2>/dev/null || true)"
            { printf '%s cut short after %ss, still running: %s\n' "$(date -u +%H:%M:%SZ)" \
                "$SERVERS_DOWN_SECONDS" "${step:-no step}" >> "$SERVERS_DOWN_LOG"; } 2>/dev/null || true
            return 0
        fi
        sleep 0.2
        waited=$((waited + 1))
    done
}
trap cleanup EXIT

# Each phase reports its own seconds, because a job that runs out of time says
# only that it did, never which phase ate the budget.
phase_start=$SECONDS
phase_done() { printf 'phase %s: %ss\n' "$1" "$((SECONDS - phase_start))"; phase_start=$SECONDS; }

# CI RUNS THE SUITE ON ITS OWN RUNNER, against the same servers. The compiler
# image is 1.2 GB, which every runner unpacked again: of the 414 s the images
# took in job 143624442943 it was 59, and that run was cut off before a test.
SUITE_RUNNER="${SUITE_RUNNER:-container}"
case "$SUITE_RUNNER" in
    container) ;;
    host)
        export MOCK_COMPILER=host
        for cache in "${GO_MODULE_CACHE:-}" "${GO_BUILD_CACHE:-}"; do
            case "$cache" in /*) mkdir -p "$cache" ;; esac
        done
        case "${GO_MODULE_CACHE:-}" in /*) export GOMODCACHE="$GO_MODULE_CACHE" ;; esac
        case "${GO_BUILD_CACHE:-}" in /*) export GOCACHE="$GO_BUILD_CACHE" ;; esac
        ;;
    *) echo "docker-suite.sh: SUITE_RUNNER is container or host, not '$SUITE_RUNNER'" >&2; exit 2 ;;
esac

# The two servers no other container talks to are plain processes here.
servers=()
if [ "$SUITE_RUNNER" = host ]; then
    # In the shell: the sed of macOS knows no word boundary.
    for name in $(sed -n 's/^ALL_SERVERS="\(.*\)"/\1/p' scripts/servers.sh); do
        case "$name" in s3|mockapi) name="$name-native" ;; esac
        servers+=("$name")
    done
fi
scripts/servers.sh up "${servers[@]+"${servers[@]}"}"
phase_done "servers up"

if [ "$SUITE_RUNNER" = host ]; then
    export_suite_env
    trap 'phase_done "suite"; cleanup; phase_done "servers down"' EXIT
    chore test:ci
    exit
fi

# Built from the repository root, not from the Dockerfile's directory: the
# image copies scripts/ci-install-chore.sh so that how chore is pinned and
# checksummed is written down once. .dockerignore keeps the context small.
if [ "${OUTPUT_BUDGET_VERBOSE:-0}" = 1 ]; then
    docker build -t "$RUNNER_IMAGE" -f .github/docker/testrunner/Dockerfile .
else
    quiet_docker_build -t "$RUNNER_IMAGE" -f .github/docker/testrunner/Dockerfile .
fi
phase_done "runner image"

# The caches use named volumes locally and restored host directories in CI.
# /src is this checkout: the suite writes coverage.out and tmp/logs/
# where the host can read them, which is what CI uploads.
#
# `chore test:ci` inside, not a script: the container runs the same task name a
# developer runs when the servers are already up, and the runner image carries
# chore for exactly that reason.
#
# CI AND GITHUB_ACTIONS ARE FORWARDED because the C harnesses read them. A
# missing mount config is a skip on a laptop and a FAILURE in the job whose
# reason for existing is that the servers are up (issue #6) — and the harnesses
# run in here, where nothing about the outer runner is visible unless it is
# passed in. Empty on a developer machine, which is the laptop case.
module_cache="${GO_MODULE_CACHE:-go-networkfs-gomod}"
build_cache="$GO_BUILD_CACHE"
for cache in "$module_cache" "$build_cache"; do
    case "$cache" in /*) mkdir -p "$cache" ;; esac
done
trap 'phase_done "suite"; cleanup; phase_done "servers down"' EXIT
docker run --rm --network "$TEST_NETWORK" \
    -v "$REPO":/src -v "$module_cache":/go/pkg/mod \
    -v "$build_cache":/go/build-cache -e GOCACHE=/go/build-cache \
    -e SMB_ADDR=samba    -e SMB_PORT=445 \
    -e S3_ADDR=sss3      -e S3_PORT=5553 \
    -e FTP_ADDR=ftp      -e FTP_PORT=21 \
    -e SFTP_ADDR=sftp    -e SFTP_PORT=22 \
    -e DAV_ADDR=webdav   -e DAV_PORT=80 -e DAV_DIGEST_PORT=81 \
    -e DAV_SABRE_ADDR=sabredav -e DAV_SABRE_PORT=8080 \
    -e DAV_LIGHTTPD_ADDR=lighttpd -e DAV_LIGHTTPD_PORT=80 \
    -e DAV_LIGHTTPD_SESS_ADDR=lighttpd-sess -e DAV_LIGHTTPD_SESS_PORT=8080 \
    -e DAV_LIGHTTPD_SHA256_ADDR=lighttpd-sha256 -e DAV_LIGHTTPD_SHA256_PORT=8080 -e DAV_LIGHTTPD_SHA256_MD5_PORT=8081 \
    -e PROXY_ADDR=squid  -e PROXY_PORT=3128 \
    -e MOCK_ADDR=mockapi -e MOCK_PORT=8081 \
    -e OUTPUT_BUDGET_VERBOSE="${OUTPUT_BUDGET_VERBOSE:-0}" \
    -e CI="${CI:-}" -e GITHUB_ACTIONS="${GITHUB_ACTIONS:-}" \
    -v "$CORE_ROOT":/rust-fs-core:ro \
    "$RUNNER_IMAGE" chore test:ci
