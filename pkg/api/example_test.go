package api_test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/ftp"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// ExampleDriver_embedding is the Go embedding example from README.md, compiled
// so an interface change breaks the build before the documentation drifts. It
// has no Output comment: it compiles but is not run, because mounting FTP
// would open a network connection.
func ExampleDriver_embedding() {
	driver, _ := api.GetDriver(ftp.DriverTypeID) // 1 = FTP
	ctx := context.Background()
	_ = driver.Mount(ctx, map[string]string{
		"host": "ftp.example.com",
		"user": "admin",
		"pass": "secret",
	})
	defer driver.Unmount(ctx)

	info, _ := driver.Stat(ctx, "/readme.txt")
	entries, _ := driver.ListDir(ctx, "/")
	_, _ = info, entries
}

// The README's embedding snippet is checked against the compiled example so
// the two cannot drift apart.
func TestREADMEEmbeddingExampleMatchesCompiledExample(t *testing.T) {
	readme := readRepoFile(t, "README.md")
	_, section, found := strings.Cut(readme, "### Embedding in Go\n")
	if !found {
		t.Fatal("README.md has no Embedding in Go section")
	}
	block, ok := goCodeBlock(section)
	if !ok {
		t.Fatal("README.md Embedding in Go section has no Go code block")
	}

	source := readRepoFile(t, filepath.Join("pkg", "api", "example_test.go"))
	body := exampleBody(t, source, "ExampleDriver_embedding")
	if !containsLines(codeLines(block), codeLines(body)) {
		t.Errorf("README.md Go embedding example is not the compiled ExampleDriver_embedding body:\nREADME:\n%s\nexample:\n%s", block, body)
	}
}

// The README must not claim Google Drive refreshes its token ahead of expiry:
// that driver only refreshes on mount validation or after an HTTP 401.
func TestREADMEGoogleDriveRefreshClaimMatchesDriver(t *testing.T) {
	readme := readRepoFile(t, "README.md")
	row := "| Google Drive | 6 | working | stdlib (Drive v3 REST + OAuth2) | reactive (HTTP 401) token refresh |"
	if !strings.Contains(readme, row) {
		t.Errorf("README.md Google Drive driver row does not say reactive refresh only")
	}
	if strings.Contains(readme, "proactive + reactive (HTTP 401) token refresh") {
		t.Error("README.md still claims proactive token refresh for Google Drive")
	}
	if strings.Contains(readme, "HTTP token refresh built into `gdrive` and `onedrive`: proactive") {
		t.Error("README.md still claims proactive token refresh for both OAuth drivers")
	}
}

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func goCodeBlock(section string) (string, bool) {
	_, rest, found := strings.Cut(section, "```go\n")
	if !found {
		return "", false
	}
	block, _, found := strings.Cut(rest, "\n```")
	if !found {
		return "", false
	}
	return block, true
}

func exampleBody(t *testing.T, source, name string) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "example_test.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != name || fn.Body == nil {
			continue
		}
		start := fset.Position(fn.Body.Lbrace).Offset + 1
		end := fset.Position(fn.Body.Rbrace).Offset
		return source[start:end]
	}
	t.Fatalf("example_test.go has no %s function", name)
	return ""
}

func codeLines(code string) []string {
	var lines []string
	for _, line := range strings.Split(code, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "{" || line == "}" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

func containsLines(haystack, needle []string) bool {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
