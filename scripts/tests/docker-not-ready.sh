#!/usr/bin/env bash
#
# docker-not-ready.sh — a Docker that does not answer at once is asked again for a while,
# and one that never answers fails the start with Docker's own words.
#
# In job 143780935053 it was asked once, and why it did not answer was thrown away.
# THE FIXTURE IS A FAKE DOCKER, for the reason servers-liveness.sh gives.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
EXPECTED_CHECKS=14
checks=0
fails=0
is() { # is DESCRIPTION EXPECTED ACTUAL
    checks=$((checks + 1))
    [ "$2" = "$3" ] || { fails=$((fails + 1)); printf "  FAIL  %s\n        expected '%s', got '%s'\n" "$1" "$2" "$3"; }
}

sandbox="$(mktemp -d)"
trap '[ ! -f "$sandbox/pids" ] || xargs kill < "$sandbox/pids" 2>/dev/null; rm -rf "$sandbox"' EXIT
mkdir -p "$sandbox/bin"
cat > "$sandbox/bin/docker" <<'FAKE'
#!/usr/bin/env bash
[ "$1" = info ] || exit 0
echo asked >> "$FAKE_DIR/asked"
if [ -n "${FAKE_HANGS:-}" ]; then echo $$ >> "$FAKE_DIR/pids"; exec sleep 300; fi
if [ "$(wc -l < "$FAKE_DIR/asked")" -le "${FAKE_REFUSALS:-0}" ]; then
    echo "Cannot connect to the daemon: try $(wc -l < "$FAKE_DIR/asked" | tr -d ' ')" >&2
    exit 1
fi
echo "Server Version: 1"
FAKE
chmod +x "$sandbox/bin/docker"
export FAKE_DIR="$sandbox"

# Only the question is run: the function as servers.sh has it.
fns="$(sed -n '/^die() {/p; /^need_docker() {/,/^}/p' "$ROOT/scripts/servers.sh")"
ask() { # ask WAIT [VAR=VALUE...]
    : > "$sandbox/asked"
    local wait="$1"; shift
    started=$SECONDS
    env PATH="$sandbox/bin:$PATH" "$@" bash -c "set -euo pipefail; $fns
need_docker $wait" > "$sandbox/said" 2>&1
    status=$?; took=$((SECONDS - started))
}
asked() { wc -l < "$sandbox/asked" | tr -d ' '; }

ask 30; is "a Docker that answers is enough" 0 "$status"
is "asked once" 1 "$(asked)"
is "and nothing is said" 0 "$(wc -c < "$sandbox/said" | tr -d ' ')"

ask 30 FAKE_REFUSALS=2; is "one that answers the third time is enough" 0 "$status"
is "asked three times" 3 "$(asked)"

ask 3 FAKE_REFUSALS=999; is "one that never answers fails" 1 "$status"
is "in the time given" 1 "$((took <= 8))"
is "and not at once" 1 "$(($(asked) > 1))"
is "with Docker's own last words" 1 "$(grep -c "Cannot connect to the daemon: try $(asked)" "$sandbox/said")"
is "and what that means" 1 "$(grep -c 'did not answer in 3 s' "$sandbox/said")"

ask 2 FAKE_HANGS=1; is "one that hangs fails" 1 "$status"
is "in the time given too" 1 "$((took <= 8))"

ask 0 FAKE_REFUSALS=999; is "with no time given it is asked once" 1 "$(asked)"

# The start of the servers is the caller that gives it 30 seconds.
is "up waits 30 s" 1 "$(grep -c 'need_docker 30$' "$ROOT/scripts/servers.sh")"

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then printf '  FAIL  %s checks ran, not %s\n' "$checks" "$EXPECTED_CHECKS"; fails=$((fails + 1)); fi
[ "$fails" -eq 0 ] && echo "docker-not-ready: all checks passed"
exit $((fails > 0))
