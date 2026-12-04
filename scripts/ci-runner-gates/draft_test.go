package main

import (
	"strings"
	"testing"
)

const readyWorkflow = `
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
  merge_group:
jobs:
  changes:
    if: github.event_name != 'pull_request' || !github.event.pull_request.draft
    runs-on: x
  test:
    needs: changes
    runs-on: x
  ci-ok:
    if: (github.event_name != 'pull_request' || !github.event.pull_request.draft) && always()
    needs: [changes, test]
    runs-on: x
`

func TestDraftSwitchAccepted(t *testing.T) {
	if fails := checkDraftSwitch("ci.yml", []byte(readyWorkflow)); len(fails) != 0 {
		t.Fatalf("a workflow with the draft switch was refused:\n%s", strings.Join(fails, "\n"))
	}
	closed := "on:\n  pull_request:\n    types: [closed]\njobs:\n  reap:\n    runs-on: x\n"
	if fails := checkDraftSwitch("branch-reap.yml", []byte(closed)); len(fails) != 0 {
		t.Fatalf("a workflow that runs only on close was refused:\n%s", strings.Join(fails, "\n"))
	}
}

func TestDraftSwitchRefusals(t *testing.T) {
	for _, test := range []struct{ name, old, new, want string }{
		{"default types", "    types: [opened, synchronize, reopened, ready_for_review]\n", "", "missing pull_request.types entry ready_for_review"},
		{"no ready_for_review", ", ready_for_review]", "]", "missing pull_request.types entry ready_for_review"},
		{"unguarded first job", "  changes:\n    if: github.event_name != 'pull_request' || !github.event.pull_request.draft\n", "  changes:\n", "job changes needs a draft guard"},
		{"always() without the guard", "    if: (github.event_name != 'pull_request' || !github.event.pull_request.draft) && always()\n", "    if: always()\n", "job ci-ok needs a draft guard"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !strings.Contains(readyWorkflow, test.old) {
				t.Fatalf("fixture does not contain %q", test.old)
			}
			fails := strings.Join(checkDraftSwitch("ci.yml", []byte(strings.Replace(readyWorkflow, test.old, test.new, 1))), "\n")
			if !strings.Contains(fails, test.want) {
				t.Fatalf("want a refusal containing %q, got:\n%s", test.want, fails)
			}
		})
	}
}
