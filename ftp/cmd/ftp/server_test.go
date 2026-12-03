package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	ftpserver "goftp.io/server/v2"
	"goftp.io/server/v2/driver/file"
)

// A refused mount leaves the archive's live mount working: the upload under
// way, and the calls that use the connection.
func TestARefusedMountOnALiveServer(t *testing.T) {
	root := t.TempDir()
	files, err := file.NewDriver(root)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server, err := ftpserver.NewServer(&ftpserver.Options{
		Driver: files,
		Perm:   ftpserver.NewSimplePerm("test", "test"),
		Auth:   &ftpserver.SimpleAuth{Name: "admin", Password: "admin"},
		Logger: new(ftpserver.DiscardLogger),
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()

	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	live, err := json.Marshal(map[string]string{"host": host, "port": port, "user": "admin", "pass": "admin"})
	if err != nil {
		t.Fatal(err)
	}
	config := stringToC(string(live))
	defer ftp_free(config)
	if rc := ftp_mount(7, config); rc != 0 {
		t.Fatalf("mount = %d", rc)
	}
	t.Cleanup(func() { ftp_unmount(7) })

	upload, err := streams.OpenWrite(7, "/up.bin")
	if err != nil {
		t.Fatal(err)
	}
	write := func(data string) {
		t.Helper()
		if status, err := streams.Write(upload, []byte(data)); status != api.TransferOK {
			t.Errorf("write = %d, %v", status, err)
		}
	}
	write("one")

	for _, refused := range []string{"{}", `{"host":"h","port":"x"}`} {
		bad := stringToC(refused)
		defer ftp_free(bad)
		if rc := ftp_mount(7, bad); rc != 1 {
			t.Fatalf("mount %s = %d, want it refused with 1", refused, rc)
		}
		write("two")
		path := stringToC("/")
		defer ftp_free(path)
		out := stringToC("")
		ftp_free(out)
		out = nil
		if rc := ftp_listdir(7, path, &out); rc != 0 {
			t.Errorf("listdir after refusing %s = %d, %s", refused, rc, stringFromC(out))
		}
		ftp_free(out)
	}
	if status, err := streams.Commit(upload); status != api.TransferOK {
		t.Errorf("commit = %d, %v", status, err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "up.bin")); err != nil || string(got) != "onetwotwo" {
		t.Errorf("the upload holds %q, %v", got, err)
	}
}
