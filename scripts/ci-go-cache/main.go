// Command ci-go-cache checks that a run which skipped compiling steps never
// saves a cache that a full run uses (go-networkfs#241).
//
// A cache entry is immutable, so whichever run saves a key first decides what
// every later run restores. A documentation-only run skips the tests and the
// archives; its entry held 196 MB where a full run's held 321 MB, and stayed.
//
// Each workflow is played twice from an empty cache, for a documentation-only
// change and for a change of code, with every `if:` and key evaluated. Then:
//
//   - a documentation-only run saves no key that a full run uses, unless it ran
//     every step the full run did;
//   - a full push to main saves every key it restores, after the steps that a
//     documentation-only run skips. Otherwise the cache would never exist.
//
// Anything it cannot evaluate is reported, not assumed to be harmless.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type step struct {
	ID   string            `yaml:"id"`
	Name string            `yaml:"name"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
}

type job struct {
	If     string    `yaml:"if"`
	Needs  yaml.Node `yaml:"needs"`
	RunsOn yaml.Node `yaml:"runs-on"`
	Uses   string    `yaml:"uses"`
	Steps  []step    `yaml:"steps"`
}

type workflow struct {
	Jobs map[string]job `yaml:"jobs"`
}

func (j job) needs() []string {
	var one string
	if j.Needs.Decode(&one) == nil && one != "" {
		return []string{one}
	}
	var many []string
	_ = j.Needs.Decode(&many)
	return many
}

// use is a cache key in one job of one run. ran holds the commands whose
// output an entry saved there would contain.
type use struct {
	job, key string
	ran      map[string]bool
}

// played is what one run did.
type played struct {
	restores, saves []use
	// ran is every command each job executed.
	ran map[string]map[string]bool
}

type player struct {
	wf          workflow
	event, code string
	results     map[string]string
	out         played
	problems    []string
}

// runnerOS reads the platform from the job's label, or from what its gate asks for.
func (p *player) runnerOS(j job) string {
	asked := j.RunsOn.Value
	for _, need := range j.needs() {
		if strings.Contains(asked, "needs."+need+".") {
			for _, s := range p.wf.Jobs[need].Steps {
				asked += " " + s.Run
			}
		}
	}
	if strings.Contains(asked, "macos") {
		return "macOS"
	}
	return "Linux"
}

func (p *player) problem(where, format string, args ...any) {
	p.problems = append(p.problems, where+": "+fmt.Sprintf(format, args...))
}

func (p *player) lookup(name string, j job, outcomes map[string]string, outputs map[string]map[string]string) (any, error) {
	parts := strings.Split(name, ".")
	switch {
	case name == "github.event_name":
		return p.event, nil
	case name == "github.event.pull_request.title":
		if p.event == "pull_request" {
			return "An ordinary pull request", nil
		}
		return "", nil
	case name == "github.ref":
		return map[string]string{"push": "refs/heads/main", "pull_request": "refs/pull/1/merge", "merge_group": "refs/heads/gh-readonly-queue/main/1"}[p.event], nil
	case name == "github.ref_name":
		return map[string]string{"push": "main", "pull_request": "1/merge", "merge_group": "gh-readonly-queue/main/1"}[p.event], nil
	case name == "github.run_id", name == "github.sha", name == "github.run_attempt":
		return parts[1] + "-of-code-" + p.code, nil
	case name == "runner.os":
		return p.runnerOS(j), nil
	case name == "runner.arch":
		return "X64", nil
	case len(parts) == 3 && parts[0] == "needs" && parts[2] == "result":
		return p.results[parts[1]], nil
	case len(parts) == 4 && parts[0] == "needs" && parts[2] == "outputs":
		switch {
		case p.results[parts[1]] != "success":
			return "", nil
		case parts[1] == "changes" && parts[3] == "code":
			return p.code, nil
		case parts[1] == "run-pipeline" && parts[3] == "run":
			return "true", nil
		}
	case len(parts) == 3 && parts[0] == "steps" && (parts[2] == "outcome" || parts[2] == "conclusion"):
		return outcomes[parts[1]], nil
	case len(parts) == 4 && parts[0] == "steps" && parts[2] == "outputs":
		if known, ok := outputs[parts[1]]; ok {
			return known[parts[3]], nil
		}
	}
	return nil, fmt.Errorf("%s is not known to this check", name)
}

// playJob runs one job, every step it reaches succeeding.
func (p *player) playJob(name string, j job) {
	ready := true
	for _, need := range j.needs() {
		ready = ready && p.results[need] == "success"
	}
	outcomes := map[string]string{}
	outputs := map[string]map[string]string{}
	succeeded := ready
	e := &evaluator{
		lookup: func(path string) (any, error) { return p.lookup(path, j, outcomes, outputs) },
		call: func(fn string) (any, bool) {
			switch fn {
			case "always":
				return true, true
			case "success":
				return succeeded, true
			case "failure", "cancelled":
				return false, true
			}
			return nil, false
		},
	}
	runs, err := e.condition(j.If, ready)
	if err != nil {
		p.problem("jobs."+name, "its if: %v", err)
	}
	p.results[name] = "skipped"
	if !runs {
		return
	}
	p.results[name] = "success"
	succeeded = true
	ran := map[string]bool{}
	p.out.ran[name] = ran
	for i, s := range j.Steps {
		where := fmt.Sprintf("jobs.%s step %d", name, i+1)
		runs, err := e.condition(s.If, true)
		if err != nil {
			p.problem(where, "its if: %v", err)
		}
		if s.ID != "" {
			outcomes[s.ID] = "skipped"
			if runs {
				outcomes[s.ID] = "success"
			}
		}
		action, _, _ := strings.Cut(s.Uses, "@")
		isCache := strings.HasPrefix(action, "actions/cache")
		if s.ID != "" && isCache {
			// Nothing was restored: that is when a run saves.
			outputs[s.ID] = map[string]string{"cache-hit": "", "cache-matched-key": ""}
		}
		if !runs {
			continue
		}
		if s.Run != "" {
			ran[strings.TrimSpace(s.Run)] = true
			continue
		}
		with := func(input string) string {
			v, err := e.interpolate(s.With[input])
			if err != nil {
				p.problem(where, "its %s: %v", input, err)
			}
			return v
		}
		// The steps after a post-job save count too: ran is shared, not copied.
		u := use{job: name, ran: ran}
		switch {
		case action == "actions/setup-go":
			if cache := with("cache"); cache != "" && !strings.EqualFold(cache, "true") {
				continue
			}
			u.key = fmt.Sprintf("setup-go %s %s%s %s", p.runnerOS(j), with("go-version"), with("go-version-file"), with("cache-dependency-path"))
			p.out.restores = append(p.out.restores, u)
			p.out.saves = append(p.out.saves, u)
		case isCache:
			u.key = with("key")
			if s.ID != "" {
				outputs[s.ID]["cache-primary-key"] = u.key
			}
			if action != "actions/cache/save" {
				p.out.restores = append(p.out.restores, u)
			}
			if action == "actions/cache/save" {
				u.ran = map[string]bool{}
				for command := range ran {
					u.ran[command] = true
				}
			}
			if action != "actions/cache/restore" {
				p.out.saves = append(p.out.saves, u)
			}
		case strings.HasPrefix(s.Uses, "./"), strings.Contains(strings.ToLower(action), "cache"):
			p.problem(where, "%s may save a cache this check cannot see", s.Uses)
		}
	}
}

func play(wf workflow, event, code string) (played, []string) {
	p := &player{wf: wf, event: event, code: code, results: map[string]string{}, out: played{ran: map[string]map[string]bool{}}}
	visiting := map[string]bool{}
	var visit func(string)
	visit = func(name string) {
		j, ok := wf.Jobs[name]
		if visiting[name] || !ok {
			return
		}
		visiting[name] = true
		for _, need := range j.needs() {
			visit(need)
		}
		p.playJob(name, j)
	}
	names := make([]string, 0, len(wf.Jobs))
	for name := range wf.Jobs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		visit(name)
	}
	return p.out, p.problems
}

// missing lists the commands of want that are not in have.
func missing(want, have map[string]bool) []string {
	var out []string
	for command := range want {
		if !have[command] {
			first, _, _ := strings.Cut(command, "\n")
			out = append(out, first)
		}
	}
	sort.Strings(out)
	return out
}

// check returns what is wrong with one workflow, and how many cache keys its
// full runs use.
func check(content []byte) ([]string, int, error) {
	var wf workflow
	if err := yaml.Unmarshal(content, &wf); err != nil {
		return nil, 0, err
	}
	found := map[string]bool{}
	keys := 0
	for _, event := range []string{"pull_request", "push", "merge_group"} {
		docs, docsProblems := play(wf, event, "false")
		full, fullProblems := play(wf, event, "true")
		for _, problem := range append(docsProblems, fullProblems...) {
			found[problem] = true
		}
		for _, saved := range docs.saves {
			for _, used := range append(append([]use{}, full.restores...), full.saves...) {
				if used.key != saved.key {
					continue
				}
				if skipped := missing(full.ran[used.job], saved.ran); len(skipped) > 0 {
					found[fmt.Sprintf("jobs.%s: a documentation-only run saves the cache %q that a full run of jobs.%s uses, without having run: %s",
						saved.job, saved.key, used.job, strings.Join(skipped, "; "))] = true
				}
			}
		}
		if event != "push" {
			continue
		}
		keys = len(full.restores)
		for _, restored := range full.restores {
			// What a documentation-only run of this job skips is what the entry must hold.
			compiles := map[string]bool{}
			for command := range full.ran[restored.job] {
				if !docs.ran[restored.job][command] {
					compiles[command] = true
				}
			}
			saved := false
			var lacks []string
			for _, s := range full.saves {
				if s.key == restored.key {
					saved = true
					lacks = missing(compiles, s.ran)
				}
			}
			switch {
			case !saved:
				found[fmt.Sprintf("jobs.%s: a full push to main restores the cache %q and never saves it", restored.job, restored.key)] = true
			case len(lacks) > 0:
				found[fmt.Sprintf("jobs.%s: the cache %q is saved before: %s", restored.job, restored.key, strings.Join(lacks, "; "))] = true
			}
		}
	}
	problems := make([]string, 0, len(found))
	for problem := range found {
		problems = append(problems, problem)
	}
	sort.Strings(problems)
	return problems, keys, nil
}

func main() {
	var files []string
	for _, pattern := range []string{"*.yml", "*.yaml"} {
		matches, _ := filepath.Glob(filepath.Join(".github", "workflows", pattern))
		files = append(files, matches...)
	}
	bad, keys := 0, 0
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		problems, n, err := check(content)
		if err != nil {
			problems = []string{err.Error()}
		}
		keys += n
		for _, problem := range problems {
			bad++
			fmt.Printf("  FAIL  %s: %s\n", file, problem)
		}
	}
	if keys == 0 {
		bad++
		fmt.Println("  FAIL  no job restores a cache: this check looked at nothing")
	}
	if bad > 0 {
		fmt.Printf("FAIL  ci-go-cache: %d problems\n", bad)
		os.Exit(1)
	}
	fmt.Printf("PASS  ci-go-cache: %d cache keys, none saved by a run that skipped compiling\n", keys)
}
