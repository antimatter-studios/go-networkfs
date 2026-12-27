#!/usr/bin/env bash
#
# servers.sh — the test servers, as containers, with one lifecycle.
#
#   servers.sh up   [NAME...]   start them (default: all), a few at a time, wait
#                               until each is answering, and print one line per
#                               server in the order named
#   servers.sh down [NAME...]   remove them (default: all, and the network)
#   servers.sh status           what is running
#   servers.sh env              the environment a suite needs to reach them
#
#   NAME is one of: samba s3 ftp sftp webdav sabredav lighttpd lighttpd-sess lighttpd-sha256 squid mockapi — or s3-native, the S3
#   server run as a plain binary with no Docker at all (see below).
#
# ONE SERVER HAS TWO SHAPES. stupid-simple-s3 ships as a single static binary
# as well as an image, so the S3 tests can run with no daemon: `s3-native`
# fetches the pinned binary (scripts/sss3-server.sh) and runs it, and that is
# what `chore test:s3` uses. `s3` is the same server as a container, which is
# what `chore test` needs — there every server sits on one network and the
# runner reaches it by name. Same version, pinned both ways. It is a separate
# NAME rather than a hidden environment switch so that `chore servers:up --
# s3-native` is a thing a developer can ask for and read back.
#
# WHY EVERY DRIVER THAT CAN HAVE A SERVER GETS ONE. Without a server a driver's
# integration tests are skipped and its C harness only ever reaches the failure
# paths, so the coverage number reports the unit tests alone and a broken mount
# path looks exactly like a working one. Nothing here is installed on the
# machine: it is Docker or it is nothing.
#
# WHY THE ADDRESSES ARE VARIABLES. On a developer machine the servers are
# reached on localhost through published ports. Inside the containerised runner
# they are reached by container name on a shared Docker network, on the
# INTERNAL port. Same servers, two addresses, so every address is a variable
# with a host-shaped default and the runner overrides it (scripts/docker-suite.sh).
#
# QUIET. `docker build` is the loud part, so it is built with -q and its output
# kept for --verbose (OUTPUT_BUDGET_VERBOSE=1 — it was FLTH_VERBOSE until the
# wrapper moved to rust-fs-core; see ../rust-fs-core/scripts/tier.sh). Container ids go
# nowhere: a line naming the server and where it is listening is the useful
# verdict.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

# shellcheck source=scripts/quiet-docker-build.sh
. "$REPO/scripts/quiet-docker-build.sh"

# `all` means these eleven: the containers, on one network, which is what the
# runner container needs. s3-native is not in it — it is the same server twice.
#
# The slowest to start come first. Images are fetched in this order, one at a
# time, and a server starts when its own are there, so the slow ones start while
# the rest are still being fetched. On the vps runners (jobs 143273613640 and
# 143280758402) sabredav took 37s and 46s to start, s3 1s and 2s. mockapi is late
# because it needs the largest image and starts in about 20s.
ALL_SERVERS="sabredav samba sftp lighttpd lighttpd-sess lighttpd-sha256 squid webdav mockapi ftp s3"
KNOWN_SERVERS="$ALL_SERVERS s3-native mockapi-native"

# Every address, port, credential and image: scripts/test-env.sh, which the
# suite and the C harness read too, so a port cannot be 4445 here and 445
# there.
# shellcheck source=scripts/test-env.sh disable=SC1091
. "$REPO/scripts/test-env.sh"

VERBOSE="${OUTPUT_BUDGET_VERBOSE:-0}"

# How many servers are brought up at once. A limit rather than all of them,
# because every server's readiness wait starts its clock while the others are
# still building on the same machine.
SERVERS_UP_JOBS="${SERVERS_UP_JOBS:-4}"

# When each image pull and server starts and ends, for a caller that may be
# killed before `up` prints anything. A file of its own, so a tier's budgeted
# output does not change; unset, it goes nowhere.
progress() {
    [ -n "${SERVERS_PROGRESS_LOG:-}" ] || return 0
    mkdir -p "$(dirname "$SERVERS_PROGRESS_LOG")"
    printf '%s %s\n' "$(date -u +%H:%M:%SZ)" "$*" >> "$SERVERS_PROGRESS_LOG"
}

# down_step NAME COMMAND...: one step of `down`, with its start and its seconds in
# SERVERS_DOWN_LOG. The start is written first, so a stop that is killed leaves the
# step it was in. Unset, or a file that cannot be written, changes nothing else.
down_step() {
    local name="$1" started=$SECONDS; shift
    down_record "$name: start"
    "$@"
    down_record "$name: $((SECONDS - started))s"
}
down_record() {
    [ -n "${SERVERS_DOWN_LOG:-}" ] || return 0
    { printf '%s %s\n' "$(date -u +%H:%M:%SZ)" "$*" >> "$SERVERS_DOWN_LOG"; } 2>/dev/null || true
}

die() { echo "servers.sh: $*" >&2; exit 1; }

# need_docker [SECONDS]: Docker answers, or the run ends with Docker's own error. It is
# asked again for SECONDS: the daemon of a runner can be late.
need_docker() {
    command -v docker >/dev/null 2>&1 \
        || die "docker is not installed — these test servers are containers. 'chore test:s3' (s3-native) is the one that runs without it."
    local wait="${1:-0}" limit said asker status
    limit=$((SECONDS + (wait > 0 ? wait : 10))) # one that hangs is given up too
    said="$(mktemp)"
    while :; do
        docker info >/dev/null 2>"$said" &
        asker=$!
        while kill -0 "$asker" 2>/dev/null && [ "$SECONDS" -lt "$limit" ]; do sleep 0.1; done
        # A client can ignore the signal to stop, and the wait below would not end.
        kill "$asker" 2>/dev/null || true
        for _ in $(seq 1 20); do kill -0 "$asker" 2>/dev/null || break; sleep 0.1; done
        kill -9 "$asker" 2>/dev/null || true
        status=0
        wait "$asker" 2>/dev/null || status=$?
        if [ "$status" = 0 ]; then rm -f "$said" "$said.last"; return 0; fi
        # A try cut short says nothing: the error of the one before it is kept.
        if [ -s "$said" ]; then cp "$said" "$said.last"; fi
        if [ "$wait" = 0 ] || [ "$SECONDS" -ge "$limit" ]; then break; fi
        sleep 1
    done
    if [ -s "$said.last" ]; then tail -n 5 "$said.last" >&2; fi
    rm -f "$said" "$said.last"
    if [ "$wait" = 0 ]; then die "docker is installed but not running."; fi
    die "docker is installed but did not answer in $wait s."
}

# Only if something asked for actually is a container. Asking for s3-native
# alone must work on a machine with no Docker at all — that is the whole point
# of it.
wants_docker() {
    local name
    for name in "$@"; do
        case "$name" in *-native) ;; *) return 0 ;; esac
    done
    return 1
}

# Built quietly. -q prints the image id and nothing else; --verbose builds the
# ordinary loud way, because a failing image build is exactly when the layers
# matter.
build_image() {   # $1 = tag, rest = docker build arguments
    local tag="$1"; shift
    if [ "$VERBOSE" = 1 ]; then
        docker build -t "$tag" "$@"
    else
        quiet_docker_build -t "$tag" "$@"
    fi
}

# The one image of the seven small servers, built once however many of them start at once:
# the first to take the directory builds, the rest wait for its verdict.
alpine_image() {
    local dir="${up_output:?}/alpine" status
    if mkdir "$dir" 2>/dev/null; then
        # This shell's number ($$ is the whole script's), for the ones that wait.
        sh -c 'echo $PPID' > "$dir/builder.new" && mv "$dir/builder.new" "$dir/builder"
        status=0
        build_image "$ALPINE_IMAGE" -f .github/docker/alpine/Dockerfile . || status=$?
        echo "$status" > "$dir/new" && mv "$dir/new" "$dir/status"
        return "$status"
    fi
    local limit=$((SECONDS + ${ALPINE_IMAGE_SECONDS:-400})) builder
    while [ ! -f "$dir/status" ]; do
        builder="$(cat "$dir/builder" 2>/dev/null || true)"
        # It may have ended well between the two looks, so look once more.
        if [ -n "$builder" ] && ! kill -0 "$builder" 2>/dev/null && [ ! -f "$dir/status" ]; then
            echo "servers.sh: the build of the small servers' image ended without a result" >&2
            return 1
        fi
        if [ "$SECONDS" -ge "$limit" ]; then
            echo "servers.sh: the image of the small servers was not built in time" >&2
            return 1
        fi
        sleep 0.2
    done
    status="$(cat "$dir/status")"
    [ "$status" = 0 ] || echo "servers.sh: the image of the small servers was not built" >&2
    return "$status"
}

# Pull quietly, so `docker run` has nothing to say about layers.
#
# `docker run` pulls a missing image and prints a progress line per layer as it
# goes: 150 lines for the four pulled servers on a cold machine, which was most
# of what the `docker` tier printed and none of it worth reading. -q prints the
# digest and nothing else, and it only runs at all when the image is not
# already local. --verbose pulls the loud way.
ensure_image() {   # $1 = image reference
    docker image inspect "$1" >/dev/null 2>&1 && return 0
    local try=1 started=$SECONDS
    # A registry can close a connection before it answers (job 143668468311:
    # `Get "https://ghcr.io/v2/": EOF`). Two more tries, and none once the pulls of
    # this image have taken PULL_RETRY_WITHIN seconds: the job has minutes.
    until pull_image "$1"; do
        [ "$try" -lt 3 ] && [ $((SECONDS - started)) -lt "${PULL_RETRY_WITHIN:-60}" ] || return 1
        echo "servers.sh: pulling '$1' again in $((try * 2))s (try $((try + 1)) of 3)" >&2
        sleep "$((try * 2))"
        try=$((try + 1))
    done
}

pull_image() {   # $1 = image reference
    if [ "$VERBOSE" = 1 ]; then
        docker pull "$1"
    else
        docker pull -q "$1" >/dev/null
    fi
}

# The server Dockerfiles use literal FROM references and optional stage names.
server_images() {   # $@ = server names
    local name
    for name in "$@"; do
        case "$name" in
            s3) printf '%s\n' "$S3_IMAGE"; continue ;;
            ftp) printf '%s\n' "$FTP_IMAGE"; continue ;;
            *-native) continue ;;
            samba|sftp|lighttpd|lighttpd-sess|lighttpd-sha256|squid|sabredav)
                sed -n 's/^FROM //p' .github/docker/alpine/Dockerfile; continue ;;
            mockapi) [ "$MOCK_COMPILER" = host ] || printf '%s\n' "$MOCK_BUILD_IMAGE" ;;
        esac
        awk '
            toupper($1) == "FROM" {
                image = tolower($2)
                if (image != "scratch" && !(image in stages)) print $2
                if (toupper($3) == "AS") stages[tolower($4)] = 1
            }
        ' ".github/docker/$name/Dockerfile" || return
    done
}

# Parallel pulls on the Podman sidecar can fail while unpacking layers (#129).
# Finish pulling run images and build bases before opening the worker pool.
# Fetch one server's images, one at a time. An image is asked for once, however
# many servers need it and whether or not it could be fetched.
fetched=" "
unfetched=" "
fetch_images_of() {   # $1 = server name
    local images image
    images="$(server_images "$1")" || { echo "servers.sh: could not list the images of $1" >&2; return 1; }
    while IFS= read -r image; do
        [ -n "$image" ] || continue
        case "$unfetched" in *" $image "*) return 1 ;; esac
        case "$fetched" in *" $image "*) continue ;; esac
        progress "image $image: start"
        if ! ensure_image "$image"; then
            progress "image $image: failed"
            unfetched="$unfetched$image "
            echo "servers.sh: failed to pull image '$image'" >&2
            return 1
        fi
        fetched="$fetched$image "
        progress "image $image: ready"
    done <<< "$images"
}

# Wait for a container's published port, or dump the container's logs and fail.
# A server that is up but not yet listening fails the first test rather than
# the whole suite, which reads as a driver bug; this is what stops that.
#
# BASH'S /dev/tcp, NOT nc. The Makefile used `nc -z`, and a machine without
# netcat — this one, and a bare Debian — got a forty-second wait and
# "did not answer on port 4445", which names the server for the absence of a
# tool. /dev/tcp is the shell's own and needs nothing installed.
# IT ALSO WATCHES THE CONTAINER, because the published port is not evidence
# that anything is alive: `docker run -p` starts a proxy on the host that
# accepts connections whether or not the process inside is still there, so a
# container that exited on startup passes a port check. Measured on arm64,
# where two of these images are amd64-only: both exited with "exec format
# error" and both were reported ready, and the truth arrived a minute later as
# a C harness failing to mount.
#
# AND IT ASKS FOR AN ANSWER, for the same reason: an open port is Docker's, and
# the server may still be starting. Samba was called ready 3s and 4s before smbd
# ran, and the suite's first connections were reset. So each server is spoken to
# in its own protocol, within the same time the port had.
SERVERS_READY_SECONDS="${SERVERS_READY_SECONDS:-40}"

wait_for_answer() {   # $1 = container, $2 = published port, $3 = smb, ssh, ftp or http
    local container="$1" port="$2" kind="$3" deadline=$((SECONDS + SERVERS_READY_SECONDS))
    while :; do
        if [ "$(docker inspect -f '{{.State.Running}}' "$container" 2>/dev/null)" != true ]; then
            echo "servers.sh: $container exited before it answered on port $port" >&2
            docker logs "$container" >&2 || true
            return 1
        fi
        if (answers "$port" "$kind") 2>/dev/null; then return 0; fi
        [ "$SECONDS" -lt "$deadline" ] || break
        sleep 1
    done
    echo "servers.sh: $container did not answer on port $port within ${SERVERS_READY_SECONDS}s" >&2
    docker logs "$container" >&2 || true
    return 1
}

# Whether the server on port speaks kind. Run in a subshell: a connection reset
# while it is being written to ends the shell that writes.
answers() {   # $1 = published port, $2 = kind
    local line=""
    exec 3<>"/dev/tcp/127.0.0.1/$1" || return 1
    case "$2" in
        ssh) IFS= read -r -t 2 line <&3 || true; [ "${line#SSH-}" != "$line" ] ;;
        ftp) IFS= read -r -t 2 line <&3 || true; [ "${line#220}" != "$line" ] ;;
        http)
            printf 'GET / HTTP/1.0\r\nHost: localhost\r\n\r\n' >&3
            IFS= read -r -t 2 line <&3 || true; [ "${line#HTTP/}" != "$line" ] ;;
        smb)
            # An SMB2 negotiate request offering 2.1 and 3.0.2.
            printf '\0\0\0\150\376SMB\100\0\0\0\0\0\0\0\0\0\1\0\0\0\0\0\0\0\0\0' >&3
            printf '\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0' >&3
            printf '\44\0\2\0\1\0\0\0\0\0\0\0\1\2\3\4\5\6\7\10\11\12\13\14\15\16\17\20' >&3
            printf '\0\0\0\0\0\0\0\0\20\2\2\3' >&3
            # bash cannot hold a NUL, so read between them: the reply is a
            # length, then 0xfe "SMB".
            local n
            for n in 1 2 3 4 5; do
                IFS= LC_ALL=C read -r -t 2 -d '' -n 64 line <&3 || return 1
                case "$line" in *SMB*) return 0 ;; esac
            done
            return 1 ;;
        *) return 1 ;;
    esac
}

# Wait for a container to answer on HTTP, or dump its logs and fail.
#
# wait_for_answer is not enough on its own: `docker run -p` starts a proxy on the
# host that accepts connections whether or not anything inside the container is
# still alive, so a server that exited on startup still passes it. sss3 exiting
# 1 on an unwritable storage path looked ready and surfaced ninety seconds
# later as the C harness failing to mount.
wait_for_health() {   # $1 = container, $2 = published port
    local container="$1" port="$2"
    for _ in $(seq 1 "$SERVERS_READY_SECONDS"); do
        if curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2>/dev/null; then return 0; fi
        sleep 1
    done
    echo "servers.sh: $container did not answer /healthz on port $port within ${SERVERS_READY_SECONDS}s" >&2
    docker logs "$container" >&2 || true
    return 1
}

rm_container() { docker rm -f "$1" >/dev/null 2>&1 || true; }

network_up() {
    docker network inspect "$TEST_NETWORK" >/dev/null 2>&1 \
        || docker network create "$TEST_NETWORK" >/dev/null
}

up_samba() {
    alpine_image
    rm_container "$SMB_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias samba \
        --name "$SMB_CONTAINER" -p "$SMB_PORT:445" --entrypoint /servers/samba/entrypoint.sh -e SMB_USER="$SMB_USER" -e SMB_PASSWORD="$SMB_PASS" "$ALPINE_IMAGE" >/dev/null
    wait_for_answer "$SMB_CONTAINER" "$SMB_PORT" smb
    echo "  samba    127.0.0.1:$SMB_PORT (share tmp, user smbuser)"
}

# sss3 listens on 5553 and creates STUPID_BUCKET_NAME at startup, so the bucket
# exists before anything connects. The Go tests make their own bucket through
# the API; the C harness has no way to, which is what the pre-creation is for.
up_s3() {
    rm_container "$S3_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias sss3 \
        --name "$S3_CONTAINER" -p "$S3_PORT:5553" \
        -e STUPID_PORT=5553 \
        -e STUPID_STORAGE_PATH="$S3_DATA" -e STUPID_MULTIPART_PATH="$S3_TMP" \
        -e STUPID_RW_ACCESS_KEY="$S3_KEY" -e STUPID_RW_SECRET_KEY="$S3_SECRET" \
        -e STUPID_BUCKET_NAME="$S3_BUCKET" -e STUPID_LOG_LEVEL=warn \
        "$S3_IMAGE" >/dev/null
    wait_for_answer "$S3_CONTAINER" "$S3_PORT" http
    wait_for_health "$S3_CONTAINER" "$S3_PORT"
    echo "  s3       127.0.0.1:$S3_PORT (sss3 $S3_VERSION, bucket $S3_BUCKET)"
}

# The same server, no Docker: the pinned release binary, checksummed before it
# is executed, run from build/sss3.
up_s3_native() {
    S3_PORT="$S3_PORT" S3_BUCKET="$S3_BUCKET" S3_KEY="$S3_KEY" S3_SECRET="$S3_SECRET" \
        SSS3_VERSION="$S3_VERSION" scripts/sss3-server.sh up
}

down_s3_native() { scripts/sss3-server.sh down; }

up_ftp() {
    rm_container "$FTP_CONTAINER"
    # Passive mode hands the client a second port to connect back on, so the
    # range has to be published as well as the control port.
    #
    # AND THE SERVER HAS TO BE TOLD THE SAME RANGE. vsftpd reads its passive
    # ports from /etc/vsftpd.conf, which the image ships with 40000-40009 in
    # it, and no environment variable moves them. Publishing a different range
    # on its own would leave the server advertising ports nothing forwards,
    # and the failure would arrive as an FTP transfer that hangs rather than
    # as a configuration mistake. The image's entrypoint ends in `exec "$@"`
    # and its command is the daemon, so the daemon's own -o flags are the way
    # in — one range, named once, in scripts/test-env.sh.
    #
    # /etc/vsftpd.conf IS NAMED EXPLICITLY, AND THAT IS NOT DECORATION.
    # vsftpd processes its arguments left to right and falls back to reading
    # /etc/vsftpd.conf only when no config file was named — AFTER the -o
    # options, which the file then overrides. Measured: with the flags alone
    # the server still answered PASV with 40009, 40007, 40003. Naming the file
    # first puts the -o options last, and it answers 30000, 30003, 30006.
    #
    # --init AND OUR OWN ENTRYPOINT, OR THE SERVER DIES AFTER A FEW CLIENTS.
    # Issue #27: the container exited 139 (SIGSEGV) after a first session, so
    # the second test against it found nothing listening. vsftpd's standalone
    # listener reaps children in a SIGCHLD handler that assumes every pid it
    # reaps is a session it forked: it looks the pid up and passes the result,
    # unchecked, to drop_ip_count(), which dereferences it (standalone.c,
    # handle_sigchld, 3.0.5). Any other child is a NULL dereference. The
    # image's arrangement hands it two kinds of other child:
    #
    #   - as the container's PID 1 it inherits every orphan. A session's two
    #     processes can exit in either order; when the privileged one goes
    #     first its partner is reparented to the listener. Measured: 100 logins
    #     dropped without QUIT killed it in five runs of six.
    #   - the image entrypoint backgrounds two `tail -f | tee` pipelines and
    #     then execs vsftpd, so those four processes are the listener's
    #     children too. Measured: killing one kills the server, exit 139.
    #
    # --init puts docker's init at PID 1 to take the orphans, and replacing the
    # entrypoint with the lines of it that matter (make the user, set its
    # password) means there are no log pipelines to inherit. The log is still
    # followed onto stdout, so `docker logs` — which #13's liveness check
    # prints on a failure — has it, but from a subshell that exits at once:
    # the `tail` is orphaned to docker's init, never a child of vsftpd.
    # (Pointing vsftpd's own log at /dev/stdout does not work: a session
    # refuses to start with "500 OOPS: failed to open xferlog log file".)
    docker run -d --init --network "$TEST_NETWORK" --network-alias ftp \
        --name "$FTP_CONTAINER" \
        -p "$FTP_PORT:21" -p "$FTP_PASV_LO-$FTP_PASV_HI:$FTP_PASV_LO-$FTP_PASV_HI" \
        -e FTP_USER="$FTP_USER" -e FTP_PASS="$FTP_PASS" \
        --entrypoint /bin/sh \
        "$FTP_IMAGE" -c '
            set -e
            adduser -D -h "/home/$FTP_USER" -s /bin/false "$FTP_USER"
            echo "$FTP_USER:$FTP_PASS" | chpasswd
            touch /var/log/vsftpd.log
            (tail -n0 -F /var/log/vsftpd.log &)
            exec "$@"' ftp-entrypoint \
        /usr/sbin/vsftpd /etc/vsftpd.conf \
        -opasv_min_port="$FTP_PASV_LO" -opasv_max_port="$FTP_PASV_HI" >/dev/null
    wait_for_answer "$FTP_CONTAINER" "$FTP_PORT" ftp
    echo "  ftp      127.0.0.1:$FTP_PORT (user $FTP_USER)"
}

# BUILT FROM SOURCE, like samba and mockapi. The image this replaced was
# published for amd64 only, so on arm64 it exited with "exec format error"
# before answering and took the whole servers chain with it (#16, #20).
up_sftp() {
    alpine_image
    rm_container "$SFTP_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias sftp \
        --name "$SFTP_CONTAINER" -p "$SFTP_PORT:22" \
        -e SFTP_USER="$SFTP_USER" -e SFTP_PASSWORD="$SFTP_PASS" \
        -e SFTP_ROOT=/upload \
        --entrypoint /servers/sftp/entrypoint.sh "$ALPINE_IMAGE" >/dev/null
    wait_for_answer "$SFTP_CONTAINER" "$SFTP_PORT" ssh
    echo "  sftp     127.0.0.1:$SFTP_PORT (user $SFTP_USER, root /upload)"
}

# Also built here: Apache httpd's mod_dav from .github/docker/webdav, on a
# pinned multi-arch base. It replaced test/webdavd, which itself replaced an
# amd64-only image (#16, #20), because the driver's conditional mutations need
# a server that evaluates entity tags in an If header (#70).
up_webdav() {
    build_image "$DAV_IMAGE" -f .github/docker/webdav/Dockerfile .
    rm_container "$DAV_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias webdav \
        --name "$DAV_CONTAINER" -p "$DAV_PORT:80" -p "$DAV_DIGEST_PORT:81" \
        -e WEBDAVD_USER="$DAV_USER" -e WEBDAVD_PASS="$DAV_PASS" \
        "$DAV_IMAGE" >/dev/null
    wait_for_answer "$DAV_CONTAINER" "$DAV_PORT" http
    wait_for_answer "$DAV_CONTAINER" "$DAV_DIGEST_PORT" http
    echo "  webdav   127.0.0.1:$DAV_PORT (user $DAV_USER), digest auth on 127.0.0.1:$DAV_DIGEST_PORT"
}

# The second WebDAV server, sabre/dav, built from .github/docker/sabredav with
# the same account. Apache answers a MOVE into a missing parent 500, so the
# driver's 409 path needed a server that answers it as RFC 4918 asks (#91);
# the webdav integration tests run against both.
up_sabredav() {
    alpine_image
    rm_container "$DAV_SABRE_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias sabredav \
        --name "$DAV_SABRE_CONTAINER" -p "$DAV_SABRE_PORT:8080" \
        -e WEBDAVD_USER="$DAV_USER" -e WEBDAVD_PASS="$DAV_PASS" \
        --entrypoint php83 --user www-data -w /opt/sabredav -e PHP_CLI_SERVER_WORKERS=4 "$ALPINE_IMAGE" -S 0.0.0.0:8080 -t /opt/sabredav/public /opt/sabredav/server.php >/dev/null
    wait_for_answer "$DAV_SABRE_CONTAINER" "$DAV_SABRE_PORT" http
    echo "  sabredav 127.0.0.1:$DAV_SABRE_PORT (user $DAV_USER)"
}

# The third WebDAV server, lighttpd's mod_webdav, built from
# .github/docker/lighttpd with the same account. Apache was the only server
# that reports a collection's entity tag, so conditional operations on a
# directory had one oracle (#102); the webdav integration tests run against
# all three.
up_lighttpd() {
    alpine_image
    rm_container "$DAV_LIGHTTPD_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias lighttpd \
        --name "$DAV_LIGHTTPD_CONTAINER" -p "$DAV_LIGHTTPD_PORT:80" \
        -e WEBDAVD_USER="$DAV_USER" -e WEBDAVD_PASS="$DAV_PASS" \
        --entrypoint /servers/lighttpd/entrypoint.sh "$ALPINE_IMAGE" >/dev/null
    wait_for_answer "$DAV_LIGHTTPD_CONTAINER" "$DAV_LIGHTTPD_PORT" http
    echo "  lighttpd 127.0.0.1:$DAV_LIGHTTPD_PORT (user $DAV_USER)"
}

# lighttpd again, built from .github/docker/lighttpd-sess with the same
# account behind HTTP Digest auth offering algorithm=MD5-sess. Apache will not
# offer MD5-sess, so the driver's MD5-sess answers needed a server of their own
# to check them (#100).
up_lighttpd_sess() {
    alpine_image
    rm_container "$DAV_LIGHTTPD_SESS_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias lighttpd-sess \
        --name "$DAV_LIGHTTPD_SESS_CONTAINER" -p "$DAV_LIGHTTPD_SESS_PORT:8080" \
        -e WEBDAVD_USER="$DAV_USER" -e WEBDAVD_PASS="$DAV_PASS" \
        --entrypoint /servers/lighttpd-sess/entrypoint.sh --user lighttpd "$ALPINE_IMAGE" >/dev/null
    wait_for_answer "$DAV_LIGHTTPD_SESS_CONTAINER" "$DAV_LIGHTTPD_SESS_PORT" http
    echo "  lighttpd-sess 127.0.0.1:$DAV_LIGHTTPD_SESS_PORT (user $DAV_USER, digest MD5-sess)"
}

# lighttpd once more, built from .github/docker/lighttpd-sha256 with the same
# account behind HTTP Digest auth offering algorithm=SHA-256, on one listener
# alone and on the other before MD5. Apache offers MD5 alone, so the driver's
# SHA-256 answers needed a server of their own to check them (#108).
up_lighttpd_sha256() {
    alpine_image
    rm_container "$DAV_LIGHTTPD_SHA256_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias lighttpd-sha256 \
        --name "$DAV_LIGHTTPD_SHA256_CONTAINER" \
        -p "$DAV_LIGHTTPD_SHA256_PORT:8080" -p "$DAV_LIGHTTPD_SHA256_MD5_PORT:8081" \
        -e WEBDAVD_USER="$DAV_USER" -e WEBDAVD_PASS="$DAV_PASS" \
        --entrypoint /servers/lighttpd-sha256/entrypoint.sh --user lighttpd "$ALPINE_IMAGE" >/dev/null
    wait_for_answer "$DAV_LIGHTTPD_SHA256_CONTAINER" "$DAV_LIGHTTPD_SHA256_PORT" http
    wait_for_answer "$DAV_LIGHTTPD_SHA256_CONTAINER" "$DAV_LIGHTTPD_SHA256_MD5_PORT" http
    echo "  lighttpd-sha256 127.0.0.1:$DAV_LIGHTTPD_SHA256_PORT (user $DAV_USER, digest SHA-256)," \
         "127.0.0.1:$DAV_LIGHTTPD_SHA256_MD5_PORT (digest SHA-256 then MD5)"
}

# Squid, a forward HTTP proxy, built from .github/docker/squid. The Digest
# tests reach the webdav and lighttpd-sess servers through it, by their names
# on the test network, to show a Digest answer survives a proxy that rewrites
# the request line (#110).
up_squid() {
    alpine_image
    rm_container "$PROXY_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias squid \
        --name "$PROXY_CONTAINER" -p "$PROXY_PORT:3128" --entrypoint squid --user squid "$ALPINE_IMAGE" -N -f /etc/squid/squid.conf >/dev/null
    wait_for_answer "$PROXY_CONTAINER" "$PROXY_PORT" http
    echo "  squid    127.0.0.1:$PROXY_PORT (forward proxy onto $TEST_NETWORK)"
}

# Compile the mock server into directory $1, against the shared Go build cache.
#
# NOT IN THE DOCKERFILE: a build stage cannot reach that cache, so every fresh
# runner compiled the standard library again, and this was the slowest step of
# `servers.sh up`. The binary leaves on stdout rather than through a mount, so
# it belongs to the caller and the daemon needs no view of the directory.
compile_mockapi() {   # $1 = output directory
    # Every step returns its own failure: the caller tests this function, and
    # that switches `set -e` off inside it.
    # With this host's Go there is no 1.2 GB compiler image to fetch for it.
    if [ "$MOCK_COMPILER" = host ]; then
        GOFLAGS=-buildvcs=false CGO_ENABLED=0 GOOS=linux "${GO:-go}" build -o "$1/mockapi" ./test/mockapi
        return
    fi
    case "$GO_BUILD_CACHE" in /*) mkdir -p "$GO_BUILD_CACHE" || return ;; esac
    docker run --rm -v "$REPO":/src:ro -v "$GO_BUILD_CACHE":/go/build-cache \
        -e GOCACHE=/go/build-cache -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
        -w /src "$MOCK_BUILD_IMAGE" \
        sh -c 'go build -o /tmp/mockapi ./test/mockapi && cat /tmp/mockapi' \
        > "$1/mockapi" || return
    chmod 0755 "$1/mockapi"
}

# The same mock server as a plain process, from this machine's own Go: no image to build,
# and no container, each of which makes podman force the disk to save dozens of times.
up_mockapi_native() {
    local dir="$REPO/build/mockapi-native"
    down_mockapi_native
    (exec 3<>"/dev/tcp/127.0.0.1/$MOCK_PORT") 2>/dev/null && die "mockapi: port $MOCK_PORT is taken by another process"
    mkdir -p "$dir"
    GOFLAGS=-buildvcs=false CGO_ENABLED=0 "${GO:-go}" build -o "$dir/mockapi" ./test/mockapi
    MOCKAPI_ADDR="127.0.0.1:$MOCK_PORT" "$dir/mockapi" >"$dir/log" 2>&1 &
    echo $! > "$dir/pid"
    for _ in $(seq 1 100); do
        # Who answers is asked of the system: another process can have the port.
        if "$REPO/scripts/listens.sh" "$(cat "$dir/pid")" "$MOCK_PORT"; then
            echo "  mockapi  127.0.0.1:$MOCK_PORT (dropbox, gdrive, onedrive; a process)"
            return 0
        fi
        kill -0 "$(cat "$dir/pid")" 2>/dev/null || break
        sleep 0.1
    done
    cat "$dir/log" >&2
    die "mockapi did not answer on port $MOCK_PORT"
}
down_mockapi_native() {
    local dir="$REPO/build/mockapi-native" pid
    [ -f "$dir/pid" ] || return 0
    pid="$(cat "$dir/pid")"
    # Only the process started from that folder: a pid can belong to another by now.
    case "$(ps -ww -o command= -p "$pid" 2>/dev/null)" in
        "$dir/mockapi"*)
            kill "$pid" 2>/dev/null || true
            # Until it has let go of its port.
            for _ in $(seq 1 50); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done ;;
    esac
    mv "$dir/pid" "$dir/pid.old"
}

# The stand-in for Dropbox, Google Drive and OneDrive. Built from source in
# this repository rather than pulled, so it cannot drift from the drivers.
up_mockapi() {
    local context status=0
    context="$(mktemp -d)"
    { compile_mockapi "$context" \
        && build_image "$MOCK_IMAGE" -f .github/docker/mockapi/Dockerfile "$context"; } || status=$?
    rm -rf "$context"
    [ "$status" -eq 0 ] || return "$status"
    rm_container "$MOCK_CONTAINER"
    docker run -d --network "$TEST_NETWORK" --network-alias mockapi \
        --name "$MOCK_CONTAINER" -p "$MOCK_PORT:8081" "$MOCK_IMAGE" >/dev/null
    wait_for_answer "$MOCK_CONTAINER" "$MOCK_PORT" http
    echo "  mockapi  127.0.0.1:$MOCK_PORT (dropbox, gdrive, onedrive)"
}


container_of() {
    case "$1" in
        samba)   echo "$SMB_CONTAINER" ;;
        s3)      echo "$S3_CONTAINER" ;;
        ftp)     echo "$FTP_CONTAINER" ;;
        sftp)    echo "$SFTP_CONTAINER" ;;
        webdav)  echo "$DAV_CONTAINER" ;;
        sabredav) echo "$DAV_SABRE_CONTAINER" ;;
        lighttpd) echo "$DAV_LIGHTTPD_CONTAINER" ;;
        lighttpd-sess) echo "$DAV_LIGHTTPD_SESS_CONTAINER" ;;
        lighttpd-sha256) echo "$DAV_LIGHTTPD_SHA256_CONTAINER" ;;
        squid)   echo "$PROXY_CONTAINER" ;;
        mockapi) echo "$MOCK_CONTAINER" ;;
        *)       die "unknown server '$1' (known: $KNOWN_SERVERS)" ;;
    esac
}

check_names() {
    local name known
    for name in "$@"; do
        known=0
        for k in $KNOWN_SERVERS; do [ "$name" = "$k" ] && known=1; done
        [ "$known" = 1 ] || die "unknown server '$name' (known: $KNOWN_SERVERS)"
    done
}

# Bring the named servers up side by side.
#
# ONE AT A TIME THIS TOOK 162s AND 185s of a five-minute CI job on a self-hosted
# runner, and the suite was cancelled while passing. The servers share nothing
# but the network, which exists before this is called: each has its own image,
# container and port.
#
# EACH SERVER'S OUTPUT IS HELD BACK and printed in the order named, so the report
# reads the same however the servers happen to finish, and two servers' failures
# cannot interleave. Every server is waited for and every failure reported; any
# one of them fails the command.
#
# POLLED, NOT `wait -n`: macOS ships bash 3.2, which does not have it.
up_output=""
up_servers() {   # $@ = server names
    local name pid status failed="" unstarted=""
    up_output="$(mktemp -d)"
    trap 'rm -rf "$up_output"' EXIT
    # Without this an interrupted run leaves servers starting after the caller's
    # teardown has already removed them.
    # shellcheck disable=SC2046  # one word per job is the point
    trap 'kill $(jobs -p) 2>/dev/null || true; exit 1' INT TERM

    : > "$up_output/pids"
    for name in "$@"; do
        # Fetched here, one image after another, while servers already started
        # carry on: a server waits for its own images and not for everyone's.
        if [ "${name%-native}" = "$name" ] && ! fetch_images_of "$name"; then
            unstarted="$unstarted $name"
            continue
        fi
        while [ "$(jobs -rp | wc -l)" -ge "$SERVERS_UP_JOBS" ]; do sleep 0.1; done
        ( progress "server $name: start"; "up_${name//-/_}"; progress "server $name: ready" ) >"$up_output/$name.out" 2>"$up_output/$name.err" &
        printf '%s %s\n' "$name" "$!" >> "$up_output/pids"
    done

    while read -r name pid; do
        status=0
        wait "$pid" || status=$?
        cat "$up_output/$name.out"
        cat "$up_output/$name.err" >&2
        [ "$status" -eq 0 ] || failed="$failed $name"
    done < "$up_output/pids"

    failed="$unstarted$failed"
    [ -z "$failed" ] || die "failed to start:$failed"
}

cmd="${1:-}"
[ $# -gt 0 ] && shift

case "$cmd" in
    up)
        names="${*:-$ALL_SERVERS}"
        # shellcheck disable=SC2086  # the words are the point
        check_names $names
        [[ "$SERVERS_UP_JOBS" =~ ^[1-9][0-9]*$ ]] \
            || die "SERVERS_UP_JOBS must be a positive whole number, not '$SERVERS_UP_JOBS'"
        # shellcheck disable=SC2086
        if wants_docker $names; then
            need_docker 30
            network_up
        fi
        # shellcheck disable=SC2086
        up_servers $names
        ;;

    down)
        # The default is everything, the native S3 server included: a developer
        # who ran `chore servers:up -- s3-native` expects `chore servers:down`
        # to mean what it says.
        names="${*:-$ALL_SERVERS s3-native mockapi-native}"
        # shellcheck disable=SC2086
        check_names $names

        # Native first, and before the docker check: stopping a plain process
        # must work on a machine that has no daemon at all.
        for name in $names; do
            case "$name" in s3-native) down_step "$name" down_s3_native ;; mockapi-native) down_step "$name" down_mockapi_native ;; esac
        done

        # NOT need_docker: `down` is what a trap runs when something went
        # wrong, and a teardown that fails because Docker went away would
        # replace the real error with its own.
        command -v docker >/dev/null 2>&1 || exit 0
        # ONE REQUEST FOR ALL OF THEM: docker removes them side by side. One after
        # another was 17 to 56 s of the integration job's passing runs.
        containers=()
        for name in $names; do
            case "$name" in *-native) ;; *) containers+=("$(container_of "$name")") ;; esac
        done
        [ "${#containers[@]}" -eq 0 ] || down_step "docker rm" docker rm -f "${containers[@]}" >/dev/null 2>&1 || true
        # The network belongs to the whole set, so it only goes when they all do.
        if [ $# -eq 0 ]; then
            down_step "docker network rm" docker network rm "$TEST_NETWORK" >/dev/null 2>&1 || true
        fi
        ;;

    status)
        # s3-native first, because it is the one that needs no daemon: asking
        # what is running must not fail on a machine without Docker.
        if scripts/sss3-server.sh status >/dev/null 2>&1; then
            printf '  %-8s %-10s %s\n' "s3-native" "running" "build/sss3"
        else
            printf '  %-8s %-10s %s\n' "s3-native" "-" "build/sss3"
        fi
        need_docker
        for name in $ALL_SERVERS; do
            c="$(container_of "$name")"
            state="$(docker inspect -f '{{.State.Status}}' "$c" 2>/dev/null || echo "-")"
            printf '  %-8s %-10s %s\n' "$name" "$state" "$c"
        done
        ;;

    env)
        # What a suite needs in its environment to reach the servers this
        # script started, for anyone running a single test by hand. The same
        # function scripts/suite.sh and scripts/with-servers.sh call, so this
        # cannot print something the suite does not get.
        export_suite_env
        for v in $SUITE_ENV_VARS; do
            printf '%s=%s\n' "$v" "${!v}"
        done
        ;;

    ""|-h|--help)
        sed -n '3,12p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
        # No command at all is a usage error; --help was asked for.
        if [ -z "$cmd" ]; then exit 2; fi
        ;;

    *)
        die "unknown command '$cmd' (up, down, status, env)"
        ;;
esac
