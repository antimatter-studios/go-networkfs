package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestMinutes(t *testing.T) {
	for _, test := range []struct {
		name     string
		entry    budget
		expected int
		invalid  bool
	}{
		{name: "minimum", entry: measured(100, 120), expected: 5},
		{name: "exact boundary", entry: measured(200), expected: 5},
		{name: "round up", entry: measured(201), expected: 6},
		{name: "average not maximum", entry: measured(100, 300), expected: 5},
		{name: "fuzz", entry: measured(2428), expected: 61},
		{name: "matrix maximum", entry: budget{Samples: map[string][]sample{"linux": {{RunID: 1, Seconds: 100}}, "macos": {{RunID: 2, Seconds: 400}}}}, expected: 10},
		{name: "provisional", entry: budget{Provisional: true}, expected: 5},
		{name: "provisional with samples", entry: budget{Provisional: true, Samples: measured(100).Samples}, invalid: true},
		{name: "missing", invalid: true},
		{name: "empty variant", entry: budget{Samples: map[string][]sample{"linux": {}}}, invalid: true},
		{name: "negative", entry: measured(-1), invalid: true},
		{name: "missing source", entry: budget{Samples: map[string][]sample{"linux": {{Seconds: 20}}}}, invalid: true},
		{name: "platform limit", entry: measured(14401), invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			actual, err := minutes(test.entry)
			if (err != nil) != test.invalid || actual != test.expected {
				t.Fatalf("minutes = %d, %v; want %d, invalid=%v", actual, err, test.expected, test.invalid)
			}
		})
	}
}

func measured(seconds ...int) budget {
	samples := make([]sample, len(seconds))
	for index, duration := range seconds {
		samples[index] = sample{RunID: int64(index + 1), Seconds: duration}
	}
	return budget{Samples: map[string][]sample{"default": samples}}
}

func TestCheckJob(t *testing.T) {
	pinned := "owner/core/.github/workflows/reap.yml@17e99aad9186bf14dbc78987ebc341a4810c19e0"
	reusable := measured(10)
	reusable.ReusableWorkflow = pinned
	reusable.ReusableTimeoutMinutes = 5
	local := "./.github/workflows/runner-pick.yml"
	localReusable := measured(10)
	localReusable.ReusableWorkflow = local
	localReusable.ReusableTimeoutMinutes = 5
	bounded := "jobs:\n  pick:\n    timeout-minutes: 5\n"
	for _, test := range []struct {
		name    string
		job     workflowJob
		entry   budget
		called  string
		invalid bool
	}{
		{name: "bounded", job: workflowJob{Timeout: 5}, entry: measured(100)},
		{name: "missing timeout", entry: measured(100), invalid: true},
		{name: "inflated timeout", job: workflowJob{Timeout: 60}, entry: measured(100), invalid: true},
		{name: "bad evidence", job: workflowJob{Timeout: 5}, invalid: true},
		{name: "pinned reusable", job: workflowJob{Uses: pinned}, entry: reusable},
		{name: "unpinned reusable", job: workflowJob{Uses: "owner/core/.github/workflows/reap.yml@main"}, entry: reusable, invalid: true},
		{name: "changed reusable", job: workflowJob{Uses: "other/" + pinned}, entry: reusable, invalid: true},
		{name: "caller timeout", job: workflowJob{Uses: pinned, Timeout: 5}, entry: reusable, invalid: true},
		{name: "stale reusable", job: workflowJob{Timeout: 5}, entry: reusable, invalid: true},
		{name: "local reusable", job: workflowJob{Uses: local}, entry: localReusable, called: bounded},
		{name: "local reusable renamed", job: workflowJob{Uses: "./.github/workflows/other.yml"}, entry: localReusable, called: bounded, invalid: true},
		{name: "local reusable unbounded callee", job: workflowJob{Uses: local}, entry: localReusable, called: "jobs:\n  pick: {}\n", invalid: true},
		{name: "local reusable inflated callee", job: workflowJob{Uses: local}, entry: localReusable, called: "jobs:\n  pick:\n    timeout-minutes: 30\n", invalid: true},
		{name: "local reusable nested", job: workflowJob{Uses: local}, entry: localReusable, called: "jobs:\n  pick:\n    uses: ./.github/workflows/other.yml\n", invalid: true},
		{name: "local reusable missing callee", job: workflowJob{Uses: local}, entry: localReusable, invalid: true},
		{name: "local reusable caller timeout", job: workflowJob{Uses: local, Timeout: 5}, entry: localReusable, called: bounded, invalid: true},
		{name: "local reusable unrecorded", job: workflowJob{Uses: local}, entry: measured(10), called: bounded, invalid: true},
		{name: "gate", job: workflowJob{Timeout: 1, RunsOn: "antimatter-vps-gate"}, entry: budget{Gate: true}},
		{name: "gate given a measured budget", job: workflowJob{Timeout: 1, RunsOn: "antimatter-vps-gate"}, entry: measured(3), invalid: true},
		{name: "gate timeout widened", job: workflowJob{Timeout: 5, RunsOn: "antimatter-vps-gate"}, entry: budget{Gate: true}, invalid: true},
		{name: "gate budget on a hosted job", job: workflowJob{Timeout: 1, RunsOn: "ubuntu-24.04"}, entry: budget{Gate: true}, invalid: true},
		{name: "gate budget with samples", job: workflowJob{Timeout: 1, RunsOn: "antimatter-vps-gate"}, entry: budget{Gate: true, Samples: measured(3).Samples}, invalid: true},
		{name: "gate budget provisional", job: workflowJob{Timeout: 1, RunsOn: "antimatter-vps-gate"}, entry: budget{Gate: true, Provisional: true}, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			workflows := filepath.Join(root, ".github", "workflows")
			if err := os.MkdirAll(workflows, 0o755); err != nil {
				t.Fatal(err)
			}
			if test.called != "" {
				if err := os.WriteFile(filepath.Join(workflows, "runner-pick.yml"), []byte(test.called), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := checkJob(root, test.job, test.entry); (err != nil) != test.invalid {
				t.Fatalf("checkJob = %v; invalid=%v", err, test.invalid)
			}
		})
	}
}

func localEntry(path string) budget {
	entry := measured(10)
	entry.ReusableWorkflow = path
	entry.ReusableTimeoutMinutes = 5
	return entry
}

func TestCheckWorkflows(t *testing.T) {
	for _, test := range []struct {
		name    string
		files   map[string]string
		entries map[string]map[string]budget
		invalid bool
	}{
		{name: "all extensions", files: map[string]string{"ci.yml": "jobs:\n  test:\n    timeout-minutes: 5\n", "nightly.yaml": "jobs:\n  fuzz:\n    timeout-minutes: 5\n"}, entries: map[string]map[string]budget{"ci.yml": {"test": measured(10)}, "nightly.yaml": {"fuzz": measured(10)}}},
		{name: "step timeout not job timeout", files: map[string]string{"ci.yml": "jobs:\n  test:\n    steps:\n      - timeout-minutes: 5\n"}, entries: map[string]map[string]budget{"ci.yml": {"test": measured(10)}}, invalid: true},
		{name: "new job", files: map[string]string{"ci.yml": "jobs:\n  test:\n    timeout-minutes: 5\n"}, invalid: true},
		{name: "stale job", files: map[string]string{"ci.yml": "jobs:\n  test:\n    timeout-minutes: 5\n"}, entries: map[string]map[string]budget{"ci.yml": {"test": measured(10), "removed": measured(10)}}, invalid: true},
		{name: "stale workflow", files: map[string]string{"ci.yml": "jobs:\n  test:\n    timeout-minutes: 5\n"}, entries: map[string]map[string]budget{"ci.yml": {"test": measured(10)}, "removed.yml": {}}, invalid: true},
		{name: "no jobs", files: map[string]string{"ci.yml": "jobs: {}"}, invalid: true},
		{name: "no workflows", invalid: true},
		{name: "expression timeout", files: map[string]string{"ci.yml": "jobs:\n  test:\n    timeout-minutes: ${{ matrix.timeout }}\n"}, invalid: true},
		{name: "invalid yaml", files: map[string]string{"ci.yml": "jobs: ["}, invalid: true},
		{name: "local reusable workflow", files: map[string]string{"ci.yml": "jobs:\n  pick:\n    uses: ./.github/workflows/reuse.yml\n  test:\n    timeout-minutes: 5\n", "reuse.yml": "jobs:\n  pick:\n    timeout-minutes: 5\n"}, entries: map[string]map[string]budget{"ci.yml": {"pick": localEntry("./.github/workflows/reuse.yml"), "test": measured(10)}, "reuse.yml": {"pick": measured(10)}}},
		{name: "local reusable workflow unbounded", files: map[string]string{"ci.yml": "jobs:\n  pick:\n    uses: ./.github/workflows/reuse.yml\n", "reuse.yml": "jobs:\n  pick: {}\n"}, entries: map[string]map[string]budget{"ci.yml": {"pick": localEntry("./.github/workflows/reuse.yml")}, "reuse.yml": {"pick": measured(10)}}, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			workflows := filepath.Join(root, ".github", "workflows")
			if err := os.MkdirAll(workflows, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, content := range test.files {
				if err := os.WriteFile(filepath.Join(workflows, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			content, err := json.Marshal(evidence{Workflows: test.entries})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".github", "job-budgets.json"), content, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := check(root); (err != nil) != test.invalid {
				t.Fatalf("check = %v; invalid=%v", err, test.invalid)
			}
		})
	}
}

// The one exception: this job, these minutes, with a reason and its removal named.
func TestCheckTemporary(t *testing.T) {
	marked := func(change func(*budget)) budget {
		entry := budget{Samples: map[string][]sample{}}
		for variant, samples := range approvedSamples {
			entry.Samples[variant] = append([]sample(nil), samples...)
		}
		entry.Temporary = &temporary{Minutes: 15, Reason: temporaryReason, Remove: temporaryRemove}
		if change != nil {
			change(&entry)
		}
		return entry
	}
	job := workflowJob{Timeout: 15, RunsOn: "any"}
	for _, test := range []struct {
		name          string
		workflow, job string
		given         workflowJob
		entry         budget
		invalid       bool
	}{
		{name: "the marked job", workflow: "ci.yml", job: "integration", given: job, entry: marked(nil)},
		{name: "another job", workflow: "ci.yml", job: "lint", given: job, entry: marked(nil), invalid: true},
		{name: "another workflow", workflow: "fuzz.yml", job: "integration", given: job, entry: marked(nil), invalid: true},
		{name: "a longer timeout", workflow: "ci.yml", job: "integration", given: workflowJob{Timeout: 16}, entry: marked(nil), invalid: true},
		{name: "no timeout", workflow: "ci.yml", job: "integration", entry: marked(nil), invalid: true},
		{name: "other minutes", workflow: "ci.yml", job: "integration", given: workflowJob{Timeout: 60}, entry: marked(func(b *budget) { b.Temporary.Minutes = 60 }), invalid: true},
		{name: "another reason", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Temporary.Reason = "x" }), invalid: true},
		{name: "another removal", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Temporary.Remove = "some day" }), invalid: true},
		{name: "marker removed, made-up run", workflow: "ci.yml", job: "integration", given: job, entry: measured(600), invalid: true},
		{name: "marker removed, 15 minutes kept", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Temporary = nil }), invalid: true},
		{name: "marker removed, made-up run, its limit", workflow: "ci.yml", job: "integration", given: workflowJob{Timeout: 7}, entry: measured(273), invalid: true},
		{name: "no reason", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Temporary.Reason = " " }), invalid: true},
		{name: "no removal", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Temporary.Remove = "" }), invalid: true},
		{name: "no measurements", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Samples = nil }), invalid: true},
		{name: "other measurements", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Samples = measured(273).Samples }), invalid: true},
		{name: "a measurement less", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) {
			b.Samples["integration (containerised)"] = b.Samples["integration (containerised)"][1:]
		}), invalid: true},
		{name: "a run changed", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Samples["integration (containerised)"][0].RunID = 1 }), invalid: true},
		{name: "its seconds changed", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Samples["integration (containerised)"][0].Seconds++ }), invalid: true},
		{name: "a variant less", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { delete(b.Samples, "integration (containerised, homelab-linux-x64)") }), invalid: true},
		{name: "a variant more", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Samples["other"] = []sample{{RunID: 1, Seconds: 1}} }), invalid: true},
		{name: "provisional", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Samples = nil; b.Provisional = true }), invalid: true},
		{name: "a gate", workflow: "ci.yml", job: "integration", given: job, entry: marked(func(b *budget) { b.Gate = true }), invalid: true},
		{name: "on the gate's runner", workflow: "ci.yml", job: "integration", given: workflowJob{Timeout: 15, RunsOn: gateRunner}, entry: marked(nil), invalid: true},
		{name: "reusable", workflow: "ci.yml", job: "integration", given: workflowJob{Timeout: 15, Uses: "./x.yml"}, entry: marked(nil), invalid: true},
		{name: "not marked", workflow: "ci.yml", job: "integration", given: job, entry: measured(273), invalid: true},
		{name: "not marked, as measured", workflow: "ci.yml", job: "integration", given: workflowJob{Timeout: 7}, entry: marked(func(b *budget) { b.Temporary = nil })},
		{name: "another job, as measured", workflow: "ci.yml", job: "lint", given: workflowJob{Timeout: 7}, entry: measured(273)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := checkEntry(t.TempDir(), test.workflow, test.job, test.given, test.entry); (err != nil) != test.invalid {
				t.Fatalf("checkEntry = %v; invalid=%v", err, test.invalid)
			}
		})
	}
}

// The owner's one decision: this job, these minutes, with the approved reason.
func TestCheckOwnerDecision(t *testing.T) {
	decided := func(change func(*budget)) budget {
		entry := measured(97)
		entry.Decision = &ownerDecision{Minutes: 10, Reason: decisionReason}
		if change != nil {
			change(&entry)
		}
		return entry
	}
	job := workflowJob{Timeout: 10, RunsOn: "any"}
	for _, test := range []struct {
		name          string
		workflow, job string
		given         workflowJob
		entry         budget
		invalid       bool
	}{
		{name: "the decided job", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(nil)},
		{name: "another job", workflow: "ci.yml", job: "lint", given: job, entry: decided(nil), invalid: true},
		{name: "the temporary job", workflow: "ci.yml", job: "integration", given: job, entry: decided(nil), invalid: true},
		{name: "another workflow", workflow: "fuzz.yml", job: "test-macos", given: job, entry: decided(nil), invalid: true},
		{name: "a longer timeout", workflow: "ci.yml", job: "test-macos", given: workflowJob{Timeout: 11}, entry: decided(nil), invalid: true},
		{name: "no timeout", workflow: "ci.yml", job: "test-macos", entry: decided(nil), invalid: true},
		{name: "other minutes", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(func(b *budget) { b.Decision.Minutes = 60 }), invalid: true},
		{name: "another reason", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(func(b *budget) { b.Decision.Reason = "x" }), invalid: true},
		{name: "no reason", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(func(b *budget) { b.Decision.Reason = " " }), invalid: true},
		{name: "no measurements", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(func(b *budget) { b.Samples = nil }), invalid: true},
		{name: "provisional", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(func(b *budget) { b.Samples = nil; b.Provisional = true }), invalid: true},
		{name: "a gate", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(func(b *budget) { b.Gate = true }), invalid: true},
		{name: "on the gate's runner", workflow: "ci.yml", job: "test-macos", given: workflowJob{Timeout: 10, RunsOn: gateRunner}, entry: decided(nil), invalid: true},
		{name: "reusable", workflow: "ci.yml", job: "test-macos", given: workflowJob{Timeout: 10, Uses: "./x.yml"}, entry: decided(nil), invalid: true},
		{name: "both limits", workflow: "ci.yml", job: "test-macos", given: job, entry: decided(func(b *budget) {
			b.Temporary = &temporary{Minutes: 15, Reason: temporaryReason, Remove: temporaryRemove}
		}), invalid: true},
		{name: "not marked", workflow: "ci.yml", job: "test-macos", given: job, entry: measured(97), invalid: true},
		{name: "not marked, as measured", workflow: "ci.yml", job: "test-macos", given: workflowJob{Timeout: 5}, entry: measured(97)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := checkEntry(t.TempDir(), test.workflow, test.job, test.given, test.entry); (err != nil) != test.invalid {
				t.Fatalf("checkEntry = %v; invalid=%v", err, test.invalid)
			}
		})
	}
}

// This repository's evidence marks only the approved owner decision.
func TestOnlyOneOwnerDecision(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", ".github", "job-budgets.json"))
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := readEvidence(content)
	if err != nil {
		t.Fatal(err)
	}
	for workflow, entries := range recorded.Workflows {
		for job, entry := range entries {
			if entry.Decision != nil && workflow+"/"+job != "ci.yml/test-macos" {
				t.Errorf("%s/%s has an owner decision", workflow, job)
			}
		}
	}
}

// This repository's evidence marks no other entry.
func TestOnlyOneTemporaryEntry(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", ".github", "job-budgets.json"))
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := readEvidence(content)
	if err != nil {
		t.Fatal(err)
	}
	for workflow, entries := range recorded.Workflows {
		for job, entry := range entries {
			if entry.Temporary != nil && workflow+"/"+job != "ci.yml/integration" {
				t.Errorf("%s/%s has a temporary limit", workflow, job)
			}
		}
	}
}

// A second key of the same name hides the first from the checks, and from a reader.
func TestReadEvidenceRefusesDuplicateKeys(t *testing.T) {
	for _, test := range []struct {
		name, content string
		invalid       bool
	}{
		{name: "none", content: `{"workflows": {"ci.yml": {"a": {"samples": {"x": [{"run_id": 1, "seconds": 2}, {"run_id": 2, "seconds": 2}]}}, "b": {"gate": true}}}}`},
		{name: "temporary", content: `{"workflows": {"ci.yml": {"integration": {"temporary": {"minutes": 15}, "temporary": {"minutes": 60}}}}}`, invalid: true},
		{name: "temporary in other letters", content: `{"workflows": {"ci.yml": {"integration": {"temporary": {"minutes": 15}, "Temporary": {"minutes": 60}}}}}`, invalid: true},
		{name: "a job", content: `{"workflows": {"ci.yml": {"integration": {"gate": true}, "integration": {}}}}`, invalid: true},
		{name: "a workflow", content: `{"workflows": {"ci.yml": {}, "ci.yml": {}}}`, invalid: true},
		{name: "an escaped spelling", content: `{"workflows": {"ci.yml": {"integration": {}, "integratio\u006e": {}}}}`, invalid: true},
		{name: "a run's seconds", content: `{"workflows": {"ci.yml": {"a": {"samples": {"x": [{"run_id": 1, "seconds": 2, "seconds": 3}]}}}}}`, invalid: true},
		{name: "a key nobody reads", content: `{"note": 1, "note": 2}`, invalid: true},
		{name: "not JSON", content: `{`, invalid: true},
		{name: "two documents", content: `{} {}`, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := readEvidence([]byte(test.content)); (err != nil) != test.invalid {
				t.Fatalf("readEvidence = %v; invalid=%v", err, test.invalid)
			}
		})
	}
}

func TestReadWorkflowRefusesASecondDocument(t *testing.T) {
	one := "jobs:\n  a:\n    timeout-minutes: 5\n"
	for _, test := range []struct {
		name, content string
		invalid       bool
	}{
		{name: "one", content: one},
		{name: "one, marked", content: "---\n" + one},
		{name: "two", content: one + "---\njobs:\n  b:\n    timeout-minutes: 99\n", invalid: true},
		{name: "an empty second", content: one + "---\n", invalid: true},
		{name: "a broken second", content: one + "---\n{", invalid: true},
		{name: "none", invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if jobs, err := readJobs([]byte(test.content)); (err != nil) != test.invalid || (err == nil && len(jobs) != 1) {
				t.Fatalf("readJobs = %v, %v; invalid=%v", jobs, err, test.invalid)
			}
		})
	}
}
