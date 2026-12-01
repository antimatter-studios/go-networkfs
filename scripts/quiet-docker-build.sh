# shellcheck shell=bash
# Keep the quiet build's diagnostics off the shell heap. On failure, show
# enough of the beginning and the end to identify the build and its error.
quiet_docker_build() (
    local size status
    # Not local: the subshell already keeps it to itself, and bash 3.2
    # (macOS) has dropped a function's locals by the time the trap runs.
    log="$(mktemp)" || exit
    trap 'rm -f -- "$log"' EXIT
    if docker build -q "$@" >"$log" 2>&1; then
        exit 0
    else
        status=$?
    fi
    size="$(wc -c <"$log")"
    if [ "$size" -le 16384 ]; then
        cat "$log" >&2
    else
        head -c 8192 "$log" >&2
        printf '\n[... docker build output omitted ...]\n' >&2
        tail -c 8192 "$log" >&2
    fi
    exit "$status"
)
