package dropbox

import (
	"errors"

	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox/files"
)

// isNotFound reports whether Dropbox answered that the path of the request
// does not exist. The SDK has an error type for each route, and each keeps
// the lookup's answer in a place of its own.
func isNotFound(err error) bool {
	var (
		metadata     files.GetMetadataAPIError
		list         files.ListFolderAPIError
		listContinue files.ListFolderContinueAPIError
		download     files.DownloadAPIError
		thumbnail    files.GetThumbnailV2APIError
		remove       files.DeleteV2APIError
		move         files.MoveV2APIError
		lookup       *files.LookupError
	)
	switch {
	case errors.As(err, &metadata) && metadata.EndpointError != nil:
		lookup = metadata.EndpointError.Path
	case errors.As(err, &list) && list.EndpointError != nil:
		lookup = list.EndpointError.Path
	case errors.As(err, &listContinue) && listContinue.EndpointError != nil:
		lookup = listContinue.EndpointError.Path
	case errors.As(err, &download) && download.EndpointError != nil:
		lookup = download.EndpointError.Path
	case errors.As(err, &thumbnail) && thumbnail.EndpointError != nil:
		lookup = thumbnail.EndpointError.Path
	case errors.As(err, &remove) && remove.EndpointError != nil:
		lookup = remove.EndpointError.PathLookup
	case errors.As(err, &move) && move.EndpointError != nil:
		lookup = move.EndpointError.FromLookup
	}
	return lookup != nil && lookup.Tag == files.LookupErrorNotFound
}
