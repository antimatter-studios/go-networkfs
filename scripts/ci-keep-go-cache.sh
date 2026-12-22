#!/usr/bin/env bash
#
# ci-keep-go-cache.sh — keep a just-restored Go build cache from being trimmed.
#
# Once a day, at the end of a go command, Go deletes the build-cache entries not
# used for five days. A restored cache has the file times and the trim.txt it
# was saved with, so an older one was due at once: the first command, `go
# install` in `chore tools`, deleted every dependency `chore lint` needed, and
# lint compiled them all again (issue #236). trim.txt holds the time of the last
# trim, so writing the present there puts the next one a day away.
#
# Run it after the restore and before any go command. With nothing restored
# there is nothing to keep.
#
#   scripts/ci-keep-go-cache.sh [cache directory, default `go env GOCACHE`]
set -euo pipefail

cache="${1:-$(go env GOCACHE)}"
[ -d "$cache" ] || exit 0
date +%s > "$cache/trim.txt"
