// Package sentinel makes a client library's error match one of the errors
// pkg/api declares, without hiding the library's own.
package sentinel

type wrapped struct {
	error
	sentinel error
}

func (e *wrapped) Unwrap() []error { return []error{e.error, e.sentinel} }

// Wrap returns err so that errors.Is also matches sentinel. It reads as err
// does, and errors.Is and errors.As still reach err.
func Wrap(err, sentinel error) error { return &wrapped{err, sentinel} }
