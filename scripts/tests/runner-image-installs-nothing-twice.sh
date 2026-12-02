#!/usr/bin/env bash
#
# runner-image-installs-nothing-twice.sh — the test runner's image adds no
# package to its base. golang:*-bookworm already has the C compiler, the libc
# headers, curl and the certificates, and asking apt for them again was part of
# the 4 to 25 s the image took in every integration run.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
file="$ROOT/.github/docker/testrunner/Dockerfile"
fails=0
if grep -vE '^[[:space:]]*#' "$file" | grep -qE 'apt(-get)? +(update|install)'; then
    echo "  FAIL  the runner image runs apt; its base has what the suite needs"; fails=1
fi
case "$(sed -n 's/^FROM //p' "$file" | head -1)" in
    golang:*-bookworm) ;;
    *) echo "  FAIL  the runner image's base is not golang:*-bookworm, which has the C compiler and curl"; fails=1 ;;
esac
# Asked of the image itself while it is built, so a base that lost one fails there.
if ! grep -qE '^RUN command -v gcc' "$file"; then
    echo "  FAIL  the build does not check that its base has the tools"; fails=1
fi
[ "$fails" -eq 0 ]
