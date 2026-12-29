package webdav

// Revisions and conditional mutations (api.ConditionalDriver).
//
// A WebDAV resource's revision is its entity tag, reported by PROPFIND as
// DAV:getetag. A conditional mutation hands that tag back to the server in an
// RFC 4918 If header, one tagged list per resource the condition is about:
//
//	If: <http://host/dav/a.txt> (["etag-a"]) <http://host/dav/b.txt> (["etag-b"])
//
// The server evaluates the header while it applies the method and answers 412
// Precondition Failed when a resource is not at its tag, so the check and the
// change are one step on the server. Nothing here reads the remote state
// first and decides for itself.
//
// WHY THE If HEADER AND NOT If-Match. If-Match applies to the request URI
// alone, and a save is a MOVE of a temporary upload whose condition is about
// the destination, which only a tagged If list can name. If-Match also uses
// strong comparison, so a weak tag (Apache's for a file changed in the last
// second) would never match. A server that implements the If header for
// locks but cannot evaluate an entity tag in it -- golang.org/x/net/webdav is
// one -- answers 412 to every such list, so a server that cannot enforce the
// condition fails the operation rather than performing it unconditionally.
//
// AND If-Match AS WELL, for the request URI only. A server can evaluate the
// If header for some resources and not others: lighttpd 1.4.85 ignores an
// entity tag in it for a collection and performs the DELETE or MOVE, while it
// honours If-Match on the same request (#102). So the request URI's own
// revision goes out in both headers when it is a strong tag.
//
// "Absent" -- an empty revision for a save's target or a rename's destination
// -- is Overwrite: F on the MOVE, which RFC 4918 requires the server to refuse
// with 412 when the destination exists.

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"runtime/debug"
	"strings"

	observer "github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/studio-b12/gowebdav"
)

var _ api.ConditionalDriver = (*WebDAVDriver)(nil)

// entityTag is RFC 9110's entity-tag: an optional weak prefix and a quoted
// string of etagc characters. A revision is put inside an If header, so
// anything else -- a bracket, a quote, a control character -- is refused
// rather than sent.
var entityTag = regexp.MustCompile(`^(W/)?"[\x21\x23-\x7e\x80-\xff]*"$`)

func validRevision(revision string) error {
	if revision == "" {
		return api.ErrRevisionRequired
	}
	if !entityTag.MatchString(revision) {
		return &api.DriverError{Code: api.ErrRevisionRequired.Code, Message: fmt.Sprintf("webdav: revision %q is not an entity tag", revision)}
	}
	return nil
}

// resourceURL is the URL gowebdav sends for a full server path, as the
// request URI or as a MOVE's Destination. An If header's tag must name a
// resource the way the request does, or the server cannot match it. It is
// built from the root gowebdav is given, with the mount's authority put back
// as the transport puts it back in the request (#116).
func (m *webdavMount) resourceURL(full string) string {
	return m.authority.restore(gowebdav.PathEscape(gowebdav.Join(gowebdav.FixSlash(m.clientRoot), full)))
}

// condition is one tagged list: the resource at full must be at revision.
type condition struct {
	full     string
	revision string
}

// conditionalTransport sends the one request a conditional operation makes
// and keeps the status of its response.
//
// gowebdav acts on some answers with requests of its own: a MOVE answered 409
// Conflict is followed by an MKCOL of the destination's parents and the MOVE
// again. No precondition covers those -- the MKCOL would recreate a directory
// another client removed (#85), and the repeated MOVE would succeed in the
// directory it recreated -- so once the server has answered the operation's
// request, every further request is refused before it leaves, as is any
// request of another method. The operation then fails on the status of the
// one it sent. A request repeated for authentication (after 401) or to follow
// a redirect is still that request, and is sent.
//
// gowebdav also reduces some statuses to success -- DELETE's 404 among them
// -- so the operation reads the status itself.
type conditionalTransport struct {
	base         http.RoundTripper
	method       string
	answered     bool
	status       int
	transportErr error
}

func (s *conditionalTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if s.answered || request.Method != s.method {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, fmt.Errorf("webdav: conditional %s answered %d: refused to follow it with %s %s, which no precondition covers",
			s.method, s.status, request.Method, request.URL.Path)
	}
	response, err := s.base.RoundTrip(request)
	if err != nil {
		s.transportErr = err
	}
	if response != nil {
		s.status = response.StatusCode
		redirect := s.status >= 300 && s.status < 400
		s.answered = s.status != http.StatusUnauthorized && !redirect
	}
	return response, err
}

// failure returns the connection's own error when the request never got an
// answer. gowebdav replaces some of those errors with a synthetic status, so
// an operation that wants the real cause must keep it here.
func (s *conditionalTransport) failure(path string) error {
	if s.transportErr == nil {
		return nil
	}
	return fmt.Errorf("webdav: %s %s: %w", s.method, path, s.transportErr)
}

// conditionalClient returns a client for one conditional operation, which
// sends only requests of method and carries conditions as its If header. It
// shares the mount's authorizer and counting transport, and is used by one
// goroutine and then dropped, so the header is never seen by any other
// request.
//
// ifMatch, when not empty, is the request URI's own revision, sent as If-Match
// as well as in the If header: a server may ignore an entity tag in an If
// header -- lighttpd 1.4.85 does for a collection, and performs the DELETE or
// MOVE -- while it honours If-Match (#102). If-Match compares strongly, so
// only a strong tag is sent there; a weak one, which could never match it, is
// left to the If header.
func (m *webdavMount) conditionalClient(method, ifMatch string, conditions ...condition) (*gowebdav.Client, *conditionalTransport) {
	recorder := &conditionalTransport{base: m.transport, method: method}
	client := gowebdav.NewAuthClient(m.clientRoot, m.auth)
	client.SetTransport(recorder)
	if ifMatch != "" && !strings.HasPrefix(ifMatch, "W/") {
		client.SetHeader("If-Match", ifMatch)
	}
	if len(conditions) > 0 {
		lists := make([]string, 0, len(conditions))
		for _, c := range conditions {
			lists = append(lists, fmt.Sprintf("<%s> ([%s])", m.resourceURL(c.full), c.revision))
		}
		client.SetHeader("If", strings.Join(lists, " "))
	}
	return client, recorder
}

// conditionResult maps a conditional request's outcome. 412 is the server
// refusing the precondition. When the request URI is the resource the caller
// observed (observedSource), a 404 means it is no longer there, which is the
// same conflict; a save's request URI is its own temporary upload, whose
// absence is an ordinary failure.
func conditionResult(err error, recorder *conditionalTransport, observedSource bool) error {
	switch {
	case recorder.status == http.StatusPreconditionFailed,
		recorder.status == http.StatusNotFound && observedSource:
		return fmt.Errorf("%w (HTTP %d)", api.ErrPreconditionFailed, recorder.status)
	}
	return err
}

// move issues one MOVE of fullOld to fullNew. The source must be at
// oldRevision unless it is empty (a save's own temporary upload). With an
// empty newRevision the destination must not exist; otherwise it must exist
// at newRevision and is replaced.
//
// A 409 Conflict is RFC 4918's answer when the destination's parent
// collection does not exist. It is reported as ErrNotFound and nothing is
// created: that collection may be a directory another client removed.
func (m *webdavMount) move(fullOld, fullNew, oldRevision, newRevision string) error {
	var conditions []condition
	if oldRevision != "" {
		conditions = append(conditions, condition{fullOld, oldRevision})
	}
	if newRevision != "" {
		conditions = append(conditions, condition{fullNew, newRevision})
	}
	client, recorder := m.conditionalClient("MOVE", oldRevision, conditions...)
	err := client.Rename(fullOld, fullNew, newRevision != "")
	if recorder.status == http.StatusConflict {
		return parentConflict(fullNew)
	}
	if recorder.status == http.StatusNotFound && oldRevision == "" && newRevision != "" && m.exists(fullOld) {
		return fmt.Errorf("%w (HTTP 404: %s, which the condition names, does not exist)", api.ErrPreconditionFailed, fullNew)
	}
	if err != nil && successfulMove(recorder.status) {
		return nil
	}
	return conditionResult(err, recorder, oldRevision != "")
}

// uploadIntoExistingDirectory PUTs a conditional save's temporary upload, and
// fails with ErrNotFound when the directory it goes into does not exist.
//
// gowebdav's Write answers a PUT's 404 or 409 -- a server's answer when the
// parent collection is missing; Apache's is 409 -- by MKCOL-ing the missing
// parents and repeating the PUT. No precondition covers that MKCOL: it would
// recreate a directory another client removed before the save's conditional
// MOVE is sent, and a create-only save would then succeed inside it (#90).
// So the PUT goes through a client that sends it and nothing after it.
func (m *webdavMount) uploadIntoExistingDirectory(fullTemporary string, data *io.SectionReader) error {
	client, recorder := m.conditionalClient(http.MethodPut, "")
	err := writeUpload(client, fullTemporary, data)
	if recorder.status == http.StatusNotFound || recorder.status == http.StatusConflict {
		return fmt.Errorf("webdav: PUT %s: %w: its parent collection does not exist (HTTP %d)",
			fullTemporary, api.ErrNotFound, recorder.status)
	}
	return err
}

// A 404 TO A SAVE'S MOVE names the target when the upload is still there.
// RFC 4918 (10.4) has a condition on a resource that does not exist evaluate
// false, and the server answer 412. sabre/dav 4.7 looks the resource up to
// read its entity tag and answers the failed lookup 404 instead (#91). A
// save's MOVE has two resources a 404 can be about: its own temporary upload,
// the request URI, and the target its condition names. The upload's name is
// private to this save, so if it is still there the 404 was about the target:
// another client removed the file this save was conditioned on.

// exists reports whether the server answers a PROPFIND of full.
func (m *webdavMount) exists(full string) bool {
	_, err := m.stat(full)
	return err == nil
}

// CreateFileIfMatch returns a writer that uploads on Close, replacing the file
// at path only while it is at revision; an empty revision creates the file
// only if nothing is at path. The upload goes to a temporary resource first,
// as CreateFile's does, so a refused or failed save leaves the target and its
// directory exactly as they were. A directory that does not exist is never
// created: the save fails with ErrNotFound.
func (d *WebDAVDriver) CreateFileIfMatch(path, revision string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file_if_match")()
	return observer.DoCreate(&d.observed, "create_file_if_match", path,
		func() (io.WriteCloser, error) { return d.createFileIfMatch(path, revision) })
}

func (d *WebDAVDriver) createFileIfMatch(path, revision string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	if revision != "" {
		if err := validRevision(revision); err != nil {
			return nil, err
		}
	}
	full, err := m.safeFullPath(path)
	if err != nil {
		return nil, err
	}
	// The upload stays with the mount it was begun on.
	w := &webdavWriter{mount: m, path: path, upload: m.uploadIntoExistingDirectory}
	w.commit = func(fullTemporary string) error {
		uploaded := m.uploadRevision(fullTemporary)
		if err := m.move(fullTemporary, full, "", revision); err != nil {
			return err
		}
		w.revision = m.confirmRevision(full, uploaded)
		return nil
	}
	return w, nil
}

// THE REVISION A SAVE RETURNS (#84). Neither the PUT nor the MOVE of a save
// reports the revision it created: Apache mod_dav answers both without an
// ETag, and RFC 4918 (section 15.6) makes a MOVE destination's getetag depend
// on its own final state, not on the source's. A Stat of the target after the
// MOVE can report another client's save that landed in between. So the
// revision is established in two steps, neither of which can see anyone
// else's write:
//
//  1. Before the MOVE, the temporary upload is stat'ed for its entity tag.
//     Its name is random and private to this save, so no other client has
//     written it.
//  2. After the MOVE, a HEAD of the target with If-None-Match: <that tag> asks
//     the server whether the target is now at it. 304 is yes (RFC 9110 section
//     13.1.2, weak comparison), and the tag is the revision of what this save
//     wrote. So is 412: the RFC asks for 304 to a GET or HEAD whose
//     If-None-Match matches and 412 to any other method, and sabre/dav 4.7
//     answers a HEAD 412 (#91). Either says the condition evaluated false --
//     the target is at the tag -- and a server answers neither for a tag that
//     does not match. Anything else -- a server that gave the destination a new tag,
//     another client's save landing straight after the MOVE, a server that
//     ignores the header -- is "not confirmed", and the save returns no
//     revision. The answer is only ever the tag this save uploaded, or
//     nothing; never a value the target reported, which could be someone
//     else's.
//
// A failure of either step leaves the save itself successful, with no
// revision.

// uploadRevision is the entity tag of a save's temporary upload, or "".
func (m *webdavMount) uploadRevision(fullTemporary string) string {
	info, err := m.stat(fullTemporary)
	if err != nil || validRevision(info.Revision) != nil {
		return ""
	}
	return info.Revision
}

// confirmRevision returns candidate if the server confirms the resource at
// full is at it, and "" otherwise.
func (m *webdavMount) confirmRevision(full, candidate string) string {
	if candidate == "" {
		return ""
	}
	header := http.Header{}
	header.Set("If-None-Match", candidate)
	// A cache between here and the server must not answer for it.
	header.Set("Cache-Control", "no-cache")
	status, err := m.head(full, header)
	if err != nil || (status != http.StatusNotModified && status != http.StatusPreconditionFailed) {
		return ""
	}
	return candidate
}

// head sends a HEAD for the resource at full with header, authorised the way
// gowebdav authorises its own requests, and returns the response status. A
// redirect is returned, not followed. gowebdav has no HEAD of its own.
func (m *webdavMount) head(full string, header http.Header) (int, error) {
	client := &http.Client{
		Transport:     m.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	auth, _ := m.auth.NewAuthenticator(nil)
	defer auth.Close()
	for {
		request, err := http.NewRequest(http.MethodHead, m.resourceURL(full), nil)
		if err != nil {
			return 0, err
		}
		for key, values := range header {
			request.Header[key] = values
		}
		if err := auth.Authorize(client, request, full); err != nil {
			return 0, err
		}
		response, err := client.Do(request)
		if err != nil {
			return 0, err
		}
		_ = response.Body.Close()
		redo, err := auth.Verify(client, response, full)
		if err != nil {
			return 0, err
		}
		if !redo {
			return response.StatusCode, nil
		}
	}
}

// RemoveIfMatch deletes path only while it is at revision. A directory is
// deleted with its contents; its revision is whatever the server reports for
// the collection, which need not change when something deep inside it does.
func (d *WebDAVDriver) RemoveIfMatch(path, revision string) error {
	defer d.log.Load().Time("remove_if_match")()
	return observer.Do(&d.observed, "remove_if_match", path, func() error { return d.removeIfMatch(path, revision) })
}

func (d *WebDAVDriver) removeIfMatch(path, revision string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][RemoveIfMatch] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 25, Message: fmt.Sprintf("panic in RemoveIfMatch: %v", r)}
		}
	}()

	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	if err := validRevision(revision); err != nil {
		return err
	}
	full, err := m.safeFullPath(path)
	if err != nil {
		return err
	}
	client, recorder := m.conditionalClient(http.MethodDelete, revision, condition{full, revision})
	err = client.Remove(full)
	if failure := recorder.failure(full); failure != nil {
		return failure
	}
	return conditionResult(err, recorder, true)
}

// RenameIfMatch moves oldPath to newPath only while oldPath is at oldRevision.
// An empty newRevision requires newPath to be free; otherwise newPath must be
// at newRevision and is replaced.
func (d *WebDAVDriver) RenameIfMatch(oldPath, newPath, oldRevision, newRevision string) error {
	defer d.log.Load().Time("rename_if_match")()
	return observer.Do(&d.observed, "rename_if_match", oldPath, func() error {
		return d.renameIfMatch(oldPath, newPath, oldRevision, newRevision)
	})
}

func (d *WebDAVDriver) renameIfMatch(oldPath, newPath, oldRevision, newRevision string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][RenameIfMatch] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 26, Message: fmt.Sprintf("panic in RenameIfMatch: %v", r)}
		}
	}()

	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	if err := validRevision(oldRevision); err != nil {
		return err
	}
	if newRevision != "" {
		if err := validRevision(newRevision); err != nil {
			return err
		}
	}
	oldFull, err := m.safeFullPath(oldPath)
	if err != nil {
		return err
	}
	newFull, err := m.safeFullPath(newPath)
	if err != nil {
		return err
	}
	return m.move(oldFull, newFull, oldRevision, newRevision)
}
