package webdav

import (
	"context"
	"fmt"
	"os"
	"runtime/debug"

	observer "github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var _ api.RenameOverer = (*WebDAVDriver)(nil)

// RenameOver moves oldPath to newPath in one MOVE, replacing an existing
// target. RFC 4918 requires the server to replace the destination when
// Overwrite is T (the default), in one request, so a concurrent reader sees
// either the old target or the source's contents, never a missing target. A
// failure leaves both paths as they were.
func (d *WebDAVDriver) RenameOver(ctx context.Context, oldPath, newPath string) (err error) {
	defer d.log.Load().Time("rename_over")()
	defer d.enterContext(ctx)()
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][RenameOver] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 27, Message: fmt.Sprintf("panic in RenameOver: %v", r)}
		}
	}()
	return observer.AwaitErr(ctx, &d.observed, "rename_over", oldPath, func() error { return d.rename("rename_over", oldPath, newPath) })
}
