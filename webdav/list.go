package webdav

// A directory listed as the server sends it (api.DirStreamer). ListDir is this
// listing collected.
//
// gowebdav's ReadDir is not used: an answer that ends early or cannot be
// decoded stops its loop without an error, so it returns what had arrived as
// the whole directory (#152). It also gathers every entry before it returns.
// The same request is made here, with gowebdav's authenticator and this mount's
// transport, and each entry is handed on as it is decoded, so a directory of
// any size costs one entry's memory. Entries are described as gowebdav
// describes them.

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"strconv"
	"strings"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/studio-b12/gowebdav"
)

var _ api.DirStreamer = (*WebDAVDriver)(nil)

// listingBody asks for what gowebdav's ReadDir asks for.
const listingBody = `<d:propfind xmlns:d='DAV:'>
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

// entry describes the resource under the directory the caller named dir.
func (r *listedResponse) entry(props *listedProps, dir string) api.FileInfo {
	name := props.Name
	if href, err := url.PathUnescape(r.Href); err == nil {
		name = pathpkg.Base(href)
	}
	modified, err := time.Parse(time.RFC1123, props.Modified)
	if err != nil {
		modified = time.Unix(0, 0)
	}
	entry := api.FileInfo{
		Name:     name,
		Path:     strings.TrimRight(dir, "/") + "/" + name,
		ModTime:  modified.Unix(),
		Mode:     0664,
		Revision: strings.TrimSpace(props.ETag),
	}
	if props.Collection.Local == "collection" {
		entry.IsDir = true
		entry.Mode = uint32(0775 | os.ModeDir)
	} else if size, err := strconv.ParseInt(props.Size, 10, 64); err == nil {
		entry.Size = size
	}
	return entry
}

// ListDirFunc implements api.DirStreamer. The request stays open while yield
// runs, so a server that gives up on a slow reader ends the listing with an
// error.
func (d *WebDAVDriver) ListDirFunc(ctx context.Context, mountID int, path string, yield func(api.FileInfo) error) error {
	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	full := gowebdav.FixSlashes(d.fullPath(path))
	// failed reports err as the listing's failure, or the context's end when
	// that is what broke the request off.
	failed := func(err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return gowebdav.NewPathErrorErr("ReadDir", full, err)
	}
	response, err := d.propfind(ctx, full)
	if err != nil {
		return failed(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusMultiStatus {
		return gowebdav.NewPathError("PROPFIND", full, response.StatusCode)
	}

	decoder := xml.NewDecoder(response.Body)
	// The first response is the directory itself.
	self := true
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			if self {
				return failed(fmt.Errorf("the answer named no resource: %w", io.ErrUnexpectedEOF))
			}
			return nil
		}
		if err != nil {
			return failed(err)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "response" {
			continue
		}
		var listed listedResponse
		if err := decoder.DecodeElement(&listed, &start); err != nil {
			return failed(err)
		}
		props := listed.found()
		if self {
			self = false
			if props != nil && props.Collection.Local == "collection" {
				continue
			}
			return gowebdav.NewPathError("ReadDir", full, http.StatusMethodNotAllowed)
		}
		if props == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := yield(listed.entry(props, path)); err != nil {
			return err
		}
	}
}

// propfind sends a Depth 1 PROPFIND of the collection at full, authenticating
// as gowebdav's own requests do.
func (d *WebDAVDriver) propfind(ctx context.Context, full string) (*http.Response, error) {
	client := &http.Client{Transport: d.transport}
	uri := gowebdav.PathEscape(gowebdav.Join(gowebdav.FixSlash(d.clientRoot), full))
	authenticator, body := d.auth.NewAuthenticator(strings.NewReader(listingBody))
	defer authenticator.Close()
	for {
		request, err := http.NewRequestWithContext(ctx, "PROPFIND", uri, body)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Depth", "1")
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
