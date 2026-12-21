package fsutil

import (
	"context"
	"errors"
	"fmt"
	"path"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func tree() *memDriver {
	file := func(p string) api.FileInfo { return api.FileInfo{Path: p, Name: baseName(p)} }
	dir := func(p string) api.FileInfo { return api.FileInfo{Path: p, Name: baseName(p), IsDir: true} }
	return &memDriver{tree: map[string][]api.FileInfo{
		"/":    {file("/a.txt"), dir("/b"), dir("/c"), file("/z.log")},
		"/b":   {file("/b/one.txt"), dir("/b/d")},
		"/b/d": {file("/b/d/two.txt")},
		"/c":   {file("/c/three.log")},
	}}
}

// visits records a walk as "path" or "path!error".
func visits(walk func(WalkFunc) error, answer func(string, error) error) ([]string, error) {
	var out []string
	err := walk(func(p string, _ api.FileInfo, err error) error {
		if err != nil {
			out = append(out, p+"!"+err.Error())
		} else {
			out = append(out, p)
		}
		if answer != nil {
			return answer(p, err)
		}
		return nil
	})
	return out, err
}

// The streaming walk visits what Walk visits and answers fn the same way.
func TestWalkStreamMatchesWalk(t *testing.T) {
	boom, stop := errors.New("no listing"), errors.New("stop here")
	cases := map[string]struct {
		listErr map[string]error
		statErr map[string]error
		answer  func(string, error) error
		want    error
	}{
		"whole tree":     {},
		"skip a subtree": {answer: func(p string, _ error) error { return when(p == "/b", SkipDir) }},
		"abort deep":     {answer: func(p string, _ error) error { return when(p == "/b/d/two.txt", stop) }, want: stop},
		"skip on a file": {answer: func(p string, _ error) error { return when(p == "/b/one.txt", SkipDir) }, want: SkipDir},
		"listing error":  {listErr: map[string]error{"/b": boom}},
		"error skipped":  {listErr: map[string]error{"/b": boom}, answer: func(_ string, err error) error { return when(err != nil, SkipDir) }},
		"error aborts":   {listErr: map[string]error{"/b/d": boom}, answer: func(_ string, err error) error { return err }, want: boom},
		"stat error":     {statErr: map[string]error{"/": boom}, answer: func(_ string, err error) error { return err }, want: boom},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			d := tree()
			d.listErr, d.statErr = c.listErr, c.statErr
			want, wantErr := visits(func(fn WalkFunc) error { return Walk(d, 1, "/", fn) }, c.answer)
			got, gotErr := visits(func(fn WalkFunc) error { return WalkStream(context.Background(), d, 1, "/", fn) }, c.answer)
			if !slices.Equal(got, want) || !errors.Is(gotErr, c.want) || !errors.Is(wantErr, c.want) {
				t.Errorf("streamed %v, %v\nwalked   %v, %v", got, gotErr, want, wantErr)
			}
		})
	}
}

func when(cond bool, err error) error {
	if cond {
		return err
	}
	return nil
}

func TestGlobSeqMatchesGlob(t *testing.T) {
	d := tree()
	for _, pattern := range []string{"*.txt", "**/*.txt", "**/*.log", "b", "**/?", "nothing"} {
		for _, root := range []string{"/", "/b", "/b/d"} {
			want, err := Glob(d, 1, root, pattern)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for p, err := range GlobSeq(context.Background(), d, 1, root, pattern) {
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, p)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s under %s: %v, Glob gives %v", pattern, root, got, want)
			}
		}
	}
}

func TestSeqFailures(t *testing.T) {
	boom := errors.New("no listing")
	d := tree()
	d.listErr = map[string]error{"/b": boom}
	collect := func(seq func(func(string, error) bool)) (paths []string, errs []error) {
		for p, err := range seq {
			if err != nil {
				errs = append(errs, err)
				continue
			}
			paths = append(paths, p)
		}
		return
	}
	paths, errs := collect(GlobSeq(context.Background(), d, 1, "/", "**/*.log"))
	if !slices.Equal(paths, []string{"/c/three.log", "/z.log"}) || len(errs) != 1 || !errors.Is(errs[0], boom) {
		t.Errorf("recursive: %v, %v", paths, errs)
	}
	if paths, errs = collect(GlobSeq(context.Background(), d, 1, "/b", "*")); len(paths) != 0 || len(errs) != 1 {
		t.Errorf("one directory: %v, %v", paths, errs)
	}
	if paths, errs = collect(GlobSeq(context.Background(), d, 1, "/", "[")); len(paths) != 0 || len(errs) != 1 || !errors.Is(errs[0], path.ErrBadPattern) {
		t.Errorf("bad pattern: %v, %v", paths, errs)
	}
	var failed []string
	for info, err := range WalkSeq(context.Background(), d, 1, "/") {
		if err != nil {
			failed = append(failed, info.Path)
		}
	}
	if !slices.Equal(failed, []string{"/b"}) {
		t.Errorf("walk failures: %v", failed)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var last error
	count := 0
	for _, err := range WalkSeq(ctx, d, 1, "/") {
		count++
		last = err
		cancel()
	}
	if !errors.Is(last, context.Canceled) || count != 2 {
		t.Errorf("cancelled walk: %d yields, %v", count, last)
	}
	if err := WalkStream(ctx, d, 1, "/", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("already cancelled: %v", err)
	}
}

// bigDriver is a directory of directories, each of per entries listed a page
// at a time and made up as it is asked for.
type bigDriver struct {
	memDriver
	dirs, per, page, pages int
}

func (d *bigDriver) Stat(_ context.Context, _ int, p string) (api.FileInfo, error) {
	return api.FileInfo{Path: p, IsDir: true}, nil
}

func (d *bigDriver) ListDirFunc(ctx context.Context, _ int, p string, yield func(api.FileInfo) error) error {
	total, isDir := d.per, false
	if p == "/" {
		total, isDir = d.dirs, true
	}
	for first := 0; first < total; first += d.page {
		d.pages++
		page := make([]api.FileInfo, min(d.page, total-first))
		for i := range page {
			name := fmt.Sprintf("n%08d", first+i)
			page[i] = api.FileInfo{Name: name, Path: strings.TrimRight(p, "/") + "/" + name, IsDir: isDir}
		}
		for _, entry := range page {
			if err := yield(entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestBreakingOutRequestsNoFurtherPage(t *testing.T) {
	for name, consume := range map[string]func(*bigDriver){
		"entries": func(d *bigDriver) {
			for range Entries(context.Background(), d, 1, "/") {
				break
			}
		},
		"walk": func(d *bigDriver) {
			seen := 0
			for range WalkSeq(context.Background(), d, 1, "/") {
				if seen++; seen == 5 {
					break
				}
			}
		},
		"glob": func(d *bigDriver) {
			for range GlobSeq(context.Background(), d, 1, "/", "*") {
				break
			}
		},
	} {
		d := &bigDriver{dirs: 100, per: 10_000, page: 100}
		consume(d)
		// One page of the root, and for the walk one of the directory it
		// had gone into.
		want := 1
		if name == "walk" {
			want = 2
		}
		if d.pages != want {
			t.Errorf("%s: %d pages requested, want %d", name, d.pages, want)
		}
	}
}

// A walk and a glob hold a page for each level they are in, not the tree.
func TestWalkMemoryDoesNotGrowWithTheTree(t *testing.T) {
	heap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	held := func(per int) (walked, globbed int64) {
		d := &bigDriver{dirs: 20, per: per, page: 1000}
		total := 1 + 20 + 20*per
		before, seen := heap(), 0
		for _, err := range WalkSeq(context.Background(), d, 1, "/") {
			if err != nil {
				t.Fatal(err)
			}
			if seen++; seen == total-500 {
				walked = heap() - before
			}
		}
		if seen != total {
			t.Fatalf("walked %d of %d", seen, total)
		}
		before, seen = heap(), 0
		for _, err := range GlobSeq(context.Background(), d, 1, "/", "**/n*") {
			if err != nil {
				t.Fatal(err)
			}
			if seen++; seen == total-501 {
				globbed = heap() - before
			}
		}
		if seen != total-1 {
			t.Fatalf("globbed %d of %d", seen, total-1)
		}
		return walked, globbed
	}
	fewWalk, fewGlob := held(1000)
	manyWalk, manyGlob := held(50_000)
	t.Logf("walk held %d then %d bytes, glob %d then %d", fewWalk, manyWalk, fewGlob, manyGlob)
	const slack = 4 << 20
	if manyWalk > fewWalk+slack || manyGlob > fewGlob+slack {
		t.Errorf("walk held %d then %d bytes, glob %d then %d", fewWalk, manyWalk, fewGlob, manyGlob)
	}
}
