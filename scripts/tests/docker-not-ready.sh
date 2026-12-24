#!/usr/bin/env bash
#
# docker-not-ready.sh — a Docker that does not answer at once is asked again for a while,
# and one that never answers fails the start with Docker's own words.
#
# In job 143780935053 it was asked once, and why it did not answer was thrown away.
# THE FIXTURE IS A FAKE DOCKER, for the reason servers-liveness.sh gives.
# shellcheck disable=SC2317  # the workers and the cleanup call these
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
EXPECTED_CHECKS=33
checks=0
fails=0
is() { # is DESCRIPTION EXPECTED ACTUAL
    checks=$((checks + 1))
    [ "$2" = "$3" ] || { fails=$((fails + 1)); printf "  FAIL  %s\n        expected '%s', got '%s'\n" "$1" "$2" "$3"; }
}

sandbox="$(mktemp -d)"
export TMPDIR="$sandbox" # what an interrupted script leaves goes with it
# shellcheck source=scripts/tests/workers.bash disable=SC1091
. "$ROOT/scripts/tests/workers.bash"
cleanup() {
    stop_workers
    rm -rf "$sandbox"
}
clean_up_with cleanup
mkdir -p "$sandbox/bin"
cat > "$sandbox/bin/docker" <<'FAKE'
#!/usr/bin/env bash
[ "$1" = info ] || exit 0
if [ -n "${FAKE_TAKES:-}" ]; then sleep "$FAKE_TAKES"; fi # a slow runner: late to start
echo asked >> "$FAKE_DIR/asked"
if [ -n "${FAKE_IGNORES:-}" ]; then # the signal to stop
    trap '' TERM
    echo $$ >> "$FAKE_DIR/pids"
    for _ in $(seq 1 25); do sleep 1; done
    exit 0
fi
if [ -n "${FAKE_THEN_HANGS:-}" ] && [ "$(wc -l < "$FAKE_DIR/asked")" -gt 1 ]; then FAKE_HANGS=1; fi
if [ -n "${FAKE_HANGS:-}" ]; then echo $$ >> "$FAKE_DIR/pids"; exec sleep 300; fi
if [ "$(wc -l < "$FAKE_DIR/asked")" -le "${FAKE_REFUSALS:-0}" ]; then
    echo "Cannot connect to the daemon: try $(wc -l < "$FAKE_DIR/asked" | tr -d ' ')" >&2
    if [ -n "${FAKE_CLOCK:-}" ] && [ "$(wc -l < "$FAKE_DIR/asked")" -eq "$FAKE_REFUSALS" ]; then : > "$FAKE_DIR/time-up"; fi
    exit 1
fi
echo "Server Version: 1"
FAKE
chmod +x "$sandbox/bin/docker"

# Only the question is run: the function as servers.sh has it.
fns="$(sed -n '/^die() {/p; /^need_docker() {/,/^}/p' "$ROOT/scripts/servers.sh")"
# WITH FAKE_CLOCK THE FAKE DOCKER SAYS WHEN THE TIME IS UP: at its last refusal, however long
# that took to come, so a slow runner cannot use the time up (#252). One asked after that
# answers, so a need_docker that does not give up then ends with 0. Unset, SECONDS is a
# plain variable.
# shellcheck disable=SC2016 # expanded by the shell that runs need_docker
clock='unset SECONDS; SECONDS=0
tick() { if [ -e "$FAKE_DIR/time-up" ]; then SECONDS="$FAKE_CLOCK"; fi; }
sleep() { command sleep "$@"; tick; }
wait() { local was=0; builtin wait "$@" || was=$?; tick; return "$was"; }'
# THE CASES RUN SIDE BY SIDE, each with a folder of its own: most of them only wait.
ask() { # ask NAME WAIT [VAR=VALUE...]
    mkdir "$sandbox/$1"; : > "$sandbox/$1/asked"; : > "$sandbox/$1/pids"
    worker "$1" ask_now "$@"
}
ask_now() {
    local dir="$sandbox/$1" wait="$2" started status pid; shift 2
    started=$SECONDS
    env PATH="$sandbox/bin:$PATH" FAKE_DIR="$dir" "$@" bash -c "set -euo pipefail; $fns
if [ -n \"\${FAKE_CLOCK:-}\" ]; then $clock
fi
need_docker $wait" > "$dir/said" 2>&1 &
    pid=$!
    # One that never ends is stopped, later than any case may take, and its status says so.
    while kill -0 "$pid" 2>/dev/null && [ $((SECONDS - started)) -lt 40 ]; do sleep 0.1; done
    kill -9 "$pid" 2>/dev/null
    wait "$pid" 2>/dev/null
    status=$?
    echo "$status $((SECONDS - started)) complete" > "$dir/result"
}
dir="" status="" took=""
result() { # result NAME
    local complete=""
    dir="$sandbox/$1" status="" took=99
    if [ -f "$dir/result" ]; then read -r status took complete < "$dir/result"; fi
    is "$1: the result is complete" complete "$complete"
}
asked() { wc -l < "$dir/asked" | tr -d ' '; }

ask answers 30
ask late 30 FAKE_REFUSALS=2
ask never 3 FAKE_REFUSALS=2 FAKE_CLOCK=3
ask never-in-1s 3 FAKE_REFUSALS=2 FAKE_CLOCK=3 FAKE_TAKES=1
ask never-in-2s 3 FAKE_REFUSALS=2 FAKE_CLOCK=3 FAKE_TAKES=2
ask hangs 2 FAKE_HANGS=1
ask ignores 2 FAKE_IGNORES=1
ask then-hangs 4 FAKE_REFUSALS=999 FAKE_THEN_HANGS=1
ask once 0 FAKE_REFUSALS=999
join_workers all || fails=$((fails + 1))

result answers; is "a Docker that answers is enough" 0 "$status"
is "asked once" 1 "$(asked)"
is "and nothing is said" 0 "$(wc -c < "$dir/said" | tr -d ' ')"

result late; is "one that answers the third time is enough" 0 "$status"
is "asked three times" 3 "$(asked)"

result never; is "one that never answers fails" 1 "$status"
is "in the time given" 1 "$((took <= 8))"
is "and not at once" 1 "$(($(asked) > 1))"
is "with Docker's own last words" 1 "$(grep -c 'Cannot connect to the daemon: try [0-9]' "$dir/said")"
is "and what that means" 1 "$(grep -c 'did not answer in 3 s' "$dir/said")"

# A runner that is slow to start each try is no reason to ask only once (#252).
for slow in never-in-1s never-in-2s; do
    result "$slow"; is "$slow: one that never answers fails" 1 "$status"
    is "$slow: and not at once" 1 "$(($(asked) > 1))"
done

result hangs; is "one that hangs fails" 1 "$status"
is "in the time given too" 1 "$((took <= 8))"

result ignores; is "one that ignores the signal to stop fails" 1 "$status"
is "in the time given as well" 1 "$((took <= 10))"
is "and says so" 1 "$(grep -c 'did not answer in 2 s' "$dir/said")"
is "and it is gone" gone "$(kill -0 "$(tail -1 "$dir/pids")" 2>/dev/null && echo alive || echo gone)"

result then-hangs
is "the error before a try that hangs is shown" 1 "$(grep -c 'daemon: try 1' "$dir/said")"
# Whole seconds: a wait of 4 s takes more than 3, and a slow runner only adds to it.
is "and it is not given up early" 1 "$((took >= 3))"

result once; is "with no time given it is asked once" 1 "$(asked)"

# The start of the servers is the caller that gives it 30 seconds.
is "up waits 30 s" 1 "$(grep -c 'need_docker 30$' "$ROOT/scripts/servers.sh")"

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then printf '  FAIL  %s checks ran, not %s\n' "$checks" "$EXPECTED_CHECKS"; fails=$((fails + 1)); fi
[ "$fails" -eq 0 ] && echo "docker-not-ready: all checks passed"
exit $((fails > 0))
