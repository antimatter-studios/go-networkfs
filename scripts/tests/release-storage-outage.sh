#!/usr/bin/env bash
#
# release-storage-outage.sh — CI still gets its tools while GitHub's release
# storage answers 504, from a copy an earlier run verified and kept (#206).
#
# Every release asset is served by one host. When it was down for minutes, jobs
# failed before testing anything, and no retry outlasts that. The downloads
# that come from it:
#
#   chore          rust-fs-core's install-chore action keeps the copy. Its own
#                  tests over there inject the outage and a tampered copy; what
#                  is held here is that no workflow goes around the action.
#   golangci-lint  scripts/tools.sh, held by newest-golangci-lint.sh (#232).
#   the S3 server  scripts/sss3-server.sh, in ci.yml's integration job.
#
# For the S3 server, a run here downloads with the host up; then a fresh runner
# is given only what the job's own cache steps carry over, and the host is down.
#
#   bash scripts/tests/release-storage-outage.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
fails=0
fail() { fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"; [ $# -gt 1 ] && [ -n "$2" ] && printf '        %s\n' "$2"; return 0; }
sandbox="$(mktemp -d)"
trap 'rm -rf "$sandbox"' EXIT

# --- 1. Every job gets chore from the action that keeps a copy. -----------
core=antimatter-studios/rust-fs-core/.github/actions/install-chore@latest

# around <workflow>...: one line per way around the action. Text, not a YAML
# parser, so it runs on every runner with nothing installed.
around() {
    awk -v core="$core" '
        FNR == 1 { installed = 0; file = FILENAME; sub(/.*\//, "", file) }
        /^[ \t]*#/ { next }
        /^  [A-Za-z_][A-Za-z0-9_-]*:/ { installed = 0 }
        /uses:.*install-chore/ {
            installed = 1
            ref = $0; sub(/.*uses:[ \t]*/, "", ref); sub(/[ \t]*(#.*)?$/, "", ref)
            if (ref != core) print file ":" FNR " uses " ref
        }
        /ci-install-chore\.sh/ { print file ":" FNR " runs the installer that keeps no copy"; installed = 1 }
        /releases\/(latest\/)?download\/|gh release download/ { print file ":" FNR " downloads a release itself" }
        /^[ \t]*(- )?(run:[ \t]*)?chore[ \t]/ && !installed { print file ":" FNR " runs chore before installing it" }
    ' "$@"
}

shopt -s nullglob
workflows=("$ROOT"/.github/workflows/*.yml "$ROOT"/.github/workflows/*.yaml)
found="$(around "${workflows[@]}")"
[ -z "$found" ] || fail "a workflow goes around the install-chore action" "$found"
for wf in ci fuzz release; do
    grep -q "uses: $core" "$ROOT/.github/workflows/$wf.yml" || fail "$wf.yml does not install chore with $core"
done

# refused <what it says> <step>: the scan sees each way around.
refused() {
    printf 'jobs:\n  j:\n    steps:\n      - %s\n' "$2" > "$sandbox/w.yml"
    case "$(around "$sandbox/w.yml")" in *"$1"*) ;; *) fail "the scan accepts: $2" ;; esac
}
refused "keeps no copy" "run: scripts/ci-install-chore.sh"
refused "downloads a release itself" "run: curl -fsSL https://github.com/antimatter-studios/chore/releases/download/v1/x | tar xz"
refused "downloads a release itself" "run: gh release download -R antimatter-studios/chore"
refused "uses ./.github" "uses: ./.github/actions/install-chore"
refused "@v0.7.1" "uses: ${core%@*}@v0.7.1"
refused "before installing it" "run: chore lint"
printf 'jobs:\n  j:\n    steps:\n      - uses: %s\n      - run: chore lint\n' "$core" > "$sandbox/w.yml"
[ -z "$(around "$sandbox/w.yml")" ] || fail "the scan refuses a job that uses the action"

# --- 2. What the cache steps of a job carry from one run to the next. -----
# cache_steps <job> <restore|save>: "<key><TAB><path>" for each such step; a
# restore counts only before the step that runs <command>, a save only after it.
cache_steps() {
    awk -v job="  $1:" -v kind="actions/cache/$2@" -v command="run: $3" '
        function flush() {
            if (step ~ kind && (kind ~ /restore/) == !seen) print key "\t" path
            if (index(step, command)) seen = 1
            step = key = path = ""
        }
        $0 == job { on = 1; next }
        on && /^  [^ #]/ { exit }
        !on || /^ *#/ { next }
        /^      - / { flush() }
        { step = step $0 "\n" }
        /^          key: / { key = $0; sub(/^ *key: /, "", key) }
        /^          path: / { path = $0; sub(/^ *path: /, "", path) }
        END { flush() }
    ' "$ROOT/.github/workflows/ci.yml"
}

mkdir "$sandbox/bin"
# The release host: down, or serving $ASSET whatever is asked of it.
cat > "$sandbox/bin/curl" <<'STUB'
#!/usr/bin/env bash
out=
while [ $# -gt 0 ]; do
    case "$1" in
        -o|--output) out="$2"; shift ;;
        https://*) printf '%s\n' "$1" >> "$ASKED" ;;
    esac
    shift
done
[ -n "${ASSET:-}" ] || { echo "curl: (22) The requested URL returned error: 504" >&2; exit 22; }
if [ -n "$out" ]; then cp "$ASSET" "$out"; else cat "$ASSET"; fi
STUB
chmod +x "$sandbox/bin/curl"
export ASKED="$sandbox/asked"

sha() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }

# runner <name>: a checkout with nothing but the script, its pinned checksum
# that of the asset served here.
runner() {
    mkdir -p "$sandbox/$1/scripts"
    # The fetch alone: `up` would go on to start the server.
    { sed '/^case "\${1:-}" in$/,$d' "$ROOT/scripts/sss3-server.sh"; echo fetch; } > "$sandbox/$1/scripts/sss3-fetch.sh"
    [ -z "${sum:-}" ] || sed -i.bak -E "s/[0-9a-f]{64}/$sum/" "$sandbox/$1/scripts/sss3-fetch.sh"
}
# get <runner> [asset]: run it there; without an asset the host is down.
get() { (cd "$sandbox/$1" && ASSET="${2:-}" PATH="$sandbox/bin:$PATH" bash "scripts/sss3-fetch.sh") > "$sandbox/said" 2>&1; }
# carry <from> <to>: what the job's cache steps bring to a fresh runner.
carry() {
    local path file
    while IFS= read -r path; do
        [ -n "$path" ] || continue
        (cd "$sandbox/$1" && for file in $path; do [ ! -e "$file" ] || printf '%s\n' "$file"; done) |
            while IFS= read -r file; do
                mkdir -p "$sandbox/$2/$(dirname "$file")"
                cp -Rp "$sandbox/$1/$file" "$sandbox/$2/$file"
            done
    done <<<"$paths"
}

# --- 3. The S3 server survives a release-storage outage from the cache. ---
sum=
restored="$(cache_steps integration restore "chore test")"
saved="$(cache_steps integration save "chore test")"
paths="$(grep -Fx -- "${saved:-none}" <<<"$restored" | cut -f2)"

: > "$ASKED"
runner s3-asked
get s3-asked && fail "sss3: installed with the host down and no copy"
name="$(head -1 "$ASKED")"; name="${name##*/}"
[ -n "$name" ] || { fail "sss3: nothing was asked of the release host" "$(cat "$sandbox/said")"; }

asset="$sandbox/$name"
printf '#!/bin/sh\necho "%s"\n' "$name" > "$sandbox/program"
chmod +x "$sandbox/program"
cp "$sandbox/program" "$asset"
sum="$(sha "$asset")"

runner s3-first
get s3-first "$asset" || fail "sss3: does not install with the host up" "$(tail -1 "$sandbox/said")"

runner s3-outage; carry s3-first s3-outage
if ! get s3-outage; then
    fail "sss3: with the host answering 504, the integration job's kept copy does not install" "$(tail -1 "$sandbox/said")"
elif ! cmp -s "$sandbox/program" "$sandbox/s3-outage/"build/sss3/stupid-simple-s3-*; then
    fail "sss3: what was installed from the kept copy is not the tool"
fi

# Only the copy's bytes change: it is still where it was, and still runs.
runner s3-tampered; carry s3-first s3-tampered
printf '#!/bin/sh\necho "%s, tampered"\n' "$name" > "$sandbox/tampered"
chmod +x "$sandbox/tampered"
find "$sandbox/s3-tampered" -type f ! -path '*/scripts/*' | while IFS= read -r file; do
    cat "$sandbox/tampered" > "$file"
done
get s3-tampered && fail "sss3: a tampered copy is installed"
# With the host back, the bad copy is replaced and not used.
get s3-tampered "$asset" || fail "sss3: a tampered copy stops a healthy download" "$(tail -1 "$sandbox/said")"
cmp -s "$sandbox/program" "$sandbox/s3-tampered/"build/sss3/stupid-simple-s3-* || fail "sss3: a tampered copy outlives a healthy download"

runner s3-baddownload
get s3-baddownload "$sandbox/tampered" && fail "sss3: a download that fails its checksum is installed"

[ "$fails" -eq 0 ] || { printf '  %s check(s) failed\n' "$fails"; exit 1; }
printf 'release-storage-outage: all checks passed\n'
