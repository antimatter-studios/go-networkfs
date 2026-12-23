package ftp

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/antimatter-studios/goftp"
)

// cannedServer is a control connection to a server with these directories.
type cannedServer struct {
	goftp.RawConn
	listings map[string]string // what LIST -a answers in each it lets one enter
	refusal  int               // the reply to CWD into any other
	final    int               // the reply that ends a listing
	cwd      string
}

func (s *cannedServer) SendCommand(f string, args ...interface{}) (int, string, error) {
	if f != "CWD %s" {
		return 150, "", nil
	}
	dir := args[0].(string)
	if dir != "/" {
		dir = strings.TrimRight(dir, "/")
	}
	if dir == "/reset" {
		return 0, "", errors.New("connection reset by peer")
	}
	if _, ok := s.listings[dir]; !ok {
		return s.refusal, "", nil
	}
	s.cwd = dir
	return 250, "", nil
}

func (s *cannedServer) PrepareDataConn() (func() (net.Conn, error), error) {
	return func() (net.Conn, error) {
		ours, theirs := net.Pipe()
		go func() {
			_, _ = io.WriteString(theirs, s.listings[s.cwd])
			_ = theirs.Close()
		}()
		return ours, nil
	}, nil
}

func (s *cannedServer) ReadResponse() (int, string, error) { return s.final, "", nil }

// A directory is missing only where the server's answers prove it.
func TestDirMissing(t *testing.T) {
	line := func(name string) string {
		return "drwxr-xr-x 1 ftp ftp 0 Dec 23 07:11 " + name + "\r\n"
	}
	dots := line(".") + line("..")
	listings := map[string]string{
		"/":        dots + line("dir") + line("closed") + line("nodots") + line("garbled") + line("unread"),
		"/dir":     dots + line("Locked") + line("  spaced"),
		"/nodots":  line("other"),
		"/garbled": dots + "?\r\n",
		"/unread":  "",
		".":        dots + line("home"),
	}
	for _, test := range []struct {
		name, dir      string
		refusal, final int
		want           bool
	}{
		{"it can be entered", "/dir", 550, 226, false},
		{"its parent lacks it", "/dir/nope", 550, 226, true},
		{"its parent lacks it, hidden name", "/dir/.nope", 550, 226, true},
		{"its parent is missing", "/dir/no/such", 550, 226, true},
		{"the root lacks it", "/nope/", 550, 226, true},
		{"relative to the login directory", "nope", 550, 226, true},
		{"relative and there", "home", 550, 226, false},
		{"the root", "/", 550, 226, false},
		{"its parent holds it, in another case", "/dir/locked", 550, 226, false},
		{"its parent holds it, leading spaces", "/dir/  spaced", 550, 226, false},
		{"its parent cannot be entered", "/closed/nope", 550, 226, false},
		{"its parent is listed without dotfiles", "/nodots/nope", 550, 226, false},
		{"its parent cannot be read", "/unread/nope", 550, 226, false},
		{"its parent's listing is unreadable", "/garbled/nope", 550, 226, false},
		{"its parent's listing was cut short", "/dir/nope", 550, 426, false},
		{"CWD is not supported", "/dir/nope", 502, 226, false},
		{"the connection is lost", "/reset", 550, 226, false},
		{"it ends in ..", "/dir/nope/..", 550, 226, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := &cannedServer{listings: listings, refusal: test.refusal, final: test.final}
			if got := dirMissing(s, test.dir); got != test.want {
				t.Errorf("dirMissing(%q) = %v, want %v", test.dir, got, test.want)
			}
		})
	}
}
