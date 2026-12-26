// A stand-in for the three hosted APIs this project talks to.
//
// Dropbox, Google Drive and OneDrive cannot be run locally the way Samba or
// stupid-simple-s3 can, so the drivers that use them could only ever be tested
// against in-process fakes. That leaves the C ABI harnesses out: they are
// separate programs and cannot reach an httptest server inside a Go test.
//
// This is the same idea as those fakes, as a standalone server. It speaks
// enough of each API for the drivers to mount and do real work, backed by one
// in-memory filesystem shared by all three, so the same file written through
// the Dropbox routes can be read back through the Drive ones.
//
// It is a test double, not an emulator. Anything the drivers do not call is
// absent, and it holds no data across restarts.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// This is an in-memory fixture for small integration inputs.
const (
	fixtureBodyLimit  = 32 << 20
	fixtureStoreLimit = 64 << 20
	fixtureNodeLimit  = 4096
	fixturePathLimit  = 4096
)

func readFixtureBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, fixtureBodyLimit))
	if err != nil {
		http.Error(w, "could not read fixture request: "+err.Error(), http.StatusRequestEntityTooLarge)
		return nil, false
	}
	return body, true
}

// node is one file or directory. Directories carry no bytes.
type node struct {
	name  string
	dir   bool
	body  []byte
	id    string
	mtime time.Time
}

// store is the filesystem all three APIs share. Paths are absolute and
// slash-separated; the root is "/".
type store struct {
	mu     sync.Mutex
	nodes  map[string]*node
	nextID int
	bytes  int
}

func newStore() *store {
	s := &store{nodes: map[string]*node{}}
	s.nodes["/"] = &node{name: "", dir: true, id: "root", mtime: time.Now()}
	return s
}

func (s *store) get(path string) (*node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[normalise(path)]
	return n, ok
}

func (s *store) byID(id string) (string, *node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p, n := range s.nodes {
		if n.id == id {
			return p, n, true
		}
	}
	return "", nil, false
}

func (s *store) put(w http.ResponseWriter, path string, dir bool, body []byte) *node {
	s.mu.Lock()
	defer s.mu.Unlock()

	path = normalise(path)
	if len(path) > fixturePathLimit {
		http.Error(w, "mock fixture path too long", http.StatusRequestURITooLong)
		return nil
	}
	existing := s.nodes[path]
	size := s.bytes + len(body)
	if existing != nil {
		size -= len(existing.body)
	}
	if size > fixtureStoreLimit || (existing == nil && len(s.nodes) >= fixtureNodeLimit) {
		http.Error(w, "mock fixture storage limit exceeded", http.StatusInsufficientStorage)
		return nil
	}
	var id string
	if existing != nil {
		id = existing.id
		dir = existing.dir
	} else {
		s.nextID++
		id = fmt.Sprintf("id-%d", s.nextID)
	}
	path = strings.Clone(path)
	n := &node{name: base(path), dir: dir, body: body, id: id, mtime: time.Now()}
	s.nodes[path] = n
	s.bytes = size
	return n
}

func (s *store) remove(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	path = normalise(path)
	if _, ok := s.nodes[path]; !ok {
		return false
	}
	// A directory takes its contents with it.
	for p, n := range s.nodes {
		if p == path || strings.HasPrefix(p, path+"/") {
			s.bytes -= len(n.body)
			delete(s.nodes, p)
		}
	}
	return true
}

func (s *store) move(from, to string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	from, to = normalise(from), normalise(to)
	if len(to) > fixturePathLimit {
		return false
	}
	to = strings.Clone(to)
	n, ok := s.nodes[from]
	if !ok {
		return false
	}
	if from == to {
		return true
	}
	if old := s.nodes[to]; old != nil {
		s.bytes -= len(old.body)
	}
	delete(s.nodes, from)
	moved := *n
	moved.name = base(to)
	s.nodes[to] = &moved
	return true
}

// children returns the direct children of a directory, in name order so
// listings are stable.
func (s *store) children(path string) []struct {
	Path string
	Node *node
} {
	s.mu.Lock()
	defer s.mu.Unlock()

	path = normalise(path)
	prefix := path
	if prefix != "/" {
		prefix += "/"
	}

	var out []struct {
		Path string
		Node *node
	}
	for p, n := range s.nodes {
		if p == path || !strings.HasPrefix(p, prefix) {
			continue
		}
		if strings.Contains(strings.TrimPrefix(p, prefix), "/") {
			continue
		}
		out = append(out, struct {
			Path string
			Node *node
		}{p, n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func normalise(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if p == "" {
		return "/"
	}
	return p
}

func base(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// writeContent writes body, honouring a bytes Range request as the three
// hosted APIs do: 206 with Content-Range for a satisfiable range, 416 at or
// past the end, and 200 without a Range header.
func writeContent(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Accept-Ranges", "bytes")
	rng := r.Header.Get("Range")
	if !strings.HasPrefix(rng, "bytes=") {
		_, _ = w.Write(body)
		return
	}
	spec := strings.TrimPrefix(rng, "bytes=")
	startText, endText, ok := strings.Cut(spec, "-")
	if !ok {
		_, _ = w.Write(body)
		return
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil || start < 0 {
		_, _ = w.Write(body)
		return
	}
	end := int64(len(body)) - 1
	if endText != "" {
		parsed, err := strconv.ParseInt(endText, 10, 64)
		if err != nil {
			_, _ = w.Write(body)
			return
		}
		end = parsed
	}
	if start >= int64(len(body)) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(body)))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if end >= int64(len(body)) {
		end = int64(len(body)) - 1
	}
	if end < start {
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(body[start : end+1])
}

// writeThumbnail answers with text, not an image: no driver decodes one, and
// naming the size and the file shows that both reached the provider.
func writeThumbnail(w http.ResponseWriter, size, path string) {
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = fmt.Fprintf(w, "thumbnail %s %s", size, path)
}

func main() {
	addr := os.Getenv("MOCKAPI_ADDR")
	if addr == "" {
		addr = ":8081"
	}

	s := newStore()
	mux := http.NewServeMux()

	// Token endpoints. Each driver is pointed at its own prefix, so each gets
	// its own, and any credentials are accepted: what is under test is the
	// driver's handling of the exchange, not the exchange itself.
	token := func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK,
			`{"access_token":"mock-token","expires_in":3600,"token_type":"Bearer"}`)
	}
	tokenInfo := func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, `{"expires_in":3600}`)
	}
	for _, prefix := range []string{"", "/gdrive", "/onedrive", "/dropbox"} {
		mux.HandleFunc(prefix+"/token", token)
		mux.HandleFunc(prefix+"/oauth2/v1/tokeninfo", tokenInfo)
	}

	registerDropbox(mux, s)
	registerDrive(mux, s)
	registerGraph(mux, s)
	registerUpload(mux, s)

	log.Printf("mock api listening on %s", addr)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

// jsonArg decodes a request argument, which Dropbox sends as a JSON body on
// API routes and as a header on content routes.
func jsonArg(r *http.Request) map[string]any {
	var raw []byte
	if h := r.Header.Get("Dropbox-API-Arg"); h != "" {
		raw = []byte(h)
	} else {
		raw, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func argString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// decodeJSON is a thin wrapper so the route files do not each import
// encoding/json for one call.
func decodeJSON(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// registerUpload serves the chunked upload URL a Graph upload session hands
// back. Chunks arrive with a Content-Range, and the last one completes the
// file.
func registerUpload(mux *http.ServeMux, s *store) {
	var mu sync.Mutex
	partial := map[string][]byte{}
	partialBytes := 0

	mux.HandleFunc("/onedrive/upload", func(w http.ResponseWriter, r *http.Request) {
		path := normalise(r.URL.Query().Get("path"))
		if len(path) > fixturePathLimit {
			http.Error(w, "mock fixture path too long", http.StatusRequestURITooLong)
			return
		}
		path = strings.Clone(path)
		var first, last, size int
		ranges := r.Header.Get("Content-Range")
		if ranges != "" {
			if _, err := fmt.Sscanf(ranges, "bytes %d-%d/%d", &first, &last, &size); err != nil ||
				first < 0 || last < first || last >= size || size > fixtureBodyLimit {
				http.Error(w, "invalid or oversized fixture range", http.StatusRequestEntityTooLarge)
				return
			}
		}

		body, ok := readFixtureBody(w, r)
		if !ok {
			return
		}
		if ranges == "" {
			size = len(body)
			last = size - 1
		}
		if len(body) != last+1-first {
			http.Error(w, "fixture chunk does not match range", http.StatusBadRequest)
			return
		}
		mu.Lock()
		previous := partial[path]
		if first != len(previous) {
			mu.Unlock()
			http.Error(w, "unexpected fixture chunk offset", http.StatusConflict)
			return
		}
		done := last+1 == size
		if !done && (partialBytes+len(body) > fixtureStoreLimit ||
			(previous == nil && len(partial) >= fixtureNodeLimit)) {
			mu.Unlock()
			http.Error(w, "mock fixture upload limit exceeded", http.StatusInsufficientStorage)
			return
		}
		total := append(previous, body...)
		if done {
			partialBytes -= len(previous)
			delete(partial, path)
		} else {
			partialBytes += len(body)
			partial[path] = total
		}
		mu.Unlock()

		if !done {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if n := s.put(w, path, false, total); n != nil {
			writeJSON(w, http.StatusCreated, graphMeta(n))
		}
	})
}
