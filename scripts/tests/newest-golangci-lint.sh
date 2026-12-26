#!/usr/bin/env bash
#
# newest-golangci-lint.sh — `chore tools` installs the newest golangci-lint
# release, checked against that release's own checksums file (#229).
#
# The version was written into scripts/tools.sh, and it stayed at 2.11.4 while
# 2.16.0 was out. Nothing is written down now, so what is held here is how the
# script behaves against a release host this test controls: a new release is
# taken up, a tarball its checksums file does not vouch for is refused, and an
# outage installs the last verified copy and says which version that is.
#
#   bash scripts/tests/newest-golangci-lint.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
fails=0
fail() { fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"; [ $# -gt 1 ] && [ -n "$2" ] && printf '        %s\n' "$2"; return 0; }
sandbox="$(mktemp -d)"
trap 'rm -rf "$sandbox"' EXIT

# --- 1. No version, checksum or claim of a pin is written down. -----------
found="$(cd "$ROOT" && grep -nEi 'golangci.*[0-9]+\.[0-9]+\.[0-9]+' \
    scripts/*.sh .github/workflows/*.yml chores.yml .golangci.yml)"
[ -z "$found" ] || fail "a golangci-lint version is written down" "$found"
found="$(grep -nE '[0-9a-f]{64}' "$ROOT/scripts/tools.sh")"
[ -z "$found" ] || fail "scripts/tools.sh holds a checksum of one version" "$found"
found="$(cd "$ROOT" && grep -nEi 'pinned:? (binary from .chore tools|golangci)|chore tools. pins' \
    scripts/*.sh .github/workflows/*.yml chores.yml README.md .gitignore)"
[ -z "$found" ] || fail "golangci-lint is still called pinned" "$found"

# --- 2. The release host, as a curl that answers from $HOST. --------------
#
# $HOST/newest names the newest release and $HOST/files holds the assets.
# $DOWN is `all` for the whole host, `storage` for the assets alone.
mkdir -p "$sandbox/bin" "$sandbox/host/files"
cat > "$sandbox/bin/curl" <<'STUB'
#!/usr/bin/env bash
out= write= url=
while [ $# -gt 0 ]; do
    case "$1" in
        -o|--output) out="$2"; shift ;;
        -w|--write-out) write="$2"; shift ;;
        https://*) url="$1" ;;
    esac
    shift
done
gone() { echo "curl: (22) The requested URL returned error: $1" >&2; exit 22; }
[ "${DOWN:-}" != all ] || gone 504
newest="$(cat "$HOST/newest")"
case "$url" in
    https://api.github.com/repos/golangci/golangci-lint/releases/latest)
        body="$HOST/api"; printf '{\n  "tag_name": "v%s"\n}\n' "$newest" > "$body" ;;
    https://github.com/golangci/golangci-lint/releases/latest)
        body=/dev/null; url="https://github.com/golangci/golangci-lint/releases/tag/v$newest" ;;
    https://github.com/golangci/golangci-lint/releases/*download/*)
        [ "${DOWN:-}" != storage ] || gone 504
        # An asset is served under its own release's tag, or under latest.
        case "$url" in
            */releases/latest/download/*) ;;
            */releases/download/v*/*-"$(basename "$(dirname "$url")" | tr -d v)"-*) ;;
            *) gone 404 ;;
        esac
        body="$HOST/files/${url##*/}"
        [ -f "$body" ] || gone 404 ;;
    *) gone 404 ;;
esac
if [ -n "$out" ]; then [ "$out" = /dev/null ] || cp "$body" "$out"; else cat "$body"; fi
[ -z "$write" ] || printf '%s' "${write//'%{url_effective}'/$url}"
STUB
cat > "$sandbox/bin/go" <<'STUB'
#!/usr/bin/env bash
printf '#!/bin/sh\n' > "$GOBIN/govulncheck"
chmod +x "$GOBIN/govulncheck"
STUB
chmod +x "$sandbox/bin/curl" "$sandbox/bin/go"
export HOST="$sandbox/host"

sha() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }

# pack <version> <what it says>: every platform's tarball of a release, whose
# program answers `version` as the real one does.
pack() {
    local os arch name
    for os in linux darwin; do
        for arch in amd64 arm64; do
            name="golangci-lint-$1-$os-$arch"
            mkdir -p "$sandbox/pack/$name"
            printf '#!/bin/sh\necho "golangci-lint has version %s built with go, %s"\n' "$1" "$2" \
                > "$sandbox/pack/$name/golangci-lint"
            chmod +x "$sandbox/pack/$name/golangci-lint"
            tar -czf "$HOST/files/$name.tar.gz" -C "$sandbox/pack" "$name"
        done
    done
}
# release <version>: publish it, with its checksums, as the newest.
release() {
    local file
    pack "$1" genuine
    for file in "$HOST/files/golangci-lint-$1-"*.tar.gz; do
        printf '%s  %s\n' "$(sha "$file")" "$(basename "$file")"
    done > "$HOST/files/golangci-lint-$1-checksums.txt"
    printf '%s\n' "$1" > "$HOST/newest"
}

runner() { mkdir -p "$sandbox/$1/scripts"; cp "$ROOT/scripts/tools.sh" "$sandbox/$1/scripts/"; }
# tools <runner> <down> [argument]: `chore tools` there.
tools() { (cd "$sandbox/$1" && DOWN="$2" PATH="$sandbox/bin:$PATH" bash scripts/tools.sh ${3:+"$3"}) > "$sandbox/said" 2>&1; }
installed() { "$sandbox/$1/tmp/bin/golangci-lint" version 2>/dev/null; }
# is <runner> <version> <case>: that genuine version is installed, and named.
is() {
    case "$(installed "$1")" in
        *" $2 "*genuine*) ;;
        *) fail "$3: installed '$(installed "$1")', not $2" "$(tail -1 "$sandbox/said")" ;;
    esac
    grep -qF "$2" "$sandbox/said" || fail "$3: the output does not name version $2"
}
# refused <runner> <case>: nothing was installed, and the script said so.
refused() { [ ! -e "$sandbox/$1/tmp/bin/golangci-lint" ] || fail "$2: installed '$(installed "$1")'"; }

# --- 3. The newest release, whatever is installed already. ----------------
release 97.1.0
runner first
tools first "" --check && fail "--check passes with nothing installed"
tools first "" || fail "the newest release does not install" "$(tail -1 "$sandbox/said")"
is first 97.1.0 "a first install"
tools first "" --check || fail "--check refuses what was just installed" "$(tail -1 "$sandbox/said")"

release 97.2.0
cp -Rp "$sandbox/first" "$sandbox/second"
tools second "" || fail "a new release does not install" "$(tail -1 "$sandbox/said")"
is second 97.2.0 "a release newer than the installed one"

# --- 4. A tarball its checksums file does not vouch for. ------------------
cp -Rp "$HOST/files" "$sandbox/genuine"
pack 97.2.0 tampered
runner tampered
tools tampered "" && fail "a tarball that fails its checksum passes"
refused tampered "a tarball that fails its checksum"

rm -rf "$HOST/files"; cp -Rp "$sandbox/genuine" "$HOST/files"
: > "$HOST/files/golangci-lint-97.2.0-checksums.txt"
runner unlisted
tools unlisted "" && fail "a tarball missing from the checksums file passes"
refused unlisted "a tarball missing from the checksums file"
rm -rf "$HOST/files"; cp -Rp "$sandbox/genuine" "$HOST/files"

# --- 5. An outage, on a fresh runner with what the job's cache carries. ---
# cached <restore|save>: the path that step of the checks job names.
cached() {
    awk -v kind="actions/cache/$1@" '
        /^  checks:/ { on = 1; next }
        on && /^  [^ #]/ { exit }
        !on { next }
        /^      - / { hit = 0 }
        index($0, kind) { hit = 1 }
        hit && /^ *path: / { sub(/^ *path: /, ""); print }
    ' "$ROOT/.github/workflows/ci.yml" | grep golangci
}
kept="$(cached restore)"
[ -n "$kept" ] || fail "the checks job restores no kept golangci-lint"
[ "$kept" = "$(cached save)" ] || fail "the checks job saves '$(cached save)' and restores '$kept'"
# carry <runner>: a fresh runner with the copy the first run (97.1.0) kept.
carry() {
    runner "$1"
    [ -n "$kept" ] && [ -e "$sandbox/first/$kept" ] || return 0
    mkdir -p "$(dirname "$sandbox/$1/$kept")"
    cp -Rp "$sandbox/first/$kept" "$sandbox/$1/$kept"
}
for down in all storage; do
    carry "outage-$down"
    tools "outage-$down" "$down" || fail "with $down down, the kept copy does not install" "$(tail -1 "$sandbox/said")"
    is "outage-$down" 97.1.0 "with $down down"
done

runner nothing
tools nothing all && fail "the host is down, there is no copy, and it passes"
refused nothing "the host is down and there is no copy"

# The kept tarball changes, its name and its checksums file do not.
carry altered
pack 97.1.0 tampered
for file in "$HOST/files/golangci-lint-97.1.0-"*.tar.gz; do
    find "$sandbox/altered/tmp" -name "$(basename "$file")" -exec cp "$file" {} \; 2>/dev/null
done
tools altered all && fail "a kept copy that fails its checksum passes"
refused altered "a kept copy that fails its checksum"
tools altered "" || fail "a bad kept copy stops a healthy download" "$(tail -1 "$sandbox/said")"
is altered 97.2.0 "a healthy download after a bad kept copy"

[ "$fails" -eq 0 ] || { printf '  %s check(s) failed\n' "$fails"; exit 1; }
printf 'newest-golangci-lint: all checks passed\n'
