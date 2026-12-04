package main

// The draft switch (the rollout of rust-fs-ext4#723): a draft pull request
// takes no runner, and marking it ready for review starts its full pipeline.
//
// GitHub's default pull_request types are opened, synchronize and reopened,
// so without ready_for_review a draft turned ready starts nothing. And GitHub
// starts a draft's run like any other, so every job that could take a runner
// on its own -- one with no needs, or one whose condition overrides the
// implicit success() so a skipped dependency does not stop it -- must be
// false for a draft. The guard is true on every other event, so push,
// merge_group and workflow_dispatch runs, and the ci-ok they report, are
// unchanged. A workflow that runs only when a pull request closes takes no
// runner while it is a draft, and is left alone.

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// readyPR is false only on a draft pull request.
const readyPR = "github.event_name != 'pull_request' || !github.event.pull_request.draft"

var readyTypes = []string{"opened", "synchronize", "reopened", "ready_for_review"}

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

func checkDraftSwitch(file string, content []byte) []string {
	var wf struct {
		On   yaml.Node      `yaml:"on"`
		Jobs map[string]job `yaml:"jobs"`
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
	for _, want := range readyTypes {
		found := false
		for _, t := range types {
			found = found || t == want
		}
		if !found {
			fails = append(fails, fmt.Sprintf("%s: missing pull_request.types entry %s", file, want))
		}
	}
	for name, j := range wf.Jobs {
		cond := condition(j.If)
		compact := strings.Join(strings.Fields(cond), "")
		overrides := false
		for _, f := range []string{"always()", "cancelled()", "failure()", "success()"} {
			overrides = overrides || strings.Contains(compact, f)
		}
		if (len(needsOf(j.Needs)) == 0 || overrides) && cond != readyPR && !strings.HasPrefix(cond, "("+readyPR+") && ") {
			fails = append(fails, fmt.Sprintf("%s: job %s needs a draft guard: if: %s", file, name, readyPR))
		}
	}
	return fails
}
