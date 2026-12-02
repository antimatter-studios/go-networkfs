#!/usr/bin/env bash
#
# listens.sh PID PORT — exit 0 when process PID itself holds the listening socket of TCP
# PORT. An answer on a port does not say who answered; this does.
set -uo pipefail
pid="$1" port="$2"

if [ -r "/proc/$pid/net/tcp" ]; then
    hex="$(printf '%04X' "$port")"
    # Listening (0A) on that port: the number of the socket, held by that process?
    for inode in $(awk -v p=":$hex" '$4 == "0A" && substr($2, length($2) - 4) == p { print $10 }' \
        "/proc/$pid/net/tcp" "/proc/$pid/net/tcp6" 2>/dev/null); do
        for fd in "/proc/$pid/fd"/*; do
            [ "$(readlink "$fd" 2>/dev/null)" = "socket:[$inode]" ] && exit 0
        done
    done
    exit 1
fi
[ -d /proc/self ] && exit 1 # Linux, and the process is gone

command -v lsof >/dev/null 2>&1 || { echo "listens.sh: lsof is needed here" >&2; exit 2; }
# macOS lets two processes hold one port, on different addresses: ours must be the only one.
[ "$(lsof -nP -t -iTCP:"$port" -sTCP:LISTEN 2>/dev/null | sort -u)" = "$pid" ]
