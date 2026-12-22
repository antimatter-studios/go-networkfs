#!/usr/bin/env bash
# superseded-runs-cancelled.sh — a pull request holds one CI run, its newest.
#
# Without a concurrency group a push leaves the old head's run queued, and
# opening a pull request with a label starts two runs of one head: each waits
# for a Mac it no longer needs. A run is kept only where it still decides
# something: main and the merge queue get a group per commit, and a pull
# request whose title starts "red:" gets one per head and is never cancelled,
# because its run is the red evidence. The group is keyed by the commit there
# because GitHub keeps one pending run per group even with cancelling off.
#
# The expressions are evaluated as GitHub does, so a reworded one is judged by
# what it does.
#
#   bash scripts/tests/superseded-runs-cancelled.sh [WORKFLOW]
#
# With no WORKFLOW it checks ci.yml, then breaks copies of it in one way at a
# time and requires each to be refused.
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1
command -v python3 >/dev/null || { echo "FAIL  python3 is required" >&2; exit 1; }

check() {
    python3 - "$1" <<'PY'
import re, sys

block = re.search(r"^concurrency:\n((?:[ ]+.*\n)+)", open(sys.argv[1]).read(), re.M)
conc = dict(re.findall(r"^  (group|cancel-in-progress): (.*)$", block.group(1), re.M)) if block else {}
if len(conc) != 2:
    sys.exit("FAIL  ci.yml has no concurrency group with cancel-in-progress, so no push cancels the run it supersedes")

def text(v):
    return "" if v is None else str(v).lower() if isinstance(v, bool) else str(v)

def evaluate(expr, ctx):
    def lookup(path):
        v = ctx
        for key in path.split("."):
            v = v.get(key) if isinstance(v, dict) else None
        return v
    expr = expr.replace("&&", " and ").replace("||", " or ")
    expr = re.sub(r"!(?!=)", " not ", expr)
    expr = re.sub(r"\bgithub\.([A-Za-z_.]+)", r"_g('\1')", expr)
    return eval(expr.strip(), {"__builtins__": {}, "_g": lookup,
        "startsWith": lambda s, p: text(s).lower().startswith(p.lower()),
        "format": lambda t, *a: re.sub(r"\{(\d+)\}", lambda m: text(a[int(m.group(1))]), t)})

def run(event, sha, number=None, title="the bound is checked"):
    ctx = {"workflow": "CI", "event_name": event, "sha": sha, "ref": "refs/heads/main",
           "ref_name": "main", "head_ref": "", "event": {}}
    if number:
        # github.sha is the merge commit, and differs from the head.
        ctx.update(sha="merge-" + sha, ref="refs/pull/%d/merge" % number,
                   ref_name="%d/merge" % number, head_ref="fix/%d" % number)
        ctx["event"] = {"pull_request": {"number": number, "title": title, "head": {"sha": sha}}}
    group, cancel = (re.sub(r"\$\{\{(.*?)\}\}", lambda m: text(evaluate(m.group(1), ctx)), conc[k])
                     for k in ("group", "cancel-in-progress"))
    return group, cancel == "true"

pr = "pull_request"
old, new, other = run(pr, "a", 7), run(pr, "b", 7), run(pr, "c", 8)
red, red_next = run(pr, "a", 7, "red: the bound"), run(pr, "b", 7, "red: the bound")
bad = []
if old[0] != new[0] or not new[1]:
    bad.append("a push does not cancel the pull request's superseded run")
if new[0] == other[0]:
    bad.append("two pull requests share a group, so one cancels the other")
if red[1] or red[0] in (red_next[0], new[0]):
    bad.append("a red: pull request's run can be cancelled or replaced")
for event in ("push", "merge_group"):
    if run(event, "a")[1] or run(event, "a")[0] in (run(event, "b")[0], new[0]):
        bad.append("a %s run can be cancelled or replaced" % event)
if bad:
    sys.exit("\n".join("FAIL  " + b for b in bad))
PY
}

check "${1:-.github/workflows/ci.yml}" || exit 1
[ $# -eq 0 ] || exit 0

broken="$(mktemp)"
trap 'rm -f -- "$broken"' EXIT
fails=0 tried=0
while IFS='|' read -r what edit; do
    sed "$edit" .github/workflows/ci.yml > "$broken"
    if cmp -s .github/workflows/ci.yml "$broken"; then
        echo "FAIL  this changed nothing: $what" >&2; fails=$((fails + 1)); continue
    fi
    check "$broken" >/dev/null 2>&1 && { echo "FAIL  accepted: $what" >&2; fails=$((fails + 1)); }
    tried=$((tried + 1))
done <<'BREAKS'
no group at all|/^concurrency:/d
nothing is cancelled|s/^  cancel-in-progress: .*/  cancel-in-progress: false/
everything is cancelled|s/^  cancel-in-progress: .*/  cancel-in-progress: true/
one group for everything|s/^  group: .*/  group: ci/
a group per commit|s/^  group: .*/  group: ci-${{ github.sha }}/
red: runs share the pull request's group|s/startsWith(github.event.pull_request.title, 'red:') && format/false \&\& format/
BREAKS
[ "$fails" -eq 0 ] || exit 1
echo "superseded-runs-cancelled: $tried breaks caught"
