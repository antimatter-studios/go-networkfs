package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

type sample struct {
	RunID   int64 `json:"run_id"`
	Seconds int   `json:"seconds"`
}

type budget struct {
	Samples                map[string][]sample `json:"samples"`
	Provisional            bool                `json:"provisional,omitempty"`
	ReusableWorkflow       string              `json:"reusable_workflow,omitempty"`
	ReusableTimeoutMinutes int                 `json:"reusable_timeout_minutes,omitempty"`
	Gate                   bool                `json:"gate,omitempty"`
	Temporary              *temporary          `json:"temporary,omitempty"`
	Decision               *ownerDecision      `json:"owner_decision,omitempty"`
}

// temporary is a limit above the measured one, until a whole run is measured: a job cut
// at its limit never gives the successful run that would raise it.
type temporary struct {
	Minutes int    `json:"minutes"`
	Reason  string `json:"reason"`
	Remove  string `json:"remove"`
}

// ownerDecision is a limit the owner has explicitly set above the measured budget.
type ownerDecision struct {
	Minutes int    `json:"minutes"`
	Reason  string `json:"reason"`
}

// The only entry that may have a temporary limit, and its minutes.
const (
	temporaryWorkflow = "ci.yml"
	temporaryJob      = "integration"
	temporaryMinutes  = 15
	// Word for word as approved: another text is another exception.
	temporaryReason = "To measure one whole run on a busy homelab: runs 46964417627 and 46977819182 were healthy and were cut at 7 minutes, after 300 and 320 s of server start."
	temporaryRemove = "When the integration job of a run of main, or of a pull request based on it, has concluded success on a homelab-linux-x64 runner after pull request 158 merged: the follow-up commit removes this entry and temporaryJob's exception in scripts/ci-job-budgets/main.go, and records that run's ID and seconds in the samples here and in approvedSamples."
)

// The one owner-decided limit above the measured budget.
const (
	decisionWorkflow = "ci.yml"
	decisionJob      = "test-macos"
	decisionMinutes  = 10
	// Word for word as approved: another text is another decision.
	decisionReason = "The owner's decision: the test (macos-latest) timeout is raised from 5 to 10 minutes."
)

// The reviewed measurements of that job, with the temporary limit and after it: retiring
// the limit with other measurements is a change here, for review.
var approvedSamples = map[string][]sample{
	"integration (containerised)": {
		{RunID: 43876553785, Seconds: 273},
		{RunID: 43876635012, Seconds: 107},
		{RunID: 43876356114, Seconds: 145},
		{RunID: 43876356505, Seconds: 120},
		{RunID: 43876356047, Seconds: 136},
		{RunID: 43876616534, Seconds: 146},
		{RunID: 43876635080, Seconds: 152},
		{RunID: 43876563881, Seconds: 144},
		{RunID: 43876671533, Seconds: 163},
		{RunID: 43876357988, Seconds: 150},
	},
	"integration (containerised, homelab-linux-x64)": {
		{RunID: 46712822745, Seconds: 279},
		{RunID: 46696199277, Seconds: 264},
		{RunID: 46691129448, Seconds: 257},
	},
}

type evidence struct {
	MeasuredAt string                       `json:"measured_at"`
	Method     string                       `json:"method"`
	Workflows  map[string]map[string]budget `json:"workflows"`
}

type workflowJob struct {
	Timeout int    `yaml:"timeout-minutes"`
	Uses    string `yaml:"uses"`
	RunsOn  string `yaml:"runs-on"`
}

func minutes(entry budget) (int, error) {
	if entry.Provisional {
		if len(entry.Samples) != 0 {
			return 0, fmt.Errorf("provisional budgets must not contain measurements")
		}
		return 5, nil
	}
	if len(entry.Samples) == 0 {
		return 0, fmt.Errorf("missing successful runtime measurements")
	}
	result := 5
	for variant, samples := range entry.Samples {
		if len(samples) == 0 {
			return 0, fmt.Errorf("%s: empty runtime measurements", variant)
		}
		var total float64
		for _, measurement := range samples {
			if measurement.Seconds < 0 || measurement.RunID <= 0 {
				return 0, fmt.Errorf("%s: invalid runtime measurement", variant)
			}
			total += float64(measurement.Seconds)
		}
		required := int(math.Ceil(total / float64(len(samples)) * 1.5 / 60))
		if required > result {
			result = required
		}
	}
	if result > 360 {
		return 0, fmt.Errorf("calculated budget exceeds GitHub's 360-minute job limit")
	}
	return result, nil
}

// gateRunner is the runner gate's own label. A gate job there runs one
// `runner-gate pick` and nothing else, and the gate's design fixes its limit
// at one minute: it is a contract with the runner host, not a measured
// workload, so it is recorded as `"gate": true` rather than as samples.
const gateRunner = "antimatter-vps-gate"

func checkGate(job workflowJob, entry budget) error {
	if entry.Provisional || len(entry.Samples) != 0 || entry.ReusableWorkflow != "" || entry.ReusableTimeoutMinutes != 0 {
		return fmt.Errorf("a gate job's budget is fixed at one minute and carries no measurements")
	}
	if job.RunsOn != gateRunner {
		return fmt.Errorf("only a job on %s has a gate budget, not one on %q", gateRunner, job.RunsOn)
	}
	if job.Timeout != 1 {
		return fmt.Errorf("timeout-minutes is %d; a gate job's budget is 1", job.Timeout)
	}
	return nil
}

// checkEntry checks one job by its own name: only the one named job may be temporary,
// and only the named owner decision may exceed the measured budget.
func checkEntry(root, workflow, name string, job workflowJob, entry budget) error {
	named := workflow == temporaryWorkflow && name == temporaryJob
	if named && !reflect.DeepEqual(entry.Samples, approvedSamples) {
		return fmt.Errorf("its measurements are not the reviewed ones in approvedSamples")
	}
	if entry.Temporary != nil && entry.Decision != nil {
		return fmt.Errorf("a job has a temporary limit or an owner decision, not both")
	}
	if entry.Decision != nil {
		return checkOwnerDecision(workflow, name, job, entry)
	}
	if entry.Temporary == nil {
		return checkJob(root, job, entry)
	}
	if !named {
		return fmt.Errorf("only %s job %s may have a temporary limit", temporaryWorkflow, temporaryJob)
	}
	if entry.Gate || entry.Provisional || entry.ReusableWorkflow != "" || entry.ReusableTimeoutMinutes != 0 ||
		job.Uses != "" || job.RunsOn == gateRunner {
		return fmt.Errorf("a temporary limit is for an ordinary, measured job")
	}
	if _, err := minutes(entry); err != nil {
		return err
	}
	if entry.Temporary.Reason != temporaryReason || entry.Temporary.Remove != temporaryRemove {
		return fmt.Errorf("a temporary limit gives its approved reason and removal, word for word")
	}
	if entry.Temporary.Minutes != temporaryMinutes || job.Timeout != temporaryMinutes {
		return fmt.Errorf("the temporary limit is %d minutes, in the workflow and in the evidence", temporaryMinutes)
	}
	return nil
}

// checkOwnerDecision checks the one limit the owner raised above its measured budget.
func checkOwnerDecision(workflow, name string, job workflowJob, entry budget) error {
	if workflow != decisionWorkflow || name != decisionJob {
		return fmt.Errorf("only %s job %s may have an owner decision", decisionWorkflow, decisionJob)
	}
	if entry.Gate || entry.Provisional || entry.ReusableWorkflow != "" || entry.ReusableTimeoutMinutes != 0 ||
		job.Uses != "" || job.RunsOn == gateRunner {
		return fmt.Errorf("an owner decision is for an ordinary, measured job")
	}
	if _, err := minutes(entry); err != nil {
		return err
	}
	if entry.Decision.Reason != decisionReason {
		return fmt.Errorf("an owner decision gives its approved reason, word for word")
	}
	if entry.Decision.Minutes != decisionMinutes || job.Timeout != decisionMinutes {
		return fmt.Errorf("the owner decision is %d minutes, in the workflow and in the evidence", decisionMinutes)
	}
	return nil
}

func checkJob(root string, job workflowJob, entry budget) error {
	if entry.Gate {
		return checkGate(job, entry)
	}
	if job.RunsOn == gateRunner {
		return fmt.Errorf("a job on %s is a gate job: record it as \"gate\": true", gateRunner)
	}
	expected, err := minutes(entry)
	if err != nil {
		return err
	}
	if strings.HasPrefix(job.Uses, "./") {
		return checkLocalReusable(root, job, entry, expected)
	}
	if job.Uses != "" {
		if !regexp.MustCompile(`@[a-f0-9]{40}$`).MatchString(job.Uses) || job.Uses != entry.ReusableWorkflow {
			return fmt.Errorf("reusable workflow must match its verified, SHA-pinned budget evidence")
		}
		if job.Timeout != 0 || entry.ReusableTimeoutMinutes != expected {
			return fmt.Errorf("reusable workflow must enforce %d minutes in its called job, not the caller", expected)
		}
		return nil
	}
	if entry.ReusableWorkflow != "" || entry.ReusableTimeoutMinutes != 0 {
		return fmt.Errorf("ordinary job has stale reusable-workflow evidence")
	}
	if job.Timeout != expected {
		return fmt.Errorf("timeout-minutes is %d; measured budget requires %d", job.Timeout, expected)
	}
	return nil
}

// checkLocalReusable verifies a reusable workflow in this repository, `uses:
// ./.github/workflows/<file>.yml`. There is no commit to pin across
// repositories: the callee is the caller's own commit, so the reference in the
// evidence is the path and the limit is verified by reading that file here.
// Every job it defines is called, and each must enforce the same budget.
func checkLocalReusable(root string, job workflowJob, entry budget, expected int) error {
	if job.Timeout != 0 {
		return fmt.Errorf("reusable workflow must enforce %d minutes in its called job, not the caller", expected)
	}
	if job.Uses != entry.ReusableWorkflow || entry.ReusableTimeoutMinutes != expected {
		return fmt.Errorf("reusable workflow must match its verified budget evidence, %d minutes in the called job", expected)
	}
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(job.Uses, "./"))))
	if err != nil {
		return fmt.Errorf("reusable workflow %s: %w", job.Uses, err)
	}
	called, err := readJobs(content)
	if err != nil {
		return fmt.Errorf("%s: %w", job.Uses, err)
	}
	if len(called) == 0 {
		return fmt.Errorf("%s: no jobs found", job.Uses)
	}
	for name, calledJob := range called {
		if calledJob.Uses != "" {
			return fmt.Errorf("%s job %s: a nested reusable workflow is not verified", job.Uses, name)
		}
		if calledJob.Timeout != expected {
			return fmt.Errorf("%s job %s: timeout-minutes is %d; measured budget requires %d", job.Uses, name, calledJob.Timeout, expected)
		}
	}
	return nil
}

// readEvidence reads the evidence, and refuses a key that is there twice: the last one
// would count, without a word.
func readEvidence(content []byte) (evidence, error) {
	var recorded evidence
	if err := json.Unmarshal(content, &recorded); err != nil {
		return evidence{}, err
	}
	return recorded, uniqueKeys(json.NewDecoder(bytes.NewReader(content)))
}

// uniqueKeys reads one value. Field names match whatever their letters' case, so do these.
func uniqueKeys(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, nested := token.(json.Delim)
	if !nested {
		return nil
	}
	var keys []string
	for decoder.More() {
		if delim == '{' {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := token.(string)
			if !ok {
				return fmt.Errorf("a key is %v, not text", token)
			}
			for _, other := range keys {
				if strings.EqualFold(key, other) {
					return fmt.Errorf("the key %q is there twice", key)
				}
			}
			keys = append(keys, key)
		}
		if err := uniqueKeys(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func check(root string) (int, error) {
	content, err := os.ReadFile(filepath.Join(root, ".github", "job-budgets.json"))
	if err != nil {
		return 0, err
	}
	recorded, err := readEvidence(content)
	if err != nil {
		return 0, err
	}
	paths, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*"))
	if err != nil {
		return 0, err
	}
	checked := 0
	for _, path := range paths {
		if !strings.HasSuffix(path, ".yml") && !strings.HasSuffix(path, ".yaml") {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return checked, err
		}
		jobs, err := readJobs(content)
		if err != nil {
			return checked, fmt.Errorf("%s: %w", path, err)
		}
		name := filepath.Base(path)
		workflowName := name
		entries := recorded.Workflows[name]
		if len(jobs) == 0 {
			return checked, fmt.Errorf("%s: no jobs found", name)
		}
		for name, job := range jobs {
			entry, exists := entries[name]
			if !exists {
				return checked, fmt.Errorf("%s job %s: missing budget evidence", path, name)
			}
			if err := checkEntry(root, workflowName, name, job, entry); err != nil {
				return checked, fmt.Errorf("%s job %s: %w", path, name, err)
			}
			delete(entries, name)
			checked++
		}
		if len(entries) != 0 {
			return checked, fmt.Errorf("%s: budget evidence names nonexistent jobs", name)
		}
		delete(recorded.Workflows, name)
	}
	if checked == 0 || len(recorded.Workflows) != 0 {
		return checked, fmt.Errorf("no workflow jobs found, or evidence names nonexistent workflows")
	}
	return checked, nil
}

func main() {
	checked, err := check(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "ci-job-budgets:", err)
		os.Exit(1)
	}
	fmt.Printf("ci-job-budgets: %d jobs have measured timeout budgets\n", checked)
}

// readJobs reads a workflow's jobs. A second document would go unchecked.
func readJobs(content []byte) (map[string]workflowJob, error) {
	var workflow struct {
		Jobs map[string]workflowJob `yaml:"jobs"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	if err := decoder.Decode(&workflow); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(yaml.Node)); err != io.EOF {
		return nil, fmt.Errorf("more than one document in the file")
	}
	return workflow.Jobs, nil
}
