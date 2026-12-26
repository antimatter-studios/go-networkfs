package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The authentication guides in docs/DRIVERS.md name every config key their
// driver reads, and no other. The keys come from the driver's source, so a key
// added to or removed from a driver fails here until its guide follows.
func TestAuthenticationGuidesNameTheKeysTheDriversRead(t *testing.T) {
	guide := readRepoFile(t, "docs/DRIVERS.md")
	readme := readRepoFile(t, "README.md")
	tableKey := regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\|")
	exampleKey := regexp.MustCompile(`(?m)^\s*"([a-z_]+)":`)

	for _, d := range []struct{ pkg, heading, anchor string }{
		{"gdrive", "### Google Drive authentication", "google-drive-authentication"},
		{"s3", "### S3 authentication", "s3-authentication"},
		{"onedrive", "### OneDrive authentication", "onedrive-authentication"},
	} {
		t.Run(d.pkg, func(t *testing.T) {
			if !strings.Contains(readme, "(docs/DRIVERS.md#"+d.anchor+")") {
				t.Errorf("README.md does not link to docs/DRIVERS.md#%s", d.anchor)
			}
			_, section, found := strings.Cut(guide, "\n"+d.heading+"\n")
			if !found {
				t.Fatalf("docs/DRIVERS.md has no %q section", d.heading)
			}
			if end := regexp.MustCompile(`(?m)^#{2,3} `).FindStringIndex(section); end != nil {
				section = section[:end[0]]
			}

			read := configKeysRead(t, d.pkg)
			if got := submatches(tableKey, section); !slices.Equal(got, read) {
				t.Errorf("the key table lists %v, the driver reads %v", got, read)
			}
			example := submatches(exampleKey, section)
			if len(example) == 0 {
				t.Error("the section has no example config")
			}
			for _, key := range example {
				if !slices.Contains(read, key) {
					t.Errorf("the example sets %q, which the driver does not read", key)
				}
			}
		})
	}
}

// configKeysRead returns every key a driver package looks up as config["key"].
func configKeysRead(t *testing.T, pkg string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", pkg, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			index, ok := n.(*ast.IndexExpr)
			if !ok {
				return true
			}
			name, isIdent := index.X.(*ast.Ident)
			lit, isLit := index.Index.(*ast.BasicLit)
			if isIdent && name.Name == "config" && isLit && lit.Kind == token.STRING {
				key, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				keys = append(keys, key)
			}
			return true
		})
	}
	if len(keys) == 0 {
		t.Fatalf("found no config keys in %s", pkg)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func submatches(re *regexp.Regexp, text string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
