#!/usr/bin/env bash
#
# cabi-configs.sh — the C ABI build list and the C ABI config list cannot
# drift, and no harness can report success having run nothing.
#
# TWO LISTS THAT HAD TO AGREE AND NOTHING THAT CHECKED THEM. scripts/cabi.sh
# builds one harness per name in DRIVERS and mounts it with whatever
# config_for() hands back. That function's default arm used to hand back an
# empty string, and an empty CABI_CONFIG makes a harness print "skipping the
# mounted tests" and exit 0 — so a ninth driver added to DRIVERS and not to
# config_for() produced a PASSING job with that driver's entire success path
# untested: openfile, writefile, and the ByteSlice hand-back that is the
# boundary's whole contract. Issue #6.
#
# AND NO HARNESS COUNTED WHAT IT RAN. `main` returned `failures == 0 ? 0 : 1`,
# so one that executed forty checks and one that executed none exited
# identically. The floors are what tell those apart, and they are two numbers
# because a skip is right on a laptop with no servers and wrong in the job
# whose reason for existing is that the servers are up.
#
# THIS GUARD NEEDS NO COMPILER AND NO SERVER. `cabi.sh configs` is the config
# check with the building taken out precisely so it can be driven from here;
# the floors are read out of the harness sources. What the numbers themselves
# are worth was measured by running the harnesses both ways — 30 without a
# config, 71 with, for a plain driver; 32 and 75 for OneDrive; 38 and 97 for
# SFTP; 75 and 163 for WebDAV; 32 and 79 for S3; and 95 and 221 for the unified
# harness after its capability checks, four of each being the mount-with-secrets
# checks and the rest the capability checks (#211) — and recorded beside them
# in the C.
#
# Quiet on success: this tier's output is budgeted, so a check that passes
# prints nothing and only the last line says the file finished.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CABI="$ROOT/scripts/cabi.sh"

EXPECTED_CHECKS=34
checks=0
fails=0

ok()   { checks=$((checks + 1)); }
fail() { checks=$((checks + 1)); fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"
         [ $# -gt 1 ] && printf '        %s\n' "$2"; }

check_contains() { # DESCRIPTION NEEDLE HAYSTACK
    case "$3" in
        *"$2"*) ok ;;
        *)      fail "$1" "no '$2' in: $(printf '%s' "$3" | tr '\n' '|')" ;;
    esac
}

check_status() { # DESCRIPTION EXPECTED ACTUAL OUTPUT
    if [ "$2" = "$3" ]; then ok; else fail "$1" "exit $3: $(printf '%s' "$4" | tr '\n' '|')"; fi
}

# --- The list as shipped has a config for every driver. --------------------
out="$(bash "$CABI" configs 2>&1)"; rc=$?
check_status "cabi.sh configs passes over the shipped DRIVERS" 0 "$rc" "$out"

# --- A driver with no config stops the run, by name. -----------------------
out="$(DRIVERS="ftp bogus" bash "$CABI" configs 2>&1)"; rc=$?
check_status "a driver with no config case fails the run" 1 "$rc" "$out"
check_contains "and the failure names the driver" "bogus" "$out"
check_contains "and says where to add it" "config_for" "$out"
check_contains "and where to take it out of" "DRIVERS" "$out"

# --- It refuses BEFORE anything is built. ----------------------------------
#
# Reaching config_for() through cabi_drivers costs a c-archive build per
# driver first, so a one-line omission would take minutes to report. The
# check-up-front is the difference, and `configs` is how it is reachable
# without a compiler at all.
if grep -q 'check_configs' "$CABI"; then ok
else fail "cabi.sh checks every config before it builds anything"; fi
body="$(awk '/^cabi_drivers\(\) \{/,/^\}/' "$CABI")"
case "$body" in
    *check_configs*) ok ;;
    *) fail "cabi_drivers checks the configs first" "$(printf '%s' "$body" | head -4 | tr '\n' '|')" ;;
esac

# The default arm must FAIL rather than hand back an empty string.
arm="$(grep -A1 -- '        \*)' "$CABI" | head -2)"
case "$arm" in
    *die*) ok ;;
    *) fail "config_for's default arm dies" "$arm" ;;
esac

# --- Every harness carries both floors and asserts on them. ----------------
harnesses=0
for h in "$ROOT"/test/cabi/test_*.c; do
    harnesses=$((harnesses + 1))
    name="$(basename "$h")"

    if grep -q '#define EXPECTED_CHECKS_OFFLINE' "$h" \
       && grep -q '#define EXPECTED_CHECKS_MOUNTED' "$h"; then :
    else fail "$name declares both check floors"; continue; fi

    if grep -q 'checks != expected' "$h"; then :
    else fail "$name fails a run whose check count is not the expected one"; continue; fi

    # The skip is a failure under CI, where the servers are the reason the job
    # exists.
    if grep -q 'GITHUB_ACTIONS' "$h"; then :
    else fail "$name refuses the skip when the runner is CI"; continue; fi

    ok
done

# A glob that matched nothing would have run the loop zero times and left
# every one of those checks unmade — the same absence this whole file is about.
if [ "$harnesses" -eq 9 ]; then ok
else fail "all nine harnesses were read" "found $harnesses"; fi

# --- The plain driver harnesses agree on their numbers. -------------------
#
# They are the same file with a prefix substituted, so a floor raised in one
# and not the others is a mistake rather than a decision. The WebDAV harness
# began as the same file and has since gained tests of its own, against an
# in-process HTTP fixture (#64, #65, #66) and against the test server (#67), so
# it carries its own pair below, as the unified harness does. SFTP also has
# checks of its own for the symlink capability (#183), and OneDrive for the
# rotated refresh-token read-back (#223).
offline=""; mounted=""
for h in "$ROOT"/test/cabi/test_*.c; do
    case "$(basename "$h")" in test_networkfs.c|test_webdav.c|test_sftp.c|test_s3.c|test_onedrive.c) continue ;; esac
    offline="$offline $(awk '/#define EXPECTED_CHECKS_OFFLINE/ {print $3}' "$h")"
    mounted="$mounted $(awk '/#define EXPECTED_CHECKS_MOUNTED/ {print $3}' "$h")"
done
if [ "$(printf '%s\n' $offline | sort -u | wc -l)" -eq 1 ]; then ok
else fail "the plain driver harnesses share one offline floor" "$offline"; fi
if [ "$(printf '%s\n' $mounted | sort -u | wc -l)" -eq 1 ]; then ok
else fail "the plain driver harnesses share one mounted floor" "$mounted"; fi

# The measured numbers, so a silent edit of either is a failure here and not
# only in a job that needs six containers to run.
if [ "$(printf '%s\n' $offline | sort -u)" = "30" ]; then ok
else fail "the driver harnesses' offline floor is the measured 30" "$offline"; fi
if [ "$(printf '%s\n' $mounted | sort -u)" = "71" ]; then ok
else fail "the driver harnesses' mounted floor is the measured 71" "$mounted"; fi

# Each harness with tests of its own pins its own pair, measured the same way:
# without and with its server. The unified harness links all eight drivers.
check_floors() { # HARNESS OFFLINE MOUNTED
    local h="$ROOT/test/cabi/$1"
    if [ "$(awk '/#define EXPECTED_CHECKS_OFFLINE/ {print $3}' "$h")" = "$2" ]; then ok
    else fail "$1's offline floor is the measured $2" "$(grep EXPECTED_CHECKS_OFFLINE "$h")"; fi
    if [ "$(awk '/#define EXPECTED_CHECKS_MOUNTED/ {print $3}' "$h")" = "$3" ]; then ok
    else fail "$1's mounted floor is the measured $3" "$(grep EXPECTED_CHECKS_MOUNTED "$h")"; fi
}
check_floors test_webdav.c 75 163
check_floors test_sftp.c 38 97
check_floors test_s3.c 32 79
check_floors test_onedrive.c 32 75
check_floors test_networkfs.c 95 221

# --- CI reaches the harnesses at all. --------------------------------------
#
# They run inside the runner container, where nothing about the outer runner
# is visible unless it is passed in — so the refusal above would never fire in
# the one job it is for.
if grep -q -- '-e CI=' "$ROOT/scripts/docker-suite.sh"; then ok
else fail "docker-suite.sh forwards CI into the runner container" \
          "the harnesses' CI refusal cannot fire in the job it exists for"; fi
if grep -q -- '-e GITHUB_ACTIONS=' "$ROOT/scripts/docker-suite.sh"; then ok
else fail "docker-suite.sh forwards GITHUB_ACTIONS into the runner container"; fi

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then
    printf '  FAIL  %s checks ran, %s expected — this file did not finish.\n' \
        "$checks" "$EXPECTED_CHECKS"
    exit 1
fi
[ "$fails" -eq 0 ] || { printf '  %s checks, %s failed\n' "$checks" "$fails"; exit 1; }
printf 'cabi-configs: all checks passed\n'
