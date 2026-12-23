package gdrive

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// APIError is an error answer of the Drive API. errors.Is matches it with
// api.ErrNotFound for a 404, and with api.ErrPermissionDenied for a 403 that
// refuses permission.
type APIError struct {
	prefix string
	status int
	reason string
	body   string
}

// newAPIError reads Drive's answer. prefix says which kind of request failed.
func newAPIError(prefix string, status int, body []byte) *APIError {
	var answer struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	e := &APIError{prefix: prefix, status: status, body: string(body)}
	// A body that is not Drive's JSON gives no reason.
	if json.Unmarshal(body, &answer) == nil && len(answer.Error.Errors) > 0 {
		e.reason = answer.Error.Errors[0].Reason
	}
	return e
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s HTTP %d: %s", e.prefix, e.status, e.body)
}

// HTTPStatus is the status Drive answered with.
func (e *APIError) HTTPStatus() int { return e.status }

// Reason is Drive's own code for the error, such as
// "insufficientFilePermissions", or "" when the answer had none.
func (e *APIError) Reason() string { return e.reason }

// Unwrap returns the api sentinel for the error, or nil.
func (e *APIError) Unwrap() error {
	switch {
	case e.status == http.StatusNotFound:
		return api.ErrNotFound
	case e.status == http.StatusForbidden && !forbiddenByLimit(e.reason):
		return api.ErrPermissionDenied
	}
	return nil
}

// forbiddenByLimit reports whether a 403 with this reason is about a limit, or
// about a request Drive does not support, rather than about permission. A
// reason it does not know is a refusal.
// https://developers.google.com/workspace/drive/api/guides/handle-errors
func forbiddenByLimit(reason string) bool {
	switch reason {
	case "teamDriveHierarchyTooDeep", "teamDrivesFolderMoveInNotSupported", "teamDrivesParentLimit",
		"fileNotDownloadable", "fileNotExportable":
		return true
	}
	// Rate, storage, item count, folder depth and export size.
	return strings.HasSuffix(reason, "LimitExceeded") || strings.HasSuffix(reason, "QuotaExceeded")
}
