package dropbox

// Tests driven by a stand-in for the Dropbox API.
//
// Every operation this driver performs is an SDK call over HTTP, so none of it
// runs without something at the other end. What the tests covered before was
// dbxPath and the error wrapper.
//
// The SDK builds its URLs as https://<host>.dropbox.com, with the host varying
// by route, and exposes a URLGenerator hook for exactly this. The driver takes
// an api_base_url config key that installs one, so the substitute below is
// reached the same way a mock in a container would be.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// entry is one file or folder in the mock's memory.
type entry struct {
	name        string
	isDir       bool
	body        []byte
	rev         string
	server      string
	contentHash string
}

// fakeUploadSession is the server-side state of one upload session.
type fakeUploadSession struct {
	data     []byte
	finished bool
}

// sessionCall records one upload-session request: its route, cursor offset,
// body size, and for finish the committed path and write mode.
type sessionCall struct {
	route  string
	offset uint64
	size   int
	path   string
	mode   string
}

// fakeDropbox serves the routes this driver uses, backed by a map keyed
// on the Dropbox path ("" is the root).
type fakeDropbox struct {
	t       *testing.T
	server  *httptest.Server
	files   map[string]*entry
	calls   []string
	failAll string // when set, every route answers with this error tag

	sessions     map[string]*fakeUploadSession
	nextSession  int
	sessionCalls []sessionCall
	failSession  string // "start", "append" or "finish": that route answers with an error
}

func newFakeDropbox(t *testing.T) *fakeDropbox {
	t.Helper()
	f := &fakeDropbox{t: t, files: map[string]*entry{}, sessions: map[string]*fakeUploadSession{}}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.calls = append(f.calls, r.URL.Path)

		if f.failAll != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			fmt.Fprintf(w, `{"error_summary":%q,"error":{".tag":%q}}`, f.failAll, f.failAll)
			return
		}

		switch {
		case strings.HasSuffix(r.URL.Path, "/files/get_metadata"):
			f.getMetadata(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/list_folder"):
			f.listFolder(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/create_folder_v2"):
			f.createFolder(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/delete_v2"):
			f.deleteEntry(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/move_v2"):
			f.move(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/download"):
			f.download(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/upload_session/start"):
			f.uploadSessionStart(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/upload_session/append_v2"):
			f.uploadSessionAppend(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/upload_session/finish"):
			f.uploadSessionFinish(w, r)
		case strings.HasSuffix(r.URL.Path, "/files/upload"):
			f.upload(w, r)
		default:
			http.Error(w, `{"error_summary":"unknown_route"}`, http.StatusNotFound)
		}
	})

	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

// arg reads the request argument, which is a JSON body on API routes and the
// Dropbox-API-Arg header on content routes.
func (f *fakeDropbox) arg(r *http.Request) map[string]interface{} {
	var raw []byte
	if h := r.Header.Get("Dropbox-API-Arg"); h != "" {
		raw = []byte(h)
	} else {
		raw, _ = io.ReadAll(r.Body)
	}
	out := map[string]interface{}{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func (f *fakeDropbox) argPath(r *http.Request) string {
	p, _ := f.arg(r)["path"].(string)
	return p
}

func metaJSON(path string, e *entry) string {
	tag := "file"
	if e.isDir {
		tag = "folder"
	}
	name := e.name
	if name == "" {
		name = "root"
	}
	if e.isDir {
		return fmt.Sprintf(`{".tag":%q,"name":%q,"path_lower":%q,"path_display":%q,"id":"id:%s"}`,
			tag, name, strings.ToLower(path), path, name)
	}
	hash := ""
	if e.contentHash != "" {
		hash = fmt.Sprintf(`,"content_hash":%q`, e.contentHash)
	}
	return fmt.Sprintf(
		`{".tag":%q,"name":%q,"path_lower":%q,"path_display":%q,"id":"id:%s",`+
			`"size":%d,"rev":"a1","client_modified":"2026-01-02T03:04:05Z",`+
			`"server_modified":"2026-01-02T03:04:05Z"%s}`,
		tag, name, strings.ToLower(path), path, name, len(e.body), hash)
}

func (f *fakeDropbox) notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_, _ = io.WriteString(w,
		`{"error_summary":"path/not_found/","error":{".tag":"path","path":{".tag":"not_found"}}}`)
}

func (f *fakeDropbox) getMetadata(w http.ResponseWriter, r *http.Request) {
	p := f.argPath(r)
	e, ok := f.files[p]
	if !ok {
		f.notFound(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, metaJSON(p, e))
}

func (f *fakeDropbox) listFolder(w http.ResponseWriter, r *http.Request) {
	parent := f.argPath(r)

	var parts []string
	for p, e := range f.files {
		if p == parent || !strings.HasPrefix(p, parent+"/") {
			continue
		}
		// Direct children only.
		if strings.Contains(strings.TrimPrefix(p, parent+"/"), "/") {
			continue
		}
		parts = append(parts, metaJSON(p, e))
	}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"entries":[%s],"cursor":"c1","has_more":false}`, strings.Join(parts, ","))
}

func (f *fakeDropbox) createFolder(w http.ResponseWriter, r *http.Request) {
	p := f.argPath(r)
	name := p[strings.LastIndex(p, "/")+1:]
	f.files[p] = &entry{name: name, isDir: true}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"metadata":%s}`, metaJSON(p, f.files[p]))
}

func (f *fakeDropbox) deleteEntry(w http.ResponseWriter, r *http.Request) {
	p := f.argPath(r)
	e, ok := f.files[p]
	if !ok {
		f.notFound(w)
		return
	}
	delete(f.files, p)
	// Deleting a folder deletes everything under it.
	for candidate := range f.files {
		if strings.HasPrefix(candidate, p+"/") {
			delete(f.files, candidate)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"metadata":%s}`, metaJSON(p, e))
}

func (f *fakeDropbox) move(w http.ResponseWriter, r *http.Request) {
	a := f.arg(r)
	from, _ := a["from_path"].(string)
	to, _ := a["to_path"].(string)

	e, ok := f.files[from]
	if !ok {
		f.notFound(w)
		return
	}
	delete(f.files, from)
	e.name = to[strings.LastIndex(to, "/")+1:]
	f.files[to] = e

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"metadata":%s}`, metaJSON(to, e))
}

func (f *fakeDropbox) download(w http.ResponseWriter, r *http.Request) {
	p := f.argPath(r)
	e, ok := f.files[p]
	if !ok || e.isDir {
		f.notFound(w)
		return
	}
	w.Header().Set("Dropbox-API-Result", metaJSON(p, e))
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(e.body)
}

func (f *fakeDropbox) upload(w http.ResponseWriter, r *http.Request) {
	p := f.argPath(r)
	body, _ := io.ReadAll(r.Body)
	name := p[strings.LastIndex(p, "/")+1:]
	f.files[p] = &entry{name: name, body: body}

	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, metaJSON(p, f.files[p]))
}

// sessionFailure answers a session route with the provider error tag that route
// can return.
func (f *fakeDropbox) sessionFailure(w http.ResponseWriter, tag string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	fmt.Fprintf(w, `{"error_summary":%q,"error":{".tag":%q}}`, tag+"/...", tag)
}

func (f *fakeDropbox) sessionCursor(r *http.Request) (string, uint64) {
	cursor, _ := f.arg(r)["cursor"].(map[string]interface{})
	id, _ := cursor["session_id"].(string)
	offset, _ := cursor["offset"].(float64)
	return id, uint64(offset)
}

func (f *fakeDropbox) uploadSessionStart(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.sessionCalls = append(f.sessionCalls, sessionCall{route: "start", size: len(body)})
	if f.failSession == "start" {
		f.sessionFailure(w, "payload_too_large")
		return
	}
	f.nextSession++
	id := fmt.Sprintf("session-%d", f.nextSession)
	f.sessions[id] = &fakeUploadSession{data: append([]byte(nil), body...)}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"session_id":%q}`, id)
}

func (f *fakeDropbox) uploadSessionAppend(w http.ResponseWriter, r *http.Request) {
	id, offset := f.sessionCursor(r)
	body, _ := io.ReadAll(r.Body)
	f.sessionCalls = append(f.sessionCalls, sessionCall{route: "append_v2", offset: offset, size: len(body)})
	if f.failSession == "append" {
		f.sessionFailure(w, "payload_too_large")
		return
	}
	s, ok := f.sessions[id]
	if !ok || s.finished {
		f.sessionFailure(w, "not_found")
		return
	}
	if offset != uint64(len(s.data)) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"error_summary":"incorrect_offset/...","error":{".tag":"incorrect_offset","correct_offset":%d}}`, len(s.data))
		return
	}
	s.data = append(s.data, body...)
	w.WriteHeader(http.StatusOK)
}

func (f *fakeDropbox) uploadSessionFinish(w http.ResponseWriter, r *http.Request) {
	a := f.arg(r)
	id, offset := f.sessionCursor(r)
	body, _ := io.ReadAll(r.Body)
	commit, _ := a["commit"].(map[string]interface{})
	path, _ := commit["path"].(string)
	mode, _ := commit["mode"].(map[string]interface{})
	modeTag, _ := mode[".tag"].(string)
	f.sessionCalls = append(f.sessionCalls, sessionCall{
		route: "finish", offset: offset, size: len(body), path: path, mode: modeTag,
	})
	if f.failSession == "finish" {
		f.sessionFailure(w, "too_many_write_operations")
		return
	}
	s, ok := f.sessions[id]
	if !ok || s.finished {
		f.sessionFailure(w, "lookup_failed")
		return
	}
	if offset != uint64(len(s.data)) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"error_summary":"lookup_failed/incorrect_offset/","error":{".tag":"lookup_failed","lookup_failed":{".tag":"incorrect_offset","correct_offset":%d}}}`, len(s.data))
		return
	}
	s.data = append(s.data, body...)
	s.finished = true
	name := path[strings.LastIndex(path, "/")+1:]
	f.files[path] = &entry{name: name, body: append([]byte(nil), s.data...)}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, metaJSON(path, f.files[path]))
}

// countCalls counts requests whose path ends in route.
func (f *fakeDropbox) countCalls(route string) int {
	n := 0
	for _, p := range f.calls {
		if strings.HasSuffix(p, route) {
			n++
		}
	}
	return n
}

func mountFakeConfig(t *testing.T, f *fakeDropbox, extra map[string]string) *DropboxDriver {
	t.Helper()
	config := map[string]string{
		"access_token": "test-token",
		"api_base_url": f.server.URL,
	}
	for k, v := range extra {
		config[k] = v
	}
	d := &DropboxDriver{}
	if err := d.Mount(context.Background(), config); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

func mountFake(t *testing.T, f *fakeDropbox) *DropboxDriver {
	t.Helper()
	return mountFakeConfig(t, f, nil)
}

func TestMountRequiresToken(t *testing.T) {
	d := &DropboxDriver{}
	if err := d.Mount(context.Background(), map[string]string{}); err == nil {
		t.Error("mount succeeded without an access token")
	}
}

func TestStatFile(t *testing.T) {
	f := newFakeDropbox(t)
	f.files["/a.txt"] = &entry{name: "a.txt", body: []byte("hello")}
	d := mountFake(t, f)

	fi, err := d.Stat(context.Background(), "/a.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Name != "a.txt" || fi.IsDir {
		t.Errorf("unexpected info %+v", fi)
	}
	if fi.Size != 5 {
		t.Errorf("size %d, want 5", fi.Size)
	}
}

func TestStatFolder(t *testing.T) {
	f := newFakeDropbox(t)
	f.files["/docs"] = &entry{name: "docs", isDir: true}
	d := mountFake(t, f)

	fi, err := d.Stat(context.Background(), "/docs")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !fi.IsDir {
		t.Error("folder not reported as a directory")
	}
}

func TestStatMissing(t *testing.T) {
	f := newFakeDropbox(t)
	d := mountFake(t, f)

	if _, err := d.Stat(context.Background(), "/nope.txt"); err == nil {
		t.Error("Stat of a missing path succeeded")
	}
}

// The root is "" to Dropbox, not "/", and getting that wrong is a request for
// a path that cannot exist.
func TestListDirRootUsesEmptyPath(t *testing.T) {
	f := newFakeDropbox(t)
	f.files["/a.txt"] = &entry{name: "a.txt", body: []byte("x")}
	f.files["/dir"] = &entry{name: "dir", isDir: true}
	f.files["/dir/nested.txt"] = &entry{name: "nested.txt", body: []byte("y")}
	d := mountFake(t, f)

	entries, err := d.ListDir(context.Background(), "/")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries at the root, want 2 (nested must not appear): %+v", len(entries), entries)
	}

	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Name] = e.IsDir
	}
	if isDir, ok := seen["dir"]; !ok || !isDir {
		t.Errorf("dir missing or not a directory: %v", seen)
	}
}

func TestOpenFileReadsContent(t *testing.T) {
	f := newFakeDropbox(t)
	f.files["/a.txt"] = &entry{name: "a.txt", body: []byte("file contents")}
	d := mountFake(t, f)

	rc, err := d.OpenFile(context.Background(), "/a.txt")
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "file contents" {
		t.Errorf("read %q", got)
	}
}

// Writes are buffered and only sent on Close, so nothing should reach the
// server until then.
func TestCreateFileUploadsOnClose(t *testing.T) {
	f := newFakeDropbox(t)
	d := mountFake(t, f)

	w, err := d.CreateFile(context.Background(), "/new.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write([]byte("written")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, ok := f.files["/new.txt"]; ok {
		t.Error("the file was uploaded before Close")
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	e, ok := f.files["/new.txt"]
	if !ok {
		t.Fatal("nothing uploaded on Close")
	}
	if string(e.body) != "written" {
		t.Errorf("uploaded %q, want written", e.body)
	}
}

// A large upload starts a session, appends every middle chunk at its offset,
// and commits the final chunk with overwrite mode.
func TestLargeUploadUsesUploadSessionChunks(t *testing.T) {
	f := newFakeDropbox(t)
	d := mountFakeConfig(t, f, map[string]string{
		"upload_threshold":  "8",
		"upload_chunk_size": "4",
	})
	payload := []byte("0123456789abcd")

	w, err := d.CreateFile(context.Background(), "/new.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("requests before Close: %v", f.calls)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	want := []sessionCall{
		{route: "start", size: 4},
		{route: "append_v2", offset: 4, size: 4},
		{route: "append_v2", offset: 8, size: 4},
		{route: "finish", offset: 12, size: 2, path: "/new.txt", mode: "overwrite"},
	}
	if len(f.sessionCalls) != len(want) {
		t.Fatalf("session calls = %+v, want %+v", f.sessionCalls, want)
	}
	for i := range want {
		if f.sessionCalls[i] != want[i] {
			t.Errorf("session call %d = %+v, want %+v", i, f.sessionCalls[i], want[i])
		}
	}
	if n := f.countCalls("/files/upload"); n != 0 {
		t.Errorf("%d single-shot uploads, want none", n)
	}
	e, ok := f.files["/new.txt"]
	if !ok {
		t.Fatal("a chunked upload committed no file")
	}
	if string(e.body) != string(payload) {
		t.Errorf("uploaded %q, want %q", e.body, payload)
	}
}

func TestBelowThresholdUploadStaysSingleShot(t *testing.T) {
	f := newFakeDropbox(t)
	d := mountFakeConfig(t, f, map[string]string{
		"upload_threshold":  "100",
		"upload_chunk_size": "4",
	})

	w, err := d.CreateFile(context.Background(), "/small.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write([]byte("small")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if len(f.sessionCalls) != 0 {
		t.Errorf("small upload used an upload session: %+v", f.sessionCalls)
	}
	if n := f.countCalls("/files/upload"); n != 1 {
		t.Errorf("%d single-shot uploads, want 1", n)
	}
	e, ok := f.files["/small.txt"]
	if !ok || string(e.body) != "small" {
		t.Errorf("uploaded entry = %+v, want small", e)
	}
}

// A failed append reports the error and never finishes the session, so nothing
// is committed at the path.
func TestUploadSessionAppendFailureDoesNotFinish(t *testing.T) {
	f := newFakeDropbox(t)
	f.failSession = "append"
	d := mountFakeConfig(t, f, map[string]string{
		"upload_threshold":  "8",
		"upload_chunk_size": "4",
	})

	w, err := d.CreateFile(context.Background(), "/broken.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write([]byte("0123456789abcd")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("Close succeeded despite a failed append")
	}
	if n := f.countCalls("/files/upload_session/finish"); n != 0 {
		t.Errorf("%d finish calls after a failed append, want none", n)
	}
	if _, ok := f.files["/broken.txt"]; ok {
		t.Error("a failed append committed the file")
	}
	if s := f.sessions["session-1"]; s == nil || s.finished {
		t.Errorf("unfinished session state = %+v, want present and unfinished", s)
	}
}

func TestUploadSessionFinishFailureReportsError(t *testing.T) {
	f := newFakeDropbox(t)
	f.failSession = "finish"
	d := mountFakeConfig(t, f, map[string]string{
		"upload_threshold":  "8",
		"upload_chunk_size": "4",
	})

	w, err := d.CreateFile(context.Background(), "/broken.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write([]byte("0123456789abcd")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("Close succeeded despite a failed finish")
	}
	if _, ok := f.files["/broken.txt"]; ok {
		t.Error("a failed finish committed the file")
	}
	if s := f.sessions["session-1"]; s == nil || s.finished {
		t.Errorf("unfinished session state = %+v, want present and unfinished", s)
	}
}

// Abort drops a large staged upload without starting or finishing a session.
func TestAbortLargeUploadStartsNoSession(t *testing.T) {
	f := newFakeDropbox(t)
	d := mountFakeConfig(t, f, map[string]string{
		"upload_threshold":  "8",
		"upload_chunk_size": "4",
	})

	w, err := d.CreateFile(context.Background(), "/aborted.bin")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write([]byte("0123456789abcd")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := api.AbortWrite(w); err != nil {
		t.Fatalf("abort: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close after abort: %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("aborted upload sent requests: %v", f.calls)
	}
	if _, ok := f.files["/aborted.bin"]; ok {
		t.Error("aborted upload committed the file")
	}
}

func TestCloseTwiceIsSafe(t *testing.T) {
	f := newFakeDropbox(t)
	d := mountFake(t, f)

	w, _ := d.CreateFile(context.Background(), "/x.txt")
	if err := w.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Errorf("second close returned %v, want nil", err)
	}
}

func TestMkdirRemoveRename(t *testing.T) {
	f := newFakeDropbox(t)
	d := mountFake(t, f)

	if err := d.Mkdir(context.Background(), "/newdir"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if e, ok := f.files["/newdir"]; !ok || !e.isDir {
		t.Fatal("Mkdir did not create a folder")
	}

	if err := d.Rename(context.Background(), "/newdir", "/moved"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, ok := f.files["/newdir"]; ok {
		t.Error("the source survived the rename")
	}
	if _, ok := f.files["/moved"]; !ok {
		t.Error("the destination does not exist after the rename")
	}

	if err := d.Remove(context.Background(), "/moved"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, ok := f.files["/moved"]; ok {
		t.Error("Remove left the entry behind")
	}
}

// Remove of a directory deletes the directory and everything below it.
func TestRemoveDeletesADirectoryTree(t *testing.T) {
	f := newFakeDropbox(t)
	f.files["/tree"] = &entry{name: "tree", isDir: true}
	f.files["/tree/a.txt"] = &entry{name: "a.txt", body: []byte("a")}
	f.files["/tree/sub"] = &entry{name: "sub", isDir: true}
	f.files["/tree/sub/b.txt"] = &entry{name: "b.txt", body: []byte("b")}
	f.files["/kept.txt"] = &entry{name: "kept.txt", body: []byte("k")}
	d := mountFake(t, f)

	if err := d.Remove(context.Background(), "/tree"); err != nil {
		t.Fatalf("Remove(/tree): %v", err)
	}
	for _, path := range []string{"/tree", "/tree/a.txt", "/tree/sub", "/tree/sub/b.txt"} {
		if _, ok := f.files[path]; ok {
			t.Errorf("%s is still there after Remove(/tree)", path)
		}
	}
	if _, ok := f.files["/kept.txt"]; !ok {
		t.Error("Remove(/tree) took /kept.txt")
	}
}

// A missing scope is the failure an operator is most likely to hit and least
// likely to understand, so the driver adds a hint. That hint is the thing
// worth pinning.
func TestMissingScopeErrorIsExplained(t *testing.T) {
	f := newFakeDropbox(t)
	f.failAll = "missing_scope/..."
	d := mountFake(t, f)

	_, err := d.Stat(context.Background(), "/a.txt")
	if err == nil {
		t.Fatal("Stat succeeded despite a missing scope")
	}
	if !strings.Contains(err.Error(), "permission scope") {
		t.Errorf("error %q does not explain the missing scope", err)
	}
}

func TestOperationsBeforeMount(t *testing.T) {
	d := &DropboxDriver{}
	if _, err := d.Stat(context.Background(), "/a"); err == nil {
		t.Error("Stat succeeded before Mount")
	}
	if _, err := d.ListDir(context.Background(), "/"); err == nil {
		t.Error("ListDir succeeded before Mount")
	}
	if _, err := d.CreateFile(context.Background(), "/a"); err == nil {
		t.Error("CreateFile succeeded before Mount")
	}
	if err := d.Mkdir(context.Background(), "/a"); err == nil {
		t.Error("Mkdir succeeded before Mount")
	}
}

func TestChecksumUsesContentHashWithoutDownloading(t *testing.T) {
	f := newFakeDropbox(t)
	f.files["/a.txt"] = &entry{
		name:        "a.txt",
		body:        []byte("hello, dropbox"),
		contentHash: "a52ab62ff577fdf7c138270a038f1aa1acafcb801cb017adbb68db80a2c64673",
	}
	d := mountFake(t, f)

	got, err := d.Checksum(context.Background(), "/a.txt", "dropbox-content-hash")
	if err != nil {
		t.Fatalf("Checksum: %v", err)
	}
	if got != "a52ab62ff577fdf7c138270a038f1aa1acafcb801cb017adbb68db80a2c64673" {
		t.Errorf("Checksum = %q", got)
	}
	for _, call := range f.calls {
		if strings.HasSuffix(call, "/files/download") {
			t.Errorf("Checksum downloaded the file: %v", f.calls)
		}
	}

	if _, err := d.Checksum(context.Background(), "/a.txt", "SHA-256"); !errors.Is(err, api.ErrUnsupportedAlgorithm) {
		t.Errorf("Checksum(SHA-256) = %v, want ErrUnsupportedAlgorithm", err)
	}
}
