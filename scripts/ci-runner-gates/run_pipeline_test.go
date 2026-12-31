package main

import (
	"strings"
	"testing"
)

const runPipelineWorkflow = `
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review, converted_to_draft, labeled, unlabeled]
  merge_group:
jobs:
  run-pipeline:
    runs-on: x
    outputs:
      run: ${{ steps.decide.outputs.run }}
    steps:
      - id: decide
        env:
          EVENT: ${{ github.event_name }}
          DRAFT: ${{ github.event.pull_request.draft }}
          LABELLED: ${{ contains(github.event.pull_request.labels.*.name, 'run-pipeline:true') }}
        run: |
          run=true
          if [ "$EVENT" = pull_request ] && [ "$DRAFT" = true ] && [ "$LABELLED" != true ]; then
            run=false
          fi
          echo "run=$run" >> "$GITHUB_OUTPUT"
  changes:
    needs: run-pipeline
    if: needs.run-pipeline.outputs.run == 'true'
    runs-on: x
  test:
    needs: [run-pipeline, changes]
    if: needs.run-pipeline.outputs.run == 'true'
    runs-on: x
  ci-ok:
    if: always()
    needs: [run-pipeline, changes, test]
    runs-on: x
    steps:
      - env:
          RUN: ${{ needs.run-pipeline.outputs.run }}
        run: test "$RUN" = true
`

func TestRunPipelineAccepted(t *testing.T) {
	if fails := checkRunPipeline("ci.yml", []byte(runPipelineWorkflow)); len(fails) != 0 {
		t.Fatalf("a workflow with the run-pipeline gate was refused:\n%s", strings.Join(fails, "\n"))
	}
	supersededWorkflow := strings.Replace(runPipelineWorkflow, "    if: always()\n    needs: [run-pipeline, changes, test]",
		"    if: ${{ !(cancelled() && github.event_name == 'pull_request' && !startsWith(github.event.pull_request.title, 'red:')) }}\n    needs: [run-pipeline, changes, test]", 1)
	if fails := checkRunPipeline("ci.yml", []byte(supersededWorkflow)); len(fails) != 0 {
		t.Fatalf("a ci-ok with the exact superseded-run condition was refused:\n%s", strings.Join(fails, "\n"))
	}
	closed := "on:\n  pull_request:\n    types: [closed]\njobs:\n  reap:\n    runs-on: x\n"
	if fails := checkRunPipeline("branch-reap.yml", []byte(closed)); len(fails) != 0 {
		t.Fatalf("a workflow that runs only on close was refused:\n%s", strings.Join(fails, "\n"))
	}
}

func TestRunPipelineRefusals(t *testing.T) {
	for _, test := range []struct{ name, old, new, want string }{
		{"default types", ", converted_to_draft, labeled, unlabeled]", "]", "missing pull_request.types entry converted_to_draft"},
		{"missing label event", ", labeled, unlabeled]", "]", "missing pull_request.types entry labeled"},
		{"ungated job", "  changes:\n    needs: run-pipeline\n    if: needs.run-pipeline.outputs.run == 'true'\n", "  changes:\n    needs: run-pipeline\n", "jobs.changes must need run-pipeline"},
		{"job missing run-pipeline need", "    needs: [run-pipeline, changes]\n", "    needs: changes\n", "jobs.test must need run-pipeline"},
		{"decision runs a draft", "            run=false\n", "            run=true\n", "run-pipeline says run=true for event=pull_request draft=true label=false"},
		{"decision ignores label", " && [ \"$LABELLED\" != true ]", "", "run-pipeline says run=false for event=pull_request draft=true label=true"},
		{"ci-ok uses draft guard", "    if: always()\n    needs: [run-pipeline, changes, test]", "    if: (github.event_name != 'pull_request' || !github.event.pull_request.draft) && always()\n    needs: [run-pipeline, changes, test]", "jobs.ci-ok must carry `if: always()`"},
		{"ci-ok blind to run-pipeline", "          RUN: ${{ needs.run-pipeline.outputs.run }}\n", "", "jobs.ci-ok must need run-pipeline"},
		{"ci-ok respells superseded condition", "    if: always()\n    needs: [run-pipeline, changes, test]", "    if: ${{ !(cancelled() && github.event_name == 'pull_request') }}\n    needs: [run-pipeline, changes, test]", "jobs.ci-ok must carry `if: always()` or the exact superseded-run condition"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !strings.Contains(runPipelineWorkflow, test.old) {
				t.Fatalf("fixture does not contain %q", test.old)
			}
			fails := strings.Join(checkRunPipeline("ci.yml", []byte(strings.Replace(runPipelineWorkflow, test.old, test.new, 1))), "\n")
			if !strings.Contains(fails, test.want) {
				t.Fatalf("want a refusal containing %q, got:\n%s", test.want, fails)
			}
		})
	}
}
