package api

import (
	"context"
	"errors"
	"io"
	"testing"
)

// revisionSink is a staged sink whose Close can establish a revision.
type revisionSink struct {
	stagedSink
	revision string
}

func (s *revisionSink) Revision() string { return s.revision }

// conditionalTransferDriver hands out writer for a conditional upload and
// records the revision it was asked to hold the upload to.
type conditionalTransferDriver struct {
	transferDriver
	revisions []string
	refuse    error
}

func (d *conditionalTransferDriver) CreateFileIfMatch(_ int, _, revision string) (io.WriteCloser, error) {
	d.revisions = append(d.revisions, revision)
	return d.writer, d.refuse
}

func (d *conditionalTransferDriver) RemoveIfMatch(int, string, string) error { return nil }
func (d *conditionalTransferDriver) RenameIfMatch(int, string, string, string, string) error {
	return nil
}

func conditionalMount(writer io.WriteCloser) (*conditionalTransferDriver, *MountManager, *Handles) {
	d := &conditionalTransferDriver{transferDriver: transferDriver{writer: writer}}
	m, handles := mounted(d)
	return d, m, handles
}

func TestConditionalUploadReturnsTheRevisionItWrote(t *testing.T) {
	target := &revisionSink{revision: `"next"`}
	d, _, handles := conditionalMount(target)
	h, err := handles.OpenWriteIf(1, "/f", `"held"`)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := handles.Write(h, []byte{payloadByte(0), payloadByte(1)}); status != TransferOK {
		t.Fatal(err)
	}
	revision, err := handles.CommitIf(h)
	if err != nil || revision != `"next"` {
		t.Fatalf("commit: %q, %v", revision, err)
	}
	if len(d.revisions) != 1 || d.revisions[0] != `"held"` || target.closed != 1 || target.at != 2 {
		t.Errorf("revisions %v, closed %d, wrote %d", d.revisions, target.closed, target.at)
	}
	if _, err := handles.CommitIf(h); !errors.Is(err, ErrTransferClosed) {
		t.Errorf("second commit: %v", err)
	}
}

// A conflict at commit is reported as one, with no revision, and so is a
// failure to close for any other reason.
func TestConditionalUploadConflict(t *testing.T) {
	for _, closeErr := range []error{ErrPreconditionFailed, errors.New("server error")} {
		target := &revisionSink{revision: `"not yours"`}
		target.closeErr = closeErr
		_, _, handles := conditionalMount(target)
		h, _ := handles.OpenWriteIf(1, "/f", "")
		revision, err := handles.CommitIf(h)
		if !errors.Is(err, closeErr) || revision != "" {
			t.Errorf("commit: %q, %v", revision, err)
		}
	}
	// Plain commit of a conditional upload publishes under the same condition.
	target := &revisionSink{}
	target.closeErr = ErrPreconditionFailed
	_, _, handles := conditionalMount(target)
	h, _ := handles.OpenWriteIf(1, "/f", "")
	if status, err := handles.Commit(h); status != TransferFailed || !errors.Is(err, ErrPreconditionFailed) {
		t.Errorf("plain commit: %d, %v", status, err)
	}
}

// An upload whose write failed is aborted, never published under any
// revision.
func TestConditionalUploadWithAFailedWrite(t *testing.T) {
	target := &revisionSink{revision: `"r"`}
	target.writeErr = errors.New("disk full")
	_, _, handles := conditionalMount(target)
	h, _ := handles.OpenWriteIf(1, "/f", "")
	_, _ = handles.Write(h, []byte("x"))
	revision, err := handles.CommitIf(h)
	if err == nil || revision != "" || target.closed != 0 || target.aborted != 1 {
		t.Errorf("commit: %q, %v; closed %d, aborted %d", revision, err, target.closed, target.aborted)
	}
}

// A writer that cannot name what it wrote yields no revision.
func TestConditionalUploadWithoutARevision(t *testing.T) {
	_, _, handles := conditionalMount(&sink{})
	h, _ := handles.OpenWriteIf(1, "/f", "")
	if revision, err := handles.CommitIf(h); err != nil || revision != "" {
		t.Errorf("commit: %q, %v", revision, err)
	}
}

func TestConditionalUploadRefusals(t *testing.T) {
	_, plain := mounted(&transferDriver{writer: &sink{}})
	if h, err := plain.OpenWriteIf(1, "/f", ""); h != 0 || !errors.Is(err, ErrConditionNotSupported) {
		t.Errorf("unsupported: %d, %v", h, err)
	}
	if _, err := plain.OpenWriteIf(2, "/f", ""); !errors.Is(err, ErrMountNotFound) {
		t.Errorf("no mount: %v", err)
	}

	d, _, handles := conditionalMount(&revisionSink{})
	d.refuse = ErrRevisionRequired
	if h, err := handles.OpenWriteIf(1, "/f", "junk"); h != 0 || !errors.Is(err, ErrRevisionRequired) {
		t.Errorf("refused by the driver: %d, %v", h, err)
	}

	// CommitIf publishes only what was opened with a condition.
	target, source := &revisionSink{}, &generated{size: 1}
	d, _, handles = conditionalMount(target)
	d.reader = source
	up, _ := handles.OpenWrite(1, "/f")
	down, _ := handles.OpenRead(1, "/f")
	if _, err := handles.CommitIf(up); !errors.Is(err, ErrNotConditional) {
		t.Errorf("unconditional upload: %v", err)
	}
	if _, err := handles.CommitIf(down); !errors.Is(err, ErrWrongDirection) {
		t.Errorf("download: %v", err)
	}
	if _, err := handles.CommitIf(99); !errors.Is(err, ErrTransferClosed) {
		t.Errorf("no handle: %v", err)
	}
	if target.closed != 0 {
		t.Error("a refused commit published the upload")
	}
	if status, _ := handles.Abort(up); status != TransferOK {
		t.Error("the refused upload did not stay open")
	}
}

func TestUnmountAbandonsAConditionalUpload(t *testing.T) {
	target := &revisionSink{}
	_, m, handles := conditionalMount(target)
	h, _ := handles.OpenWriteIf(1, "/f", "")
	if err := m.Unmount(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if revision, err := handles.CommitIf(h); !errors.Is(err, ErrTransferEnded) || revision != "" {
		t.Errorf("commit: %q, %v", revision, err)
	}
	if target.closed != 0 || target.aborted != 1 {
		t.Errorf("closed %d, aborted %d", target.closed, target.aborted)
	}
}
