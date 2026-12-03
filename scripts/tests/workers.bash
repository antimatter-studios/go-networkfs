# shellcheck shell=bash
#
# workers.bash — work a guard runs side by side; sourced, not a guard itself.
#
# Every worker has a process group of its own, so stopping it stops whatever it started.
# A worker that does not end with 0 is a failure, whatever result it left behind.

worker_list=""   # NAME:PID of those started and not finished with

worker() { # NAME COMMAND...
    local name="$1"; shift
    set -m
    "$@" < /dev/null &
    set +m
    worker_list="$worker_list $name:$!"
}

# join_workers all, or NAME...: wait for them. Not 0 when any of them failed.
join_workers() {
    local entry name pid status bad=0 wanted=" $* " kept=""
    for entry in $worker_list; do
        name="${entry%:*}" pid="${entry##*:}"
        case "$wanted" in *" $name "*|" all ") ;; *) kept="$kept $entry"; continue ;; esac
        status=0
        wait "$pid" 2>/dev/null || status=$?
        if [ "$status" -ne 0 ]; then
            printf '  FAIL  the worker %s ended with %s\n' "$name" "$status"
            bad=1
        fi
        # What it left running is stopped with the rest at the end.
        if kill -0 -- "-$pid" 2>/dev/null; then kept="$kept $entry"; fi
    done
    worker_list="$kept"
    return "$bad"
}

# Nothing of a worker is left when this returns.
stop_workers() {
    local entry pid try
    for entry in $worker_list; do kill -TERM -- "-${entry##*:}" 2>/dev/null; done
    for entry in $worker_list; do
        pid="${entry##*:}"
        try=0
        while kill -0 -- "-$pid" 2>/dev/null && [ "$try" -lt 10 ]; do sleep 0.1; try=$((try + 1)); done
        kill -KILL -- "-$pid" 2>/dev/null
        wait "$pid" 2>/dev/null
        try=0
        while kill -0 -- "-$pid" 2>/dev/null && [ "$try" -lt 50 ]; do sleep 0.1; try=$((try + 1)); done
    done
    worker_list=""
}

# clean_up_with FUNCTION: run once, at the end or when interrupted. An interrupted guard
# ends by the signal, so that run-all.sh ends too.
clean_up_with() {
    worker_cleanup="$1"
    trap 'trap "" INT TERM; "$worker_cleanup"' EXIT
    trap 'worker_signal INT' INT
    trap 'worker_signal TERM' TERM
}
worker_signal() {
    trap '' INT TERM
    trap - EXIT
    "$worker_cleanup"
    trap - "$1"
    kill -s "$1" "$$"
}
