#!/usr/bin/env bash
#
# servers-down-bounded.sh — taking the servers down is one request, and a slow
# one cannot cost a run its verdict.
#
# The containers were removed one after another, with no limit: 17 to 56 s of
# five passing runs. In job 143483066146 the suite had passed, and the job was
# still removing containers 179 s later when its time limit cancelled it.
#
# THE FIXTURE IS A FAKE DOCKER, for the reason servers-liveness.sh gives.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
EXPECTED_CHECKS=19
checks=0
fails=0
ok()   { checks=$((checks + 1)); }
fail() { checks=$((checks + 1)); fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"
         [ $# -gt 1 ] && printf '        %s\n' "$2"; }
is() { if [ "$2" = "$3" ]; then ok; else fail "$1" "expected '$2', got '$3'"; fi; }

sandbox="$(mktemp -d)"
trap '[ ! -f "$sandbox/log.pids" ] || xargs kill < "$sandbox/log.pids" 2>/dev/null; rm -rf "$sandbox"' EXIT
mkdir -p "$sandbox/bin" "$sandbox/rust-fs-core"
cat > "$sandbox/bin/docker" <<'FAKE'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_LOG"
case "$1" in
    rm) [ -z "${FAKE_RM_HANGS:-}" ] || { echo $$ >> "$FAKE_LOG.pids"; exec sleep 300 >/dev/null 2>&1; } ;;
    run) exit "${FAKE_RUN_STATUS:-0}" ;;
esac
exit 0
FAKE
chmod +x "$sandbox/bin/docker"
export FAKE_LOG="$sandbox/log"

# One request names every container, and the network goes after it.
: > "$FAKE_LOG"
PATH="$sandbox/bin:$PATH" bash "$ROOT/scripts/servers.sh" down
is "servers.sh down succeeds" 0 $?
is "all containers are removed by one request" 1 "$(grep -c '^rm -f ' "$FAKE_LOG")"
is "which names the eleven" 11 "$(grep '^rm -f ' "$FAKE_LOG" | wc -w | awk '{print $1 - 2}')"
is "and the network goes last" "network rm" "$(tail -1 "$FAKE_LOG" | cut -d' ' -f1,2)"
: > "$FAKE_LOG"
PATH="$sandbox/bin:$PATH" bash "$ROOT/scripts/servers.sh" down samba ftp
is "two named servers are two containers" 2 "$(grep '^rm -f ' "$FAKE_LOG" | wc -w | awk '{print $1 - 2}')"
is "and the network stays" 0 "$(grep -c '^network rm' "$FAKE_LOG")"

# docker-suite.sh, its servers started by a stand-in that does nothing.
mkdir -p "$sandbox/repo/scripts"
cp "$ROOT/scripts/"{docker-suite,test-env,quiet-docker-build}.sh "$sandbox/repo/scripts/"
cp "$ROOT/scripts/servers.sh" "$sandbox/repo/scripts/servers-real.sh"
cat > "$sandbox/repo/scripts/servers.sh" <<'FAKE'
#!/usr/bin/env bash
[ "$1" = up ] && { echo "up $*" >> "${FAKE_LOG:-/dev/null}"; exit 0; }
docker rm -f everything
FAKE
grep '^ALL_SERVERS=' "$ROOT/scripts/servers.sh" >> "$sandbox/repo/scripts/servers.sh"   # docker-suite.sh reads the list
chmod +x "$sandbox/repo/scripts/servers.sh"
suite() { # CI SUITE-STATUS [HANGS]: an empty HANGS does not hang; "0" would
    CI="$1" FAKE_RUN_STATUS="$2" FAKE_RM_HANGS="${3:-}" SERVERS_DOWN_SECONDS=2 \
        PATH="$sandbox/bin:$PATH" bash "$sandbox/repo/scripts/docker-suite.sh" 2>&1
}
hung() { wc -l 2>/dev/null < "$FAKE_LOG.pids" | tr -d ' '; } # removals that hung so far
started=$SECONDS
out="$(suite true 0 1)"
is "a suite that passed passes, though its servers do not go away" 0 $?
if [ $((SECONDS - started)) -lt 60 ]; then ok; else fail "the wait for them is bounded" "$((SECONDS - started))s"; fi
is "a removal that hangs was reached" 1 "$(hung)"
case "$out" in *"left running"*) ok ;; *) fail "and the output says so" "$out" ;; esac
suite true 7 1 >/dev/null
is "a suite that failed keeps its own status" 7 $?
is "and its removal hung too" 2 "$(hung)"

# On the runner itself: no compiler image, the same servers, the suite's status.
cat > "$sandbox/bin/chore" <<'FAKE'
#!/usr/bin/env bash
echo "chore $* MOCK=$MOCK_COMPILER FTP=$FTP_HOST"
exit "${FAKE_SUITE_STATUS:-0}"
FAKE
chmod +x "$sandbox/bin/chore"
: > "$FAKE_LOG"
out="$(SUITE_RUNNER=host suite true 0)"
is "the suite on the runner passes" 0 $?
case "$out" in *"chore test:ci MOCK=host FTP=127.0.0.1"*) ok ;; *) fail "it reaches the servers on this machine" "$out" ;; esac
is "S3 and the mock server are processes, the rest containers" \
    "up up sabredav samba sftp lighttpd lighttpd-sess lighttpd-sha256 squid webdav mockapi-native ftp s3-native" "$(grep '^up ' "$FAKE_LOG" | tail -1)"
is "it builds and runs no container of its own" 0 "$(grep -cE '^(build|run) ' "$FAKE_LOG")"
FAKE_SUITE_STATUS=7 SUITE_RUNNER=host suite true 0 >/dev/null
is "and a suite that failed fails" 7 $?

# In a container, every server is one: the suite reaches them by name.
: > "$FAKE_LOG"; suite true 0 >/dev/null
is "the containerised suite asks for the default servers" "up up" "$(grep '^up ' "$FAKE_LOG" | tail -1)"

is "no other removal hung" 2 "$(hung)"

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then
    printf '  FAIL  %s checks ran, not %s\n' "$checks" "$EXPECTED_CHECKS"; fails=$((fails + 1))
fi
[ "$fails" -eq 0 ]
