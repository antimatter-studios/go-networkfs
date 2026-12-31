package main

// Every optional capability a driver implements is exported by its archive
// and called by its C harness (#211). What a driver implements is asked of
// the driver itself, so neither drivers.go nor this file can leave one out.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	_ "github.com/antimatter-studios/go-networkfs/dropbox"
	_ "github.com/antimatter-studios/go-networkfs/ftp"
	_ "github.com/antimatter-studios/go-networkfs/gdrive"
	_ "github.com/antimatter-studios/go-networkfs/onedrive"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	_ "github.com/antimatter-studios/go-networkfs/s3"
	_ "github.com/antimatter-studios/go-networkfs/sftp"
	_ "github.com/antimatter-studios/go-networkfs/smb"
	_ "github.com/antimatter-studios/go-networkfs/webdav"
)

const root = "../.."

// capabilities maps each optional interface to the exports that reach it,
// without their archive's prefix.
var capabilities = map[string]struct {
	iface   reflect.Type
	exports []string
}{
	"Checksumer":           {reflect.TypeFor[api.Checksumer](), []string{"checksum"}},
	"ConditionalDriver":    {reflect.TypeFor[api.ConditionalDriver](), []string{"writefile_if", "remove_if", "rename_if", "same_revision", "open_write_if", "commit_if"}},
	"DirStreamer":          {reflect.TypeFor[api.DirStreamer](), []string{"open_list", "list_next", "close_list"}},
	"RangeReader":          {reflect.TypeFor[api.RangeReader](), []string{"read_at"}},
	"Readlinker":           {reflect.TypeFor[api.Readlinker](), []string{"readlink"}},
	"RenameOverer":         {reflect.TypeFor[api.RenameOverer](), []string{"rename_over"}},
	"RevisionWriter":       {reflect.TypeFor[api.RevisionWriter](), []string{"writefile_if_revision"}},
	"StatFSer":             {reflect.TypeFor[api.StatFSer](), []string{"statfs"}},
	"RefreshTokenProvider": {reflect.TypeFor[api.RefreshTokenProvider](), []string{"get_refresh_token"}},
	"StatsProvider":        {reflect.TypeFor[api.StatsProvider](), []string{"get_stats"}},
	"Symlinker":            {reflect.TypeFor[api.Symlinker](), []string{"symlink"}},
	"Thumbnailer":          {reflect.TypeFor[api.Thumbnailer](), []string{"get_thumbnail"}},
}

// internalInterfaces are the interfaces of pkg/api no caller asks for by name.
var internalInterfaces = map[string]string{
	"Aborter":        "a writer's, reached through abort",
	"BufferRevealer": "an optional Secret capability a host can implement, with no driver capability export",
	"ConfigChecker":  "asked by mount",
	"Driver":         "not optional",
	"Observer":       "a Go caller's hook attached through context, with no driver capability export",
	"Secret":         "a credential held by a host or MemorySecret, not a driver capability",
	"SecretStore":    "a host's credential store, not a driver capability",
	"WaitCanceller":  "asked by unmount",
}

// A new interface in pkg/api is either given its exports above or named as one
// that needs none.
func TestEveryAPIInterfaceIsClassified(t *testing.T) {
	files, err := filepath.Glob(root + "/pkg/api/*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if _, ok := spec.Type.(*ast.InterfaceType); ok && spec.Name.IsExported() {
				found[spec.Name.Name] = true
			}
			return true
		})
	}
	for name := range found {
		_, capability := capabilities[name]
		if _, internal := internalInterfaces[name]; capability == internal {
			t.Errorf("api.%s must be in exactly one of capabilities and internalInterfaces", name)
		}
	}
	for name := range capabilities {
		if !found[name] {
			t.Errorf("api.%s is in capabilities and not in pkg/api", name)
		}
	}
}

func TestArchivesExportWhatTheirDriversImplement(t *testing.T) {
	combined := exportsOf(t, root+"/cmd/networkfs")
	for name, capability := range capabilities {
		for _, export := range capability.exports {
			if !combined["networkfs_"+export] {
				t.Errorf("cmd/networkfs does not export networkfs_%s for api.%s", export, name)
			}
		}
	}

	types := api.ListDriverTypes()
	if len(types) != len(drivers) {
		t.Errorf("%d drivers are registered and %d have an archive", len(types), len(drivers))
	}
	for _, id := range types {
		instance, _ := api.GetDriver(id)
		kind := reflect.TypeOf(instance)
		name := path.Base(kind.Elem().PkgPath())
		t.Run(name, func(t *testing.T) {
			exports := exportsOf(t, path.Join(root, name, "cmd", name))
			called := calledBy(t, name)
			implemented := 0
			for capabilityName, capability := range capabilities {
				if !kind.Implements(capability.iface) {
					continue
				}
				implemented++
				for _, export := range capability.exports {
					export = name + "_" + export
					if !exports[export] {
						t.Errorf("lib%s.a does not export %s, and its driver implements api.%s", name, export, capabilityName)
					}
					if !called(export) {
						t.Errorf("test/cabi/test_%s.c does not call %s", name, export)
					}
				}
			}
			if implemented == 0 {
				t.Errorf("no capability found in %s: every driver implements api.StatsProvider at least", kind)
			}
		})
	}
}

var exportLine = regexp.MustCompile(`(?m)^//export (\w+)$`)

// exportsOf returns what the package in dir exports without a build tag, which
// is what ships.
func exportsOf(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(dir + "/*.go")
	if err != nil {
		t.Fatal(err)
	}
	exports := map[string]bool{}
	for _, file := range files {
		source := read(t, file)
		if strings.HasSuffix(file, "_test.go") || strings.Contains(source, "\n//go:build ") || strings.HasPrefix(source, "//go:build ") {
			continue
		}
		for _, match := range exportLine.FindAllStringSubmatch(source, -1) {
			exports[match[1]] = true
		}
	}
	if len(exports) == 0 {
		t.Fatalf("%s exports nothing", dir)
	}
	return exports
}

var (
	cComment = regexp.MustCompile(`(?s)//[^\n]*|/\*.*?\*/`)
	abiMacro = regexp.MustCompile(`#define (\w+)\(p\)((?:[^\n]*\\\n)*[^\n]*)`)
	pasted   = regexp.MustCompile(`p##(\w+)`)
)

// calledBy reports whether a driver's C harness names an export, itself or
// through one of test/cabi's tables of exports, as NETWORKFS_STREAM_ABI(ftp).
func calledBy(t *testing.T, name string) func(string) bool {
	t.Helper()
	source := cComment.ReplaceAllString(read(t, root+"/test/cabi/test_"+name+".c"), "")
	headers, err := filepath.Glob(root + "/test/cabi/*.h")
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range headers {
		for _, macro := range abiMacro.FindAllStringSubmatch(read(t, header), -1) {
			if !strings.Contains(source, macro[1]+"("+name+")") {
				continue
			}
			for _, suffix := range pasted.FindAllStringSubmatch(macro[2], -1) {
				source += "\n" + name + suffix[1]
			}
		}
	}
	return func(export string) bool {
		return regexp.MustCompile(`\b` + export + `\b`).MatchString(source)
	}
}

func read(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
