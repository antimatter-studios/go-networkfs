package main

// The run-pipeline gate (go-networkfs#172, the owner's decision of 2026-12-17):
// one job decides once whether a pull request's run does the work, and every
// other job reads that answer.
//
// A draft without the label `run-pipeline:true` runs only the decision and
// ci-ok, and ci-ok FAILS, naming why: a skipped required check reads to GitHub
// as passing. The label runs a draft's whole pipeline, so its red commit can be
// shown red; marking it ready runs everything. Every other event -- a ready pull
// request, push, merge_group, workflow_dispatch -- runs everything.
//
// GitHub's default pull_request types are opened, synchronize and reopened, so
// ready_for_review, converted_to_draft and labeled/unlabeled are listed too. A
// workflow that runs only when a pull request closes is left alone.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	runPipelineJob   = "run-pipeline"
	runPipelineGate  = "needs.run-pipeline.outputs.run == 'true'"
	runPipelineLabel = "run-pipeline:true"
)

var runPipelineTypes = []string{
	"opened", "synchronize", "reopened", "ready_for_review",
	"converted_to_draft", "labeled", "unlabeled",
}

type pipelineJob struct {
	If      string            `yaml:"if"`
	Needs   yaml.Node         `yaml:"needs"`
	Outputs map[string]string `yaml:"outputs"`
	Steps   yaml.Node         `yaml:"steps"`
}

type decideStep struct {
	ID  string `yaml:"id"`
	Run string `yaml:"run"`
}

// pullRequestTypes returns the pull_request types a workflow lists ([] for
// GitHub's defaults), and whether it runs on pull requests at all.
func pullRequestTypes(on *yaml.Node) ([]string, bool) {
	switch on.Kind {
	case yaml.ScalarNode:
		return nil, on.Value == "pull_request"
	case yaml.SequenceNode:
		for _, item := range on.Content {
			if item.Value == "pull_request" {
				return nil, true
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(on.Content); i += 2 {
			if on.Content[i].Value != "pull_request" {
				continue
			}
			var trigger struct {
				Types []string `yaml:"types"`
			}
			_ = on.Content[i+1].Decode(&trigger)
			return trigger.Types, true
		}
	}
	return nil, false
}

func allStrings(node *yaml.Node, out *[]string) {
	switch node.Kind {
	case yaml.ScalarNode:
		*out = append(*out, node.Value)
	case yaml.MappingNode:
		for i := 0; i < len(node.Content); i += 2 {
			allStrings(node.Content[i], out)
			allStrings(node.Content[i+1], out)
		}
	case yaml.SequenceNode:
		for _, child := range node.Content {
			allStrings(child, out)
		}
	}
}

// decideRun executes the decide step under bash exactly as the runner does,
// and returns what it wrote as run= for one event.
func decideRun(script, event, draft, labelled string) (string, error) {
	dir, err := os.MkdirTemp("", "ci-runner-decide-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	output := filepath.Join(dir, "output")
	summary := filepath.Join(dir, "summary")
	if err := os.WriteFile(output, nil, 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(summary, nil, 0o600); err != nil {
		return "", err
	}
	cmd := exec.Command("bash", "-e", "-c", script)
	cmd.Env = append(os.Environ(),
		"EVENT="+event, "DRAFT="+draft, "LABELLED="+labelled,
		"GITHUB_OUTPUT="+output, "GITHUB_STEP_SUMMARY="+summary,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("the decide step failed for %s/%s/%s: %v: %s", event, draft, labelled, err, out)
	}
	text, err := os.ReadFile(output)
	if err != nil {
		return "", err
	}
	got := ""
	for _, line := range strings.Split(string(text), "\n") {
		if strings.HasPrefix(line, "run=") {
			got = strings.TrimPrefix(line, "run=")
		}
	}
	return got, nil
}

func checkRunPipeline(file string, content []byte) []string {
	var wf struct {
		On   yaml.Node              `yaml:"on"`
		Jobs map[string]pipelineJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(content, &wf); err != nil {
		return []string{fmt.Sprintf("%s: %v", file, err)}
	}
	types, onPR := pullRequestTypes(&wf.On)
	if !onPR {
		return nil
	}
	closedOnly := len(types) > 0
	for _, t := range types {
		closedOnly = closedOnly && t == "closed"
	}
	if closedOnly {
		return nil
	}
	var fails []string
	fail := func(format string, args ...any) {
		fails = append(fails, fmt.Sprintf("%s: ", file)+fmt.Sprintf(format, args...))
	}
	for _, want := range runPipelineTypes {
		found := false
		for _, t := range types {
			found = found || t == want
		}
		if !found {
			fail("missing pull_request.types entry %s", want)
		}
	}
	gate, ok := wf.Jobs[runPipelineJob]
	if !ok {
		fail("no %s job decides whether the run does the work", runPipelineJob)
		return fails
	}
	gateNeeds := needsOf(gate.Needs)
	allowed := len(gateNeeds) == 0 || (len(gateNeeds) == 1 && gateNeeds[0] == runPipelineJob+"-gate")
	if condition(gate.If) != "" || !allowed {
		fail("jobs.%s must run on every event, with no `if:` and no `needs:` except its own gate", runPipelineJob)
	}
	if !strings.Contains(gate.Outputs["run"], "steps.decide.outputs.run") {
		fail("jobs.%s must publish outputs.run from its `decide` step", runPipelineJob)
	}
	var steps []decideStep
	if err := gate.Steps.Decode(&steps); err != nil {
		fail("jobs.%s steps: %v", runPipelineJob, err)
	}
	var script string
	for _, step := range steps {
		if step.ID == "decide" {
			script = step.Run
		}
	}
	var stringsIn []string
	allStrings(&gate.Steps, &stringsIn)
	labelled := false
	for _, s := range stringsIn {
		labelled = labelled || strings.Contains(s, runPipelineLabel)
	}
	if !labelled {
		fail("jobs.%s does not read the label %s", runPipelineJob, runPipelineLabel)
	}
	if script == "" {
		fail("jobs.%s has no `decide` step", runPipelineJob)
	} else {
		for _, test := range []struct{ event, draft, label, want string }{
			{"pull_request", "true", "false", "false"},
			{"pull_request", "true", "true", "true"},
			{"pull_request", "false", "false", "true"},
			{"push", "", "false", "true"},
			{"merge_group", "", "false", "true"},
			{"workflow_dispatch", "", "false", "true"},
		} {
			got, err := decideRun(script, test.event, test.draft, test.label)
			if err != nil {
				fail("%v", err)
				continue
			}
			if got != test.want {
				fail("%s says run=%s for event=%s draft=%s label=%s; it should say %s",
					runPipelineJob, got, test.event, test.draft, test.label, test.want)
			}
		}
	}
	for name, j := range wf.Jobs {
		if name == runPipelineJob || name == runPipelineJob+"-gate" {
			continue
		}
		needs := needsOf(j.Needs)
		cond := condition(j.If)
		if name == "ci-ok" {
			var text []string
			allStrings(&j.Steps, &text)
			all := strings.Join(text, "\n")
			needsRun := false
			for _, n := range needs {
				needsRun = needsRun || n == runPipelineJob
			}
			if !needsRun || !strings.Contains(all, "needs.run-pipeline.outputs.run") {
				fail("jobs.ci-ok must need %s and fail when it did not run the pipeline", runPipelineJob)
			}
			if cond != "always()" && cond != supersededPR {
				fail("jobs.ci-ok must carry `if: always()` or the exact superseded-run condition, not %q", cond)
			}
			if strings.Contains(all, "github.event.pull_request.draft") {
				fail("jobs.ci-ok is skipped on a draft; a skipped required check reads as passing")
			}
			continue
		}
		needsRun := false
		for _, n := range needs {
			needsRun = needsRun || n == runPipelineJob
		}
		gated := cond == runPipelineGate ||
			strings.HasPrefix(cond, runPipelineGate+" && ") ||
			strings.HasPrefix(cond, "("+runPipelineGate+") && ")
		if !needsRun || !gated {
			fail("jobs.%s must need %s and carry `if: %s` (or `(%s) && ...`)", name, runPipelineJob, runPipelineGate, runPipelineGate)
		}
	}
	return fails
}
