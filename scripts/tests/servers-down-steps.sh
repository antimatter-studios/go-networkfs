#!/usr/bin/env bash
#
# servers-down-steps.sh — a stop of the servers records how long each step took,
# and one that is cut short records the step it was in.
#
# Some integration runs gave up on the servers after 30 s, and no log could say
# which step had taken the time (issue #287). The record is a file of its own in
# tmp/logs/, which the job uploads; the suite's budgeted output does not grow.
#
# THE FIXTURE IS A FAKE DOCKER, for the reason servers-liveness.sh gives.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
EXPECTED_CHECKS=15
checks=0
fails=0
ok()   { checks=$((checks + 1)); }
fail() { checks=$((checks + 1)); fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"
         [ $# -gt 1 ] && printf '        %s\n' "$2"; }
is() { if [ "$2" = "$3" ]; then ok; else fail "$1" "expected '$2', got '$3'"; fi; }

sandbox="$(mktemp -d)"
trap '[ ! -f "$sandbox/pids" ] || xargs kill < "$sandbox/pids" 2>/dev/null; rm -rf "$sandbox"' EXIT
mkdir -p "$sandbox/bin" "$sandbox/rust-fs-core" "$sandbox/repo/scripts"
cat > "$sandbox/bin/docker" <<'FAKE'
#!/usr/bin/env bash
case "$1 ${2:-}" in
    "rm "*) [ -z "${FAKE_RM_HANGS:-}" ] || { echo $$ >> "$FAKE_PIDS"; exec sleep 300 >/dev/null 2>&1; } ;;
    "network rm") sleep "${FAKE_NETWORK_RM_SECONDS:-0}" ;;
esac
exit 0
FAKE
chmod +x "$sandbox/bin/docker"
export FAKE_PIDS="$sandbox/pids"

# The real docker-suite.sh and the real `down`; only starting the servers is a stand-in.
cp "$ROOT/scripts/"{docker-suite,test-env,quiet-docker-build,sss3-server}.sh "$sandbox/repo/scripts/"
cp "$ROOT/scripts/servers.sh" "$sandbox/repo/scripts/servers-real.sh"
cat > "$sandbox/repo/scripts/servers.sh" <<'FAKE'
#!/usr/bin/env bash
[ "$1" = up ] && exit 0
exec "${BASH_SOURCE[0]%/*}/servers-real.sh" "$@"
FAKE
chmod +x "$sandbox/repo/scripts/"*.sh

record="$sandbox/repo/tmp/logs/servers-down.log"
suite() { # SERVERS_DOWN_SECONDS; the fakes are set by the caller
    CI=true SERVERS_DOWN_SECONDS="$1" PATH="$sandbox/bin:$PATH" \
        bash "$sandbox/repo/scripts/docker-suite.sh" 2>&1
}
seconds_of() { sed -n "s/^[0-9:]*Z $1: \([0-9][0-9]*\)s\$/\1/p" "$record" 2>/dev/null; }
timed() { # DESCRIPTION STEP
    if [ -n "$(seconds_of "$2")" ]; then ok; else fail "$1" "$(cat "$record" 2>&1)"; fi
}

# A stop that ends by itself: every step has its seconds, the slow one the most.
out="$(FAKE_NETWORK_RM_SECONDS=2 suite 60)"
is "a suite whose servers stop slowly passes" 0 $?
timed "a finished stop times the S3 process" s3-native
timed "and the mock server's" mockapi-native
timed "and the removal of the containers" "docker rm"
slow="$(seconds_of "docker network rm")"
if [ "${slow:-0}" -ge 2 ]; then ok; else fail "and the slow step has the seconds it took" "$(cat "$record" 2>&1)"; fi
is "a finished stop was not cut short" 0 "$(grep -c 'cut short' "$record" 2>/dev/null || true)"
is "the suite prints its four phases" 4 "$(printf '%s\n' "$out" | grep -c '^phase ')"
is "and nothing else" 4 "$(printf '%s\n' "$out" | wc -l | tr -d ' ')"

# A stop the bound ends: the steps before it are timed, and the one it was in is named.
out="$(FAKE_RM_HANGS=1 suite 5)"
is "a suite whose servers do not stop passes" 0 $?
case "$out" in *"left running"*) ok ;; *) fail "and its output still says so" "$out" ;; esac
timed "a stop cut short times the S3 process" s3-native
timed "and the mock server's" mockapi-native
is "and gives the step that never ended no time" "" "$(seconds_of "docker rm")"
is "but names it as still running" 1 \
    "$(grep -c 'cut short after 5s, still running: docker rm$' "$record" 2>/dev/null || true)"
is "and holds this stop alone" 0 "$(grep -c 'docker network rm' "$record" 2>/dev/null || true)"

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then
    printf '  FAIL  %s checks ran, not %s\n' "$checks" "$EXPECTED_CHECKS"; fails=$((fails + 1))
fi
[ "$fails" -eq 0 ]
