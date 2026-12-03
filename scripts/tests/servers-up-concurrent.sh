#!/usr/bin/env bash
#
# servers-up-concurrent.sh — `servers.sh up` starts independent servers side by
# side, a bounded number at a time, and a run still reads and fails as one.
#
# Eleven servers one after another took 162s and 185s of the integration job's
# five minutes on a self-hosted runner, so the suite was cancelled while every
# test it had reached was passing. Each server has its own image, container and
# port; nothing but the network has to exist before them.
#
# THE PROOF IS A RENDEZVOUS, NOT A STOPWATCH. The fake `docker build` holds until
# the expected number of builds have begun. Servers started one at a time can
# never satisfy it, so the check does not depend on how fast this machine is.
#
# THE FIXTURE IS A FAKE DOCKER for the reason servers-liveness.sh gives: the
# macOS runner has no daemon. The published ports are really bound, because
# servers.sh really probes them.
#
# Quiet on success: this tier's output is budgeted.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

EXPECTED_CHECKS=41
checks=0
fails=0

ok()   { checks=$((checks + 1)); }
fail() { checks=$((checks + 1)); fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"
         [ $# -gt 1 ] && printf '        %s\n' "$2"; }

check_equal() { # DESCRIPTION EXPECTED ACTUAL
    if [ "$2" = "$3" ]; then ok; else fail "$1" "expected '$2', got '$3'"; fi
}

check_contains() { # DESCRIPTION NEEDLE HAYSTACK
    case "$3" in
        *"$2"*) ok ;;
        *)      fail "$1" "no '$2' in: $(printf '%s' "$3" | tr '\n' '|')" ;;
    esac
}

check_lacks() { # DESCRIPTION NEEDLE HAYSTACK
    case "$3" in
        *"$2"*) fail "$1" "found '$2' in: $(printf '%s' "$3" | tr '\n' '|')" ;;
        *)      ok ;;
    esac
}

if ! command -v python3 >/dev/null 2>&1; then
    printf '  FAIL  python3 is needed to bind the published ports this guard probes.\n'
    printf '        Install python3 — servers.sh waits on those ports.\n'
    exit 1
fi

sandbox="$(mktemp -d)"
export TMPDIR="$sandbox" # what an interrupted script leaves goes with it
listener_pid=""
# shellcheck source=scripts/tests/workers.bash disable=SC1091
. "$ROOT/scripts/tests/workers.bash"
cleanup() {
    stop_workers
    if [ -n "$listener_pid" ]; then
        kill "$listener_pid" 2>/dev/null
        wait "$listener_pid" 2>/dev/null   # bash 3.2 reports the kill otherwise
    fi
    rm -rf "$sandbox"
}
clean_up_with cleanup

# --- Published ports, held open for the whole file. -------------------------
# In the order the ports are read below, each answering as its server does.
python3 "$ROOT/scripts/tests/answering_ports.py" "$sandbox/ports" 600 \
    ssh http smb http http http http ftp &
listener_pid=$!

for _ in $(seq 1 50); do
    [ -f "$sandbox/ports" ] && break
    sleep 0.1
done
read -r port_sftp port_squid port_samba port_mockapi port_sabredav port_lighttpd port_s3 port_ftp \
    < "$sandbox/ports" || true
if [ -n "${port_ftp:-}" ]; then ok; else
    fail "the fixture's published ports are bound"
    exit 1
fi

# --- The fake docker. -------------------------------------------------------
#
# A server is in flight from its `docker build` until its `docker run` is done.
# Every build records how many were in flight as it began, then waits at the
# rendezvous and lingers long enough for an unbounded start to show itself.
mkdir -p "$sandbox/bin"
cat > "$sandbox/bin/docker" <<'STUB'
#!/usr/bin/env bash
previous=""
count() { ls "$1" | wc -l | tr -d ' '; }
call() { printf '%s\n' "$*" >> "$FAKE_DIR/calls"; }
case "$1" in
    info|rm|logs) exit 0 ;;
    image)
        # Each invocation of servers.sh starts with an empty image store.
        [ "$2" = inspect ] && grep -Fxq -- "pull-end $3" "$FAKE_DIR/calls" 2>/dev/null
        exit
        ;;
    pull)
        image="${@: -1}"
        call "pull-start $image"
        tries="$(grep -cFx -- "pull-start $image" "$FAKE_DIR/calls")"
        if [ "$image" = "${FAKE_PULL_FAIL:-}" ] && [ "$tries" -le "${FAKE_PULL_FAIL_TIMES:-99}" ]; then
            sleep "${FAKE_PULL_FAIL_SECONDS:-0}"
            call "pull-end-failed $image"
            echo "fake docker: $image would not pull" >&2
            exit 1
        fi
        sleep "${FAKE_PULL_DELAY:-0}"
        call "pull-end $image"
        exit 0
        ;;
    inspect) echo true; exit 0 ;;
    network)
        call "network $2"
        [ "$2" = create ]
        exit
        ;;
    build)
        call build-start
        tag=""
        while [ $# -gt 0 ]; do
            [ "$1" = -t ] && { tag="$2"; break; }
            shift
        done
        call "build $tag"
        if [ "$tag" = "${FAKE_BUILD_FAIL:-}" ]; then
            call "build-failed $tag"
            echo "fake docker: $tag would not build" >&2
            exit 1
        fi
        sleep 0.3
        exit 0
        ;;
    run)
        call run-start
        # The mock server's compile is a throwaway container, not a server.
        case " $* " in *" --name "*) ;; *) exit 0 ;; esac
        call "run $*"
        name=""
        for arg in "$@"; do
            [ "$previous" = --name ] && name="$arg"
            previous="$arg"
        done
        : > "$FAKE_DIR/started/$name"
        echo $(( $(count "$FAKE_DIR/started") - $(count "$FAKE_DIR/finished") )) \
            >> "$FAKE_DIR/in-flight"
        for _ in $(seq 1 50); do
            [ "$(count "$FAKE_DIR/started")" -ge "${FAKE_RENDEZVOUS:-0}" ] && break
            sleep 0.1
        done
        if [ "$(count "$FAKE_DIR/started")" -lt "${FAKE_RENDEZVOUS:-0}" ]; then
            : > "$FAKE_DIR/rendezvous-missed"
            echo "fake docker: nothing else started beside $name" >&2
            exit 1
        fi
        sleep 0.3
        if [ "$name" = "${FAKE_FAIL:-}" ]; then
            echo "fake docker: $name would not start" >&2
            exit 1
        fi
        [ "$name" = "${FAKE_SLOW:-}" ] && sleep 1
        : > "$FAKE_DIR/finished/$name"
        echo "$name" >> "$FAKE_DIR/completed"
        exit 0
        ;;
    *) echo "fake docker: unexpected subcommand '$1'" >&2; exit 97 ;;
esac
STUB
cat > "$sandbox/bin/curl" <<'STUB'
#!/usr/bin/env bash
# The bound port stands in for S3, so answer its health check here.
exit 0
STUB
chmod +x "$sandbox/bin/docker" "$sandbox/bin/curl"

NAMES="sftp squid samba mockapi sabredav lighttpd"

# One run, and everything it leaves, in $sandbox/state or the folder named. Extra
# VAR=value arguments reach servers.sh.
start_up() { # FOLDER [VAR=value...]
    local state="$sandbox/$1"; shift
    rm -rf "$state"
    mkdir -p "$state/started" "$state/finished"
    # shellcheck disable=SC2086  # the words are the point
    (
        cd "$ROOT" || exit 98
        # RUN_TAG is set, not inherited: the names servers.sh uses carry the
        # run's tag on CI (scripts/test-env.sh) and would not on a workstation.
        # A tag of the fixture's own makes this guard assert the same names in
        # both places, and the ones a shared host actually gets.
        env PATH="$sandbox/bin:$PATH" FAKE_DIR="$state" RUN_TAG=fixture \
            SFTP_PORT="$port_sftp" PROXY_PORT="$port_squid" \
            SMB_PORT="$port_samba" MOCK_PORT="$port_mockapi" \
            DAV_SABRE_PORT="$port_sabredav" DAV_LIGHTTPD_PORT="$port_lighttpd" \
            S3_PORT="$port_s3" FTP_PORT="$port_ftp" \
            S3_IMAGE=fixture/s3:1 FTP_IMAGE=fixture/ftp:1 MOCK_BUILD_IMAGE=fixture/mock-compiler:1 \
            "$@" scripts/servers.sh up $NAMES
    ) > "$state/stdout" 2> "$state/stderr"
    echo "$?" > "$state/rc"
}
result_of() { # FOLDER: fills $state, $rc, $out and $err
    state="$sandbox/$1"
    rc="$(cat "$state/rc")"
    out="$(cat "$state/stdout")"
    err="$(cat "$state/stderr")"
}
run_up() { start_up state "$@"; result_of state; }

# STARTED FIRST AND READ AT THE END: these three sleep through the retries of a pull that
# fails, and nothing in them depends on how long anything takes beside them.
NAMES_BEFORE="$NAMES"
NAMES="samba sftp s3"
worker no-image start_up no-image SERVERS_UP_JOBS=8 FAKE_PULL_FAIL=alpine:3.20.10
NAMES="s3 ftp"
worker once start_up once SERVERS_UP_JOBS=8 FAKE_PULL_FAIL=fixture/s3:1 FAKE_PULL_FAIL_TIMES=1
NAMES="s3"
worker slow-fail start_up slow-fail SERVERS_UP_JOBS=8 FAKE_PULL_FAIL=fixture/s3:1 FAKE_PULL_FAIL_SECONDS=3 PULL_RETRY_WITHIN=1
NAMES="$NAMES_BEFORE"

peak_in_flight() { sort -n "$sandbox/state/in-flight" 2>/dev/null | tail -1; }

# --- Servers start together, as many as the limit allows and no more. -------
run_up SERVERS_UP_JOBS=2 FAKE_RENDEZVOUS=2
check_equal "two servers are in flight at once when the limit is two" 0 "$rc"
if [ -e "$sandbox/state/rendezvous-missed" ]; then
    fail "a second server starts while the first is still building" "$err"
else ok; fi
check_equal "the limit of two is never exceeded" 2 "$(peak_in_flight)"

# --- The default is a bound as well. ----------------------------------------
run_up FAKE_RENDEZVOUS=4
check_equal "four servers start together by default" 0 "$rc"
check_equal "no more than four are in flight by default" 4 "$(peak_in_flight)"

# --- The network exists before anything needs it. ---------------------------
check_equal "the network is created before the first server" \
    "network create" "$(awk '/^(network create|build-start|run-start)/ {print; exit}' "$sandbox/state/calls")"
check_equal "every container joins the test network" 6 \
    "$(grep -c -- '--network go-networkfs-test-fixture ' "$sandbox/state/calls")"

# --- The report keeps the order asked for, whatever finishes first. ---------
run_up SERVERS_UP_JOBS=6 FAKE_SLOW=go-networkfs-sftp-fixture
check_equal "the first server named is the last to finish here" \
    go-networkfs-sftp-fixture "$(tail -1 "$sandbox/state/completed" 2>/dev/null)"
check_equal "ready lines follow the order the servers were named in" \
    "$NAMES" "$(printf '%s\n' "$out" | awk '{print $1}' | tr '\n' ' ' | sed 's/ $//')"

# --- A failure anywhere is fatal, not only one in the last server. ----------
run_up SERVERS_UP_JOBS=6 FAKE_FAIL=go-networkfs-sftp-fixture
check_equal "one server failing fails the whole command" 1 "$rc"
check_contains "the failing server's own error is printed" \
    "go-networkfs-sftp-fixture would not start" "$err"
check_lacks "the failed server is not reported ready" "sftp     127.0.0.1" "$out"

# --- Progress is on disk before the report, for a run that is killed. --------
run_up SERVERS_UP_JOBS=6 FAKE_FAIL=go-networkfs-sftp-fixture SERVERS_PROGRESS_LOG="$sandbox/progress"
check_contains "a started server is in the progress log" "server sftp: start" "$(cat "$sandbox/progress" 2>/dev/null)"
check_equal "the servers that came up, and only those, are ready in the progress log" \
    "lighttpd mockapi sabredav samba squid" \
    "$(awk '$2 == "server" && $4 == "ready" {sub(":", "", $3); print $3}' "$sandbox/progress" 2>/dev/null | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')"

# --- A server starts when its own images are there, not all of them. --------
# Appends to calls record the event order. Delay the cold pulls so a server that
# waited for every image would be seen starting after the last one.
NAMES="sabredav samba sftp lighttpd squid mockapi s3 ftp" run_up SERVERS_UP_JOBS=8 FAKE_PULL_DELAY=0.3
check_equal "the requested servers start with a cold image store" 0 "$rc"
calls="$sandbox/state/calls"
check_equal "server image pulls never overlap" "" "$(awk '
    /^pull-start / && active {print "overlapping pulls"; exit}
    /^pull-start / {active = 1}
    /^pull-end / {active = 0}
' "$calls")"

required_images=(alpine:3.20.10 fixture/ftp:1 fixture/mock-compiler:1 fixture/s3:1)
check_equal "each required image is pulled exactly once" \
    "$(printf '%s\n' "${required_images[@]}" | LC_ALL=C sort)" \
    "$(awk '/^pull-end / {print $2}' "$calls" | LC_ALL=C sort)"
check_equal "the first server named builds before the last image is pulled" 1 "$(awk '
    /^build go-networkfs-servers:/ {built = NR}
    /^pull-end /  {last = NR}
    END {print (built && built < last) ? 1 : 0}
' "$calls")"
check_equal "the small servers' image is built once, however many start at once" 1 \
    "$(grep -c '^build go-networkfs-servers:' "$calls")"
# What each of these needs, as its Dockerfile's FROM or servers.sh says.
early="$(awk '
    /^pull-end / {have[$2] = 1; next}
    function need(what, image) {if (!(image in have)) print what " before " image}
    /^build go-networkfs-servers:/  {need("servers", "alpine:3.20.10")}
    /^build go-networkfs-mockapi:/  {need("mockapi", "fixture/mock-compiler:1")}
    /^run .*fixture\/s3:1/          {need("s3", "fixture/s3:1")}
    /^run .*fixture\/ftp:1/         {need("ftp", "fixture/ftp:1")}
' "$calls")"
check_equal "no server starts before its own images" "" "$early"
check_equal "every one of them was seen starting" 8 "$(grep -c '^run .*--name go-networkfs-' "$calls")"
check_equal "images are fetched in the order the servers are named" "alpine:3.20.10" \
    "$(awk '/^pull-start / {print $2; exit}' "$calls")"

# --- An image that cannot be fetched is named, with the servers it stops. ----
join_workers no-image || fails=$((fails + 1))
result_of no-image
check_equal "an image that cannot be fetched fails the command" 1 "$rc"
check_contains "the image is named" "alpine:3.20.10" "$err"
check_contains "both servers it stops are named" "failed to start: samba sftp" "$err"
check_equal "it is asked for three times at most, whatever number of servers need it" 3 "$(grep -c '^pull-start alpine:3.20.10$' "$state/calls")"
check_contains "a server that does not need it still comes up" "s3       127.0.0.1" "$out"

# --- The small servers' image does not build: each of them is named, no other. ---
NAMES="samba sftp s3" run_up SERVERS_UP_JOBS=8 FAKE_BUILD_FAIL=go-networkfs-servers:test
check_equal "an image that does not build fails the command" 1 "$rc"
check_contains "the servers it stops are named" "failed to start: samba sftp" "$err"
check_contains "one that does not need it comes up" "s3       127.0.0.1" "$out"

# --- A registry that closes the connection once is asked again (#159's run). ---
join_workers once || fails=$((fails + 1))
result_of once
check_equal "an image that fails once is fetched" 0 "$rc"
check_equal "with one more try" 2 "$(grep -c '^pull-start fixture/s3:1$' "$state/calls")"
check_contains "and the retry is said" "pulling 'fixture/s3:1' again" "$err"
check_equal "an image that came at once is asked for once" 1 "$(grep -c '^pull-start fixture/ftp:1$' "$state/calls")"

# --- A pull that was slow to fail is not repeated: the job has minutes. ---
join_workers slow-fail || fails=$((fails + 1))
result_of slow-fail
check_equal "a pull that was slow to fail fails" 1 "$rc"
check_equal "and is not repeated" 1 "$(grep -c '^pull-start fixture/s3:1$' "$state/calls")"

# --- The default set: all of them, checked ready, the slow starters first. ---
all_servers="$(sed -n 's/^ALL_SERVERS="\(.*\)"/\1/p' "$ROOT/scripts/servers.sh")"
check_equal "the default set is the eleven servers" \
    "ftp lighttpd lighttpd-sess lighttpd-sha256 mockapi s3 sabredav samba sftp squid webdav" \
    "$(printf '%s\n' $all_servers | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')"
unready=""
for name in $all_servers; do
    body="$(awk "/^up_${name//-/_}\\(\\) \\{/,/^\\}/" "$ROOT/scripts/servers.sh")"
    case "$body" in *wait_for_answer*) ;; *) unready="$unready $name" ;; esac
done
check_equal "every one of them waits until its server answers" "" "$unready"
check_equal "the slowest to start is fetched first and the quickest last" "sabredav s3" \
    "$(printf '%s\n' $all_servers | sed -n '1p;$p' | tr '\n' ' ' | sed 's/ $//')"

# --- A limit that could never start anything is refused. --------------------
run_up SERVERS_UP_JOBS=0
if [ "$rc" -ne 0 ] && [ ! -e "$sandbox/state/calls" ]; then ok
else fail "SERVERS_UP_JOBS=0 is refused before docker is used" "exit $rc: $err"; fi

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then
    printf '  FAIL  %s checks ran, %s expected — this file did not finish.\n' \
        "$checks" "$EXPECTED_CHECKS"
    exit 1
fi
[ "$fails" -eq 0 ] || { printf '  %s checks, %s failed\n' "$checks" "$fails"; exit 1; }
printf 'servers-up-concurrent: all checks passed\n'
