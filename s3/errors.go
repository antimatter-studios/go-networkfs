package s3

import (
	"context"
	"errors"
	"net/http"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/minio/minio-go/v7"
)

// sentinelError is an S3 error that also matches one of the api sentinels. It
// reads as S3's error, and errors.As finds the minio.ErrorResponse in it.
type sentinelError struct {
	error
	sentinel error
}

func (e *sentinelError) Unwrap() []error { return []error{e.error, e.sentinel} }

// mapError makes an error of the S3 client match the api sentinel for its
// kind. Any other error is returned as it is.
//
// Only a missing key is a missing file: a bucket that is gone says nothing
// about one file. A 403 is a refused credential or permission, except for an
// archived object, which has to be restored before anyone can read it.
func mapError(err error) error {
	var response minio.ErrorResponse
	if !errors.As(err, &response) {
		return err
	}
	switch {
	case response.Code == minio.NoSuchKey:
		return &sentinelError{err, api.ErrNotFound}
	case response.StatusCode == http.StatusForbidden && response.Code != minio.InvalidObjectState:
		return &sentinelError{err, api.ErrPermissionDenied}
	}
	return err
}

// isMissingKey reports whether S3 answered that there is no such object.
func isMissingKey(err error) bool {
	return minio.ToErrorResponse(err).Code == minio.NoSuchKey
}

// mapHeadError is mapError for the answer to an object's HEAD. That answer has
// no body, so the client reports every 404 as a missing key; asking about the
// bucket tells whether it is the bucket that is missing.
func (m *s3Mount) mapHeadError(ctx context.Context, err error) error {
	if isMissingKey(err) {
		if exists, bucketErr := m.client.BucketExists(ctx, m.bucket); bucketErr == nil && !exists {
			return minio.ErrorResponse{
				StatusCode: http.StatusNotFound,
				Code:       minio.NoSuchBucket,
				Message:    "The specified bucket does not exist.",
				BucketName: m.bucket,
			}
		}
	}
	return mapError(err)
}
