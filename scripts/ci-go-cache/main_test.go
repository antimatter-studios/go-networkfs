package main

import (
	"strings"
	"testing"
)

const prelude = `
jobs:
  changes:
    runs-on: ubuntu-24.04
    steps: [{ id: c, run: classify }]
`

// checks is a job that compiles only when code changed, around the given steps.
func checks(before, after string) string {
	return prelude + `
  checks:
    needs: [changes]
    runs-on: ubuntu-24.04
    steps:
` + before + `
      - run: chore lint
      - id: native
        if: ${{ !cancelled() && needs.changes.outputs.code == 'true' }}
        run: chore test:native
` + after
}

const restore = `
      - uses: actions/cache/restore@v4
        id: go
        with: { path: x, key: "full-${{ hashFiles('go.sum') }}" }
`

func save(condition string) string {
	return `
      - uses: actions/cache/save@v4
        if: ` + condition + `
        with: { path: x, key: "full-${{ hashFiles('go.sum') }}" }
`
}

func TestCheck(t *testing.T) {
	const poisons = "a documentation-only run saves"
	for _, test := range []struct{ name, workflow, want string }{
		{"setup-go caches", checks("      - uses: actions/setup-go@v5\n        with: { cache: true }\n", ""), poisons},
		{"setup-go caches by default", checks("      - uses: actions/setup-go@v6\n", ""), poisons},
		{"actions/cache saves at the end", checks("      - uses: actions/cache@v4\n        with: { key: k }\n", ""), poisons},
		{"a save that always runs", checks(restore, save("always()")), poisons},
		{"a save on any miss", checks(restore, save("steps.go.outputs.cache-hit != 'true'")), poisons},
		{"a condition the wrong way round", checks(restore, save("needs.changes.outputs.code != 'true'")), poisons},
		{"an alternative that lets it through", checks(restore, save("needs.changes.outputs.code == 'true' || github.event_name == 'push'")), poisons},
		{"a condition on a step that always runs", checks("      - { id: tools, run: chore tools }\n"+restore, save("steps.tools.outcome == 'success'")), poisons},
		{"another job saves the shared key", checks("      - uses: actions/setup-go@v5\n        if: needs.changes.outputs.code == 'true'\n", "") + `
  docs:
    needs: changes
    runs-on: ubuntu-24.04
    steps: [{ uses: actions/setup-go@v5 }, { run: chore lint }]
`, poisons},

		{"saved when code changed", checks(restore, save("needs.changes.outputs.code == 'true'")), ""},
		{"the same, spelled otherwise", checks(restore, save("${{ always() && !(needs.changes.outputs.code != 'true') }}")), ""},
		{"saved when the tests ran", checks(restore, save("steps.native.outcome == 'success'")), ""},
		{"saved unless they were skipped", checks(restore, save("steps.native.conclusion != 'skipped'")), ""},
		{"setup-go caches only when code changed", checks("      - uses: actions/setup-go@v5\n        with: { cache: \"${{ needs.changes.outputs.code == 'true' }}\" }\n", ""), ""},
		{"each kind of run has its own key", checks("      - uses: actions/cache@v4\n        with: { key: \"k-${{ needs.changes.outputs.code }}\" }\n", ""), ""},
		{"the whole job is skipped", prelude + `
  test:
    needs: changes
    if: needs.changes.outputs.code == 'true'
    runs-on: macos-latest
    steps: [{ uses: actions/setup-go@v5 }, { run: chore test }]
`, ""},
		{"the superseded-run condition reads the pull request title", prelude + `
  test:
    needs: changes
    if: ${{ !(cancelled() && github.event_name == 'pull_request' && !startsWith(github.event.pull_request.title, 'red:')) }}
    runs-on: macos-latest
    steps: [{ uses: actions/setup-go@v5 }, { run: chore test }]
`, ""},
		{"nothing is skipped", prelude + `
  fuzz:
    runs-on: ubuntu-24.04
    steps: [{ uses: actions/setup-go@v5 }, { run: chore fuzz }]
`, ""},

		{"nobody saves", checks(restore, ""), "never saves it"},
		{"only a pull request saves", checks(restore, save("steps.native.outcome == 'success' && github.event_name == 'pull_request'")), "never saves it"},
		{"saved before the tests", checks(restore+save("needs.changes.outputs.code == 'true'"), ""), "is saved before: chore test:native"},
		{"an unknown value", checks(restore, save("steps.native.outputs.full == 'yes'")), "not known to this check"},
		{"a local action", checks("      - uses: ./.github/actions/go\n", ""), "cannot see"},
	} {
		t.Run(test.name, func(t *testing.T) {
			problems, _, err := check([]byte(test.workflow))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(problems, "\n")
			if test.want == "" && got != "" {
				t.Errorf("refused: %s", got)
			}
			if !strings.Contains(got, test.want) {
				t.Errorf("want a problem holding %q, got %q", test.want, got)
			}
		})
	}
}
