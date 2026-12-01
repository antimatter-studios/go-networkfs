package gdrive

import (
	"fmt"
	"strings"
	"testing"
)

func TestPathCacheHasABound(t *testing.T) {
	driver := &GDriveDriver{}
	for i := range 8192 {
		driver.cachePut(fmt.Sprintf("/%d", i), "entry")
	}
	if got := len(driver.pathCache); got > 4096 {
		t.Errorf("cache holds %d paths, want at most 4096", got)
	}
	if id, ok := driver.cacheGet("/8191"); !ok || id != "entry" {
		t.Errorf("latest insertion = %q, present %t", id, ok)
	}
}

func TestPathCacheDoesNotRetainOversizedKeys(t *testing.T) {
	driver := &GDriveDriver{}
	path := strings.Repeat("x", 1<<20)
	driver.cachePut(path, "entry")
	if _, ok := driver.cacheGet(path); ok {
		t.Fatal("cache retained a one-megabyte key")
	}
}
