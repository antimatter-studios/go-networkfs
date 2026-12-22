#!/usr/bin/env bash
#
# vet-integration-tags.sh — `chore vet` type-checks the integration-tagged
# files, without a server.
#
# `go vet ./...` does not read a file behind a build tag, so a tagged test that
# did not compile was found only by the integration job, minutes in and after
# every server had started (issue #239).
#
# BEHAVIOURAL, NOT A GREP. The real `chore vet`, with this repository's
# chores.yml and scripts, runs on a small module whose files are broken on
# purpose, and has to name each of them.
#
#   bash scripts/tests/vet-integration-tags.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
fails=0
fail() { fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"
         [ $# -gt 1 ] && printf '%s\n' "$2" | tail -n 12 | sed 's/^/        /'; }
for tool in go chore; do
    command -v "$tool" >/dev/null || { echo "  FAIL  $tool is not installed; this guard needs it"; exit 1; }
done

# The lists are the ones in test-env.sh, not whatever the caller exported.
unset INTEGRATION_TAGS VET_ONLY_TAGS
tags="$(bash -c '. "$1" && printf %s "$INTEGRATION_TAGS"' _ "$ROOT/scripts/test-env.sh" | tr ',' ' ')"
[ -n "$tags" ] || { echo "  FAIL  scripts/test-env.sh names no integration tag: nothing to check"; exit 1; }

work="$(mktemp -d)" || exit 1
trap 'rm -rf "$work"' EXIT

# module <dir>: a module that vets clean, with this repository's vet task.
module() {
    mkdir -p "$1/scripts" "$1/clean"
    cp "$ROOT/chores.yml" "$1/"
    cp "$ROOT"/scripts/*.sh "$1/scripts/"
    printf 'module example.test/vet\n\ngo 1.21\n' > "$1/go.mod"
    printf 'package clean\n\nconst One = 1\n' > "$1/clean/clean.go"
}
# add <dir> <package> <constraint> <value>: a test file behind a constraint.
# An int takes the value, so a string there is a compile error.
add() {
    mkdir -p "$1/$2"
    printf 'package %s\n' "$2" > "$1/$2/$2.go"
    printf '//go:build %s\n\npackage %s\n\nvar behindTag int = %s\n' "$3" "$2" "$4" > "$1/$2/$2_test.go"
}
vet() { (cd "$1" && GOFLAGS='' GOWORK=off chore vet 2>&1); }

# A sound module passes, tagged files and all.
module "$work/sound"
for tag in $tags; do add "$work/sound" "$tag" "$tag" 1; done
out="$(vet "$work/sound")" || fail "chore vet refuses a module with nothing wrong in it" "$out"

# A compile error behind each tag of the list is reported.
module "$work/tagged"
for tag in $tags; do add "$work/tagged" "$tag" "$tag" '"broken"'; done
out="$(vet "$work/tagged")" && fail "chore vet passes with a compile error in every integration-tagged file"
for tag in $tags; do
    case "$out" in
        *"${tag}_test.go:5:"*) ;;
        *) fail "chore vet does not report the compile error behind $tag" ;;
    esac
done

# A tag added to the list is covered with no other change.
module "$work/new"
printf '\nINTEGRATION_TAGS="$INTEGRATION_TAGS,added_integration"\n' >> "$work/new/scripts/test-env.sh"
add "$work/new" added added_integration '"broken"'
out="$(vet "$work/new")" && fail "chore vet passes with a compile error behind a tag added to scripts/test-env.sh"
case "$out" in
    *"added_test.go:5:"*) ;;
    *) fail "chore vet does not take its tags from scripts/test-env.sh" ;;
esac

# The tagged run is in addition: a file the tags leave out is still read.
module "$work/untagged"
first="${tags%% *}"
add "$work/untagged" without "!$first" '"broken"'
out="$(vet "$work/untagged")" && fail "chore vet passes with a compile error in a file built only without $first"
case "$out" in
    *"without_test.go:5:"*) ;;
    *) fail "chore vet does not report the compile error in a file built only without $first" "$out" ;;
esac

# The tags the suite does not run with are type-checked as well. They are named
# here, not read from a list: dropbox_integration needs a real token, and the
# other two are only built by scripts/cabi.sh, after the servers (issue #244).
unrun="dropbox_integration cabifaults coverage"
module "$work/unrun-sound"
for tag in $unrun; do add "$work/unrun-sound" "$tag" "$tag" 1; done
out="$(vet "$work/unrun-sound")" || fail "chore vet refuses a sound file behind a tag the suite does not run with" "$out"
module "$work/unrun"
for tag in $unrun; do add "$work/unrun" "$tag" "$tag" '"broken"'; done
out="$(vet "$work/unrun")" && fail "chore vet passes with a compile error in every file the suite does not build"
for tag in $unrun; do
    case "$out" in
        *"${tag}_test.go:5:"*) ;;
        *) fail "chore vet does not report the compile error behind $tag" ;;
    esac
    # Type-checked, never run: the suite's own list must not gain the tag.
    case " $tags " in
        *" $tag "*) fail "INTEGRATION_TAGS holds $tag, so the suite would run with it" ;;
    esac
done

[ "$fails" -eq 0 ] || { echo "FAIL  vet-integration-tags: $fails problems"; exit 1; }
echo "PASS  vet-integration-tags"
