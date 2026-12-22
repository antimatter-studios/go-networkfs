package webdav

// Reading PROPFIND answers: a directory listed as the server sends it
// (api.DirStreamer; ListDir is this listing collected), and one resource
// described (stat).
//
// gowebdav's ReadDir and Stat are not used: an answer that ends early or cannot
// be decoded stops their loop without an error. ReadDir then returns what had
// arrived as the whole directory (#152), and Stat of an answer that described
// nothing returns a nil file with a nil error (#154). ReadDir also gathers
// every entry before it returns. The same requests are made here, with
// gowebdav's authenticator and this mount's transport, and each response is
// handed on as it is decoded, so a directory of any size costs one entry's
// memory. Entries are described as gowebdav describes them.

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"strconv"
	"strings"
	"time"

	observer "github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/studio-b12/gowebdav"
)

var _ api.DirStreamer = (*WebDAVDriver)(nil)

// propfindBody asks for what gowebdav's ReadDir and Stat ask for.
const propfindBody = `<d:propfind xmlns:d='DAV:'>
	<d:prop>
		<d:displayname/>
		<d:resourcetype/>
		<d:getcontentlength/>
		<d:getcontenttype/>
		<d:getetag/>
		<d:getlastmodified/>
	</d:prop>
</d:propfind>`

type listedProps struct {
	Status     string   `xml:"DAV: status"`
	Name       string   `xml:"DAV: prop>displayname,omitempty"`
	Collection xml.Name `xml:"DAV: prop>resourcetype>collection,omitempty"`
	Size       string   `xml:"DAV: prop>getcontentlength,omitempty"`
	ETag       string   `xml:"DAV: prop>getetag,omitempty"`
	Modified   string   `xml:"DAV: prop>getlastmodified,omitempty"`
}

type listedResponse struct {
	Href  string        `xml:"DAV: href"`
	Props []listedProps `xml:"DAV: propstat"`
}

// found is the property set the server answered 200 for, if any.
func (r *listedResponse) found() *listedProps {
	for i := range r.Props {
		if strings.Contains(r.Props[i].Status, "200") {
			return &r.Props[i]
		}
	}
	return nil
}

// describe is what props says of a resource, under the name given. Its
// revision is the entity tag exactly as the server sent it, W/ and all: the
// weak tag a server gives a file changed in the last second and the strong one
// it gives the same state later are two strings, and api.SameRevision is what
// tells the caller they name one state (#94).
func describe(name string, props *listedProps) api.FileInfo {
	modified, err := time.Parse(time.RFC1123, props.Modified)
	if err != nil {
		modified = time.Unix(0, 0)
	}
	info := api.FileInfo{
		Name:     name,
		ModTime:  modified.Unix(),
		Mode:     0664,
		Revision: strings.TrimSpace(props.ETag),
	}
	if props.Collection.Local == "collection" {
		info.IsDir = true
		info.Mode = uint32(0775 | os.ModeDir)
	} else if size, err := strconv.ParseInt(props.Size, 10, 64); err == nil {
		info.Size = size
	}
	return info
}

// entry describes the resource under the directory the caller named dir.
func (r *listedResponse) entry(props *listedProps, dir string) api.FileInfo {
	name := props.Name
	if href, err := url.PathUnescape(r.Href); err == nil {
		name = pathpkg.Base(href)
	}
	entry := describe(name, props)
	entry.Path = strings.TrimRight(dir, "/") + "/" + name
	return entry
}

// readResponses decodes a multistatus answer, handing each response to take as
// it is read. It returns nil only for an answer read to its end that named at
// least one resource. An error from take ends the reading and is returned as it
// is, marked by taken.
func readResponses(answer io.Reader, take func(*listedResponse) error) (taken bool, err error) {
	decoder := xml.NewDecoder(answer)
	named := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			if !named {
				return false, fmt.Errorf("the answer named no resource: %w", io.ErrUnexpectedEOF)
			}
			return false, nil
		}
		if err != nil {
			return false, err
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "response" {
			continue
		}
		var listed listedResponse
		if err := decoder.DecodeElement(&listed, &start); err != nil {
			return false, err
		}
		named = true
		if err := take(&listed); err != nil {
			return true, err
		}
	}
}

// stat describes the resource at the full server path, as gowebdav's Stat does:
// by the first response with properties, named by its display name, which may
// be empty. An answer that ends early, cannot be decoded or describes no
// resource is an error. Path is left for the caller.
func (m *webdavMount) stat(full string) (api.FileInfo, error) {
	return m.statContext(context.Background(), full)
}

func (m *webdavMount) statContext(ctx context.Context, full string) (api.FileInfo, error) {
	failed := func(err error) (api.FileInfo, error) {
		return api.FileInfo{}, gowebdav.NewPathErrorErr("ReadDir", full, err)
	}
	response, err := m.propfind(ctx, full, "0")
	if err != nil {
		return failed(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusMultiStatus {
		return api.FileInfo{}, gowebdav.NewPathError("PROPFIND", full, response.StatusCode)
	}
	var info api.FileInfo
	described := false
	if _, err := readResponses(response.Body, func(listed *listedResponse) error {
		if props := listed.found(); props != nil && !described {
			info, described = describe(props.Name, props), true
		}
		return nil
	}); err != nil {
		return failed(err)
	}
	if !described {
		return failed(errors.New("the answer described no resource"))
	}
	return info, nil
}

// ListDirFunc implements api.DirStreamer. The request stays open while yield
// runs, so a server that gives up on a slow reader ends the listing with an
// error.
func (d *WebDAVDriver) ListDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	return observer.List(&d.observed, path, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
}

func (d *WebDAVDriver) listDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	done, yield := d.log.Load().TimeListing(yield)
	defer done()
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}
	resolved, err := m.safeFullPath(path)
	if err != nil {
		return err
	}
	full := gowebdav.FixSlashes(resolved)
	// failed reports err as the listing's failure, or the context's end when
	// that is what broke the request off.
	failed := func(err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return gowebdav.NewPathErrorErr("ReadDir", full, err)
	}
	response, err := m.propfind(ctx, full, "1")
	if err != nil {
		return failed(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusMultiStatus {
		return gowebdav.NewPathError("PROPFIND", full, response.StatusCode)
	}

	// The first response is the directory itself.
	self := true
	stopped, err := readResponses(response.Body, func(listed *listedResponse) error {
		props := listed.found()
		if self {
			self = false
			if props != nil && props.Collection.Local == "collection" {
				return nil
			}
			return gowebdav.NewPathError("ReadDir", full, http.StatusMethodNotAllowed)
		}
		if props == nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return yield(listed.entry(props, path))
	})
	switch {
	case stopped:
		return err
	case err != nil:
		return failed(err)
	}
	return nil
}

// get sends a GET of the full server path with ctx and returns the body.
func (m *webdavMount) get(ctx context.Context, full string) (io.ReadCloser, error) {
	client := &http.Client{Transport: m.transport}
	uri := gowebdav.PathEscape(gowebdav.Join(gowebdav.FixSlash(m.clientRoot), full))
	authenticator, body := m.auth.NewAuthenticator(nil)
	defer authenticator.Close()
	request, err := http.NewRequestWithContext(ctx, "GET", uri, body)
	if err != nil {
		return nil, err
	}
	if err := authenticator.Authorize(client, request, full); err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 400 {
		response.Body.Close()
		return nil, gowebdav.NewPathError("GET", full, response.StatusCode)
	}
	return response.Body, nil
}

// getRange sends a GET of the full server path with a Range header and
// returns at most length bytes from offset. A 416 means no bytes remain.
func (m *webdavMount) getRange(ctx context.Context, full string, offset, length int64) ([]byte, error) {
	client := &http.Client{Transport: m.transport}
	uri := gowebdav.PathEscape(gowebdav.Join(gowebdav.FixSlash(m.clientRoot), full))
	authenticator, body := m.auth.NewAuthenticator(nil)
	defer authenticator.Close()
	request, err := http.NewRequestWithContext(ctx, "GET", uri, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	if err := authenticator.Authorize(client, request, full); err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return nil, io.EOF
	}
	if response.StatusCode >= 400 {
		return nil, gowebdav.NewPathError("GET", full, response.StatusCode)
	}
	if response.StatusCode == http.StatusOK {
		// A server that ignores Range: skip offset bytes, then take length.
		if _, err := io.CopyN(io.Discard, response.Body, offset); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, length))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, io.EOF
	}
	return data, nil
}

// propfind sends a PROPFIND of the full server path to the given depth,
// authenticating as gowebdav's own requests do.
func (m *webdavMount) propfind(ctx context.Context, full, depth string) (*http.Response, error) {
	client := &http.Client{Transport: m.transport}
	uri := gowebdav.PathEscape(gowebdav.Join(gowebdav.FixSlash(m.clientRoot), full))
	var requestBody io.Reader
	if ctx.Done() != nil {
		// A cancellable request carries no body, so the server starts
		// background-reading and cancels the handler's context when the
		// client goes away. An absent PROPFIND body means allprop.
		requestBody = nil
	} else {
		requestBody = strings.NewReader(propfindBody)
	}
	authenticator, body := m.auth.NewAuthenticator(requestBody)
	defer authenticator.Close()
	for {
		request, err := http.NewRequestWithContext(ctx, "PROPFIND", uri, body)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Depth", depth)
		request.Header.Set("Content-Type", "application/xml;charset=UTF-8")
		request.Header.Set("Accept", "application/xml,text/xml")
		request.Header.Set("Accept-Charset", "utf-8")
		request.Header.Set("Accept-Encoding", "")
		if err := authenticator.Authorize(client, request, full); err != nil {
			return nil, err
		}
		response, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		again, err := authenticator.Verify(client, response, full)
		if err == nil && !again {
			return response, nil
		}
		response.Body.Close()
		if err != nil {
			return nil, err
		}
		if body, err = request.GetBody(); err != nil {
			return nil, err
		}
	}
}
