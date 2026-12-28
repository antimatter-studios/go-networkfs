package main

// Remote file names are attacker-controlled. Rendering them raw lets a name
// inject CSI/OSC escape sequences, carriage returns, newlines or other control
// bytes into the terminal. These tests pin that every name-bearing view and the
// plain listing escape them while still showing distinct, readable names.

import (
	"bytes"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// injectedNames are hostile names paired with the raw control sequences they
// must not contribute to the rendered output.
var injectedNames = []struct {
	name    string
	rawSeq  string
	visible string
}{
	{"\x1b[31mred\x1b[0m", "\x1b[31m", "red"},
	{"\x1b]0;owned\x07", "\x1b]0;owned", "owned"},
	{"line\nbreak", "\nbreak", "line"},
	{"carriage\rreturn", "\rreturn", "carriage"},
	{"bell\x07name", "\x07name", "bell"},
	{"nul\x00name", "\x00name", "nul"},
	{"del\x7fname", "\x7fname", "del"},
	{"c1\u009b31mred", "\u009b31m", "red"},
	{"plain.txt", "plain.txt", "plain.txt"},
}

// rawControls reports whether out contains a raw control character, other
// than newlines (which legitimately separate rendered lines) and optionally
// ESC (which lipgloss may emit for its own styling in a colour-capable
// environment).
func rawControlReason(out string, allowNewline, allowESC bool) string {
	for _, r := range out {
		if r == '\n' && allowNewline {
			continue
		}
		if r == '\x1b' && allowESC {
			continue
		}
		if r == '\x1b' || r == '\r' || r == '\t' || r == 0x00 || r == 0x07 ||
			r == 0x7f || r == 0x08 || r == 0x0b || r == 0x0c ||
			(r >= 0x80 && r <= 0x9f) || (r < 0x20 && r != '\n') {
			return "raw control " + string(r)
		}
	}
	return ""
}

func TestBrowserListingSanitizesRemoteNames(t *testing.T) {
	malicious := model{height: 40, cwd: "/"}
	clean := model{height: 40, cwd: "/"}
	for _, tc := range injectedNames {
		malicious.entries = append(malicious.entries, api.FileInfo{Name: tc.name, Size: 1})
		clean.entries = append(clean.entries, api.FileInfo{Name: "safe", Size: 1})
	}

	baseline := clean.viewBrowserLeft()
	allowESC := strings.Contains(baseline, "\x1b")
	out := malicious.viewBrowserLeft()

	if allowESC {
		// Even with lipgloss styling active, no injected sequence may survive.
		for _, tc := range injectedNames {
			if tc.rawSeq != tc.name && strings.Contains(out, tc.rawSeq) {
				t.Errorf("raw injected sequence %q from name %q rendered in listing:\n%s",
					tc.rawSeq, tc.name, out)
			}
		}
	}
	if reason := rawControlReason(out, true, allowESC); reason != "" {
		t.Errorf("listing has %s:\n%q", reason, out)
	}
	if strings.Contains(out, "\x1b]") {
		t.Errorf("listing contains an OSC sequence:\n%q", out)
	}
	if got, want := strings.Count(out, "\n"), strings.Count(baseline, "\n"); got != want {
		t.Errorf("listing rendered %d lines, want %d (name newlines leaked):\n%q", got, want, out)
	}
	for _, tc := range injectedNames {
		if !strings.Contains(out, tc.visible) {
			t.Errorf("name %q lost its readable part %q in listing:\n%q", tc.name, tc.visible, out)
		}
	}
}

func TestBrowserNormalNamesRenderUnchanged(t *testing.T) {
	m := browserModel()
	m.entries = append(m.entries, api.FileInfo{Name: "café 日本.txt", Size: 3})

	out := m.viewBrowserLeft()
	for _, want := range []string{"dir", "a.txt", "b.txt", "café 日本.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("listing changed or dropped normal name %q:\n%s", want, out)
		}
	}
}

func TestBrowserNamesStayDistinguishable(t *testing.T) {
	withNewline := model{height: 20, entries: []api.FileInfo{{Name: "a\nb"}}}
	plain := model{height: 20, entries: []api.FileInfo{{Name: "ab"}}}
	if withNewline.viewBrowserLeft() == plain.viewBrowserLeft() {
		t.Error("names differing only by a control character render identically")
	}
}

func TestBrowserPathStatusAndPreviewNameAreSanitized(t *testing.T) {
	m := model{
		height: 30,
		cwd:    "/dir\x1b]0;cwd\x07",
		entries: []api.FileInfo{
			{Name: "\x1b[31mfile\x1b[0m", Size: 1},
		},
		status: "loading preview: \x1b]0;status\x07\r\ninjected\x07",
		preview: preview{
			kind: previewText,
			name: "\x1b]0;preview\x07",
			mime: "text/plain",
			text: "ok",
		},
	}
	baseline := model{
		height: 30,
		cwd:    "/dir",
		entries: []api.FileInfo{
			{Name: "file", Size: 1},
		},
		status: "loading preview: status\ninjected",
		preview: preview{
			kind: previewText,
			name: "preview",
			mime: "text/plain",
			text: "ok",
		},
	}

	out := m.viewBrowserLeft() + m.viewBrowserRight()
	allowESC := strings.Contains(baseline.viewBrowserLeft()+baseline.viewBrowserRight(), "\x1b")
	if reason := rawControlReason(out, true, allowESC); reason != "" {
		t.Errorf("browser chrome has %s:\n%q", reason, out)
	}
	for _, raw := range []string{"\x1b]0;cwd", "\x1b]0;status", "\x1b]0;preview", "\x1b[31mfile"} {
		if strings.Contains(out, raw) {
			t.Errorf("raw %q from remote name leaked into browser chrome:\n%q", raw, out)
		}
	}
}

func TestPrintPathSanitizesRemoteNames(t *testing.T) {
	var entries []api.FileInfo
	for _, tc := range injectedNames {
		entries = append(entries, api.FileInfo{Name: tc.name, Size: 1})
	}
	d := &fakeDriver{
		stat:    api.FileInfo{Name: "dir", IsDir: true},
		entries: entries,
	}
	var buf bytes.Buffer
	if err := printPath(&buf, d, "/dir"); err != nil {
		t.Fatalf("printPath: %v", err)
	}
	out := buf.String()

	if reason := rawControlReason(out, true, false); reason != "" {
		t.Errorf("plain listing has %s:\n%q", reason, out)
	}
	if strings.Contains(out, "\x1b]") || strings.Contains(out, "\x1b[") {
		t.Errorf("plain listing contains an escape sequence:\n%q", out)
	}
	if got, want := strings.Count(out, "\n"), len(entries); got != want {
		t.Errorf("plain listing rendered %d lines for %d entries (name newlines broke rows):\n%q",
			got, want, out)
	}
	if !strings.Contains(out, "plain.txt") {
		t.Errorf("plain listing changed a normal name:\n%q", out)
	}
}
