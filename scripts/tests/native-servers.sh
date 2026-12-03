#!/usr/bin/env bash
#
# native-servers.sh — a server that runs as a process is ready only when the one that
# answers is ours, and only ours is stopped. Two runs on one machine can pick the same
# ports, and then the other run's server answers.
#
# Stand-in programs, real ports: a listener that is not ours holds the port.
# shellcheck disable=SC2317  # the workers and the cleanup call these
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
EXPECTED_CHECKS=21
is() { # is DESCRIPTION EXPECTED ACTUAL
    if [ "$2" = "$3" ]; then echo ok >> "$sandbox/tally"; else echo fail >> "$sandbox/tally"; printf "  FAIL  %s\n        expected '%s', got '%s'\n" "$1" "$2" "$3"; fi
}
command -v python3 >/dev/null || { echo "  FAIL  python3 is required"; exit 1; }

sandbox="$(mktemp -d)"
export TMPDIR="$sandbox" # what an interrupted script leaves goes with it
touch "$sandbox/pids" "$sandbox/tally"
mine_to_end() { echo "$1" >> "$sandbox/pids"; }
# shellcheck source=scripts/tests/workers.bash disable=SC1091
. "$ROOT/scripts/tests/workers.bash"
# The workers first, for they start the rest; then the servers and the rivals by the
# files that hold their numbers, if the number is still that of a program from here.
cleanup() {
    local p try
    stop_workers
    while read -r p; do kill "$p" 2>/dev/null; done < "$sandbox/pids"
    for p in "$sandbox"/repo/build/*/pid "$sandbox"/repo/build/*/*.pid "$sandbox"/rival.*; do
        [ -s "$p" ] || continue
        p="$(cat "$p")"
        case "$(ps -ww -o command= -p "$p" 2>/dev/null)" in *"$sandbox/"*) ;; *) continue ;; esac
        kill "$p" 2>/dev/null
        try=0
        while kill -0 "$p" 2>/dev/null && [ "$try" -lt 50 ]; do sleep 0.1; try=$((try + 1)); done
    done
    rm -rf "$sandbox"
}
clean_up_with cleanup
mkdir -p "$sandbox/repo/scripts" "$sandbox/bin"
cp "$ROOT"/scripts/*.sh "$sandbox/repo/scripts/"

# A server: answers on $1 as HTTP 200; `other` is one that is not ours.
cat > "$sandbox/listen.py" <<'P'
import http.server, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers()
    def log_message(self, *a): pass
http.server.HTTPServer.allow_reuse_address = False
try:
    http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
except OSError as e:
    sys.exit(f"cannot listen: {e}")
P
# A free port of SERVER's own range, below the ports the system hands out: the two
# servers are checked at once and can never be given the same one.
free_port() { # SERVER
    python3 - "$1" <<'P'
import random, socket, sys
first = {"mockapi": 20000, "s3": 25000}[sys.argv[1]]
for port in random.sample(range(first, first + 5000), 200):
    with socket.socket() as s:
        try:
            s.bind(("127.0.0.1", port))
        except OSError:
            continue
        print(port)
        break
else:
    sys.exit("no free port in 200 tries")
P
}
wait_port() { for _ in $(seq 1 50); do (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && return; sleep 0.1; done; }
hold() { python3 "$sandbox/listen.py" "$1" & held=$!; disown; mine_to_end "$held"; wait_port "$1"; }

# A server's program, a real one as ours are: on a Mac a script's interpreter takes
# another name than the one it is run under. It can meet a rival that takes its port first.
command -v go >/dev/null || { echo "  FAIL  go is required"; exit 1; }
mkdir -p "$sandbox/server"
cat > "$sandbox/server/main.go" <<'G'
package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"time"
)

func main() {
	address := os.Getenv("MOCKAPI_ADDR")
	if address == "" {
		address = "127.0.0.1:" + os.Getenv("STUPID_PORT")
	}
	if file := os.Getenv("FAKE_RIVAL"); file != "" {
		_, port, _ := net.SplitHostPort(address)
		rival := exec.Command("python3", os.Getenv("FAKE_LISTEN"), port)
		if err := rival.Start(); err != nil {
			panic(err)
		}
		_ = os.WriteFile(file, []byte(strconv.Itoa(rival.Process.Pid)), 0o600)
		for i := 0; i < 50; i++ {
			if c, err := net.Dial("tcp", address); err == nil {
				_ = c.Close()
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(3 * time.Second)
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot listen:", err)
		os.Exit(1)
	}
	for {
		c, err := listener.Accept()
		if err != nil {
			os.Exit(1)
		}
		go func() {
			_, _ = bufio.NewReader(c).ReadString('\n')
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			_ = c.Close()
		}()
	}
}
G
(cd "$sandbox/server" && GO111MODULE=off GOFLAGS= CGO_ENABLED=0 go build -o "$sandbox/server/program" main.go) || { echo "  FAIL  the stand-in server does not build"; exit 1; }
export FAKE_LISTEN="$sandbox/listen.py"

# What `go build` makes here, and the S3 server's program with its own checksum.
cat > "$sandbox/bin/go" <<G
#!/usr/bin/env bash
while [ \$# -gt 0 ]; do [ "\$1" = -o ] && out="\$2"; shift; done
cp "$sandbox/server/program" "\$out"
G
chmod +x "$sandbox/bin/go"
mkdir -p "$sandbox/repo/build/sss3"
s3bin="$sandbox/repo/build/sss3/stupid-simple-s3-1.0.7"
cp "$sandbox/server/program" "$s3bin"
sum="$(if command -v sha256sum >/dev/null; then sha256sum "$s3bin"; else shasum -a 256 "$s3bin"; fi | cut -d' ' -f1)"
sed -i.bak -E "s/echo [0-9a-f]{64}/echo $sum/" "$sandbox/repo/scripts/sss3-server.sh"

servers() { (cd "$sandbox/repo" && env PATH="$sandbox/bin:$PATH" MOCK_PORT="$port" S3_PORT="$port" "${@:2}" bash scripts/servers.sh $1) > "$sandbox/said.$server" 2>&1; }
pidfile() { case "$1" in mockapi) echo "$sandbox/repo/build/mockapi-native/pid" ;; s3) echo "$sandbox/repo/build/sss3/sss3.pid" ;; esac; }
alive() { kill -0 "$1" 2>/dev/null && echo alive || echo gone; }

# The two servers share nothing here, so they are checked side by side.
native() { # SERVER
    local server="$1"
    port="$(free_port "$server")"
    servers "up $server-native"; is "$server: a free port comes up" 0 $?
    mine="$(cat "$(pidfile "$server")")"
    is "$server: and it runs" alive "$(alive "$mine")"
    servers "down $server-native"; sleep 0.5
    is "$server: and it is stopped" gone "$(alive "$mine")"

    port="$(free_port "$server")"; hold "$port"
    servers "up $server-native"; is "$server: a taken port is not ready" 1 "$(($? != 0))"
    is "$server: and the other run's server is left alone" alive "$(alive "$held")"

    # The port is taken after ours was started: ours dies, the other answers.
    port="$(free_port "$server")"
    servers "up $server-native" FAKE_RIVAL="$sandbox/rival.$server"; is "$server: a port taken meanwhile is not ready" 1 "$(($? != 0))"
    is "$server: the rival was there" alive "$(alive "$(cat "$sandbox/rival.$server")")"
    mine_to_end "$(cat "$sandbox/rival.$server")"

    # A saved number that now belongs to another process.
    mkdir -p "$(dirname "$(pidfile "$server")")"
    sleep 60 & other=$!; disown; mine_to_end "$other"
    echo "$other" > "$(pidfile "$server")"
    servers "down $server-native"
    is "$server: a process that is not ours is not stopped" alive "$(alive "$other")"
}
worker mockapi native mockapi
worker s3 native s3
join_workers all || echo fail >> "$sandbox/workers-failed"

# --- The shared image's builder dies halfway: the others do not wait for ever. ---
fn="$(sed -n '/^alpine_image() {/,/^}/p' "$ROOT/scripts/servers.sh")"
run_wait() { ( set -e; up_output="$sandbox/up"; ALPINE_IMAGE=x; build_image() { return 0; }; eval "$fn"; alpine_image ) > "$sandbox/said" 2>&1; }
mkdir -p "$sandbox/up/alpine"; sleep 0.1 & gone=$!; wait "$gone"; echo "$gone" > "$sandbox/up/alpine/builder"
started=$SECONDS; ( run_wait ) & w=$!; mine_to_end "$w"
for _ in $(seq 1 100); do kill -0 "$w" 2>/dev/null || break; sleep 0.1; done
is "a builder that died fails the ones that wait" gone "$(alive "$w")"
is "and says why" 1 "$(grep -c "ended without a result" "$sandbox/said")"; kill "$w" 2>/dev/null
rm -rf "$sandbox/up"; mkdir -p "$sandbox/up/alpine"; sleep 60 & slow=$!; disown; mine_to_end "$slow"; echo "$slow" > "$sandbox/up/alpine/builder"
( ALPINE_IMAGE_SECONDS=1; export ALPINE_IMAGE_SECONDS; run_wait ) & w=$!; mine_to_end "$w"
for _ in $(seq 1 100); do kill -0 "$w" 2>/dev/null || break; sleep 0.1; done
is "a build that never ends is given up" gone "$(alive "$w")"
rm -rf "$sandbox/up"; mkdir -p "$sandbox/up"; run_wait; is "a build that works is used" 0 $?
run_wait; is "and by the next server too" 0 $?

checks="$(wc -l < "$sandbox/tally" | tr -d ' ')"; fails="$(cat "$sandbox/tally" "$sandbox/workers-failed" 2>/dev/null | grep -c fail)"
if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then printf '  FAIL  %s checks ran, not %s\n' "$checks" "$EXPECTED_CHECKS"; fails=$((fails + 1)); fi
[ "$fails" -eq 0 ] && echo "native-servers: all checks passed"
exit $((fails > 0))
