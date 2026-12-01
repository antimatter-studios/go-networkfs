package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestBrowserRendersOnlyRowsThatFit(t *testing.T) {
	m := model{height: 12, browseIdx: 9999, entries: make([]api.FileInfo, 10000)}
	for i := range m.entries {
		m.entries[i].Name = fmt.Sprintf("entry-%05d", i)
	}
	output := m.viewBrowserLeft()
	if rows := strings.Count(output, "entry-"); rows != 6 {
		t.Errorf("rendered %d rows, want 6", rows)
	}
	if !strings.Contains(output, "entry-09999") {
		t.Fatal("selected row is not visible")
	}
}
