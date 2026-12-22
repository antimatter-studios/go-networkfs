package sftp

import (
	"errors"
	"fmt"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// statFSAttempts bounds how often checkStatFS reads a disk that keeps moving.
const statFSAttempts = 200

// errStatFSNeverSettled is a disk that moved during every attempt, so the
// driver's answer was never compared with anything.
var errStatFSNeverSettled = errors.New("the disk never settled, so StatFS was not checked")

// checkStatFS requires the driver's answer to equal the host's, to the byte.
//
// Something else may write to the disk meanwhile, so the host is read on both
// sides of the driver. Only when those two readings agree is there one answer
// the driver has to give; when they differ, all three are taken again. pause
// runs between attempts.
func checkStatFS(driver, host func() (api.FSInfo, error), pause func()) error {
	for attempt := range statFSAttempts {
		if attempt > 0 {
			pause()
		}
		before, err := host()
		if err != nil {
			return fmt.Errorf("host statfs: %w", err)
		}
		got, err := driver()
		if err != nil {
			return fmt.Errorf("StatFS: %w", err)
		}
		after, err := host()
		if err != nil {
			return fmt.Errorf("host statfs: %w", err)
		}
		if before == after {
			return compareStatFS(got, before)
		}
	}
	return fmt.Errorf("%w (%d attempts)", errStatFSNeverSettled, statFSAttempts)
}

// compareStatFS names every field that differs.
func compareStatFS(got, want api.FSInfo) error {
	var errs []error
	if got.Total == 0 {
		errs = append(errs, errors.New("Total = 0, want a positive filesystem size"))
	}
	for _, f := range []struct {
		name      string
		got, want uint64
	}{
		{"Total", got.Total, want.Total},
		{"Free", got.Free, want.Free},
		{"Available", got.Available, want.Available},
		{"Used", got.Used, want.Used},
	} {
		if f.got != f.want {
			errs = append(errs, fmt.Errorf("%s = %d, want %d", f.name, f.got, f.want))
		}
	}
	return errors.Join(errs...)
}
