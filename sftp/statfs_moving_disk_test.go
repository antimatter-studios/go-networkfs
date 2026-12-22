package sftp

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// movingDisk is a filesystem something else writes to: each of its first
// moves readings, whoever takes it, finds less free space than the one before.
type movingDisk struct {
	moves    int
	readings int
}

func (m *movingDisk) read() (api.FSInfo, error) {
	written := uint64(min(m.readings, m.moves)) * 4096
	m.readings++
	const total, free, reserved = 1 << 30, 1 << 29, 1 << 20
	return api.FSInfo{
		Total:     total,
		Free:      free - written,
		Available: free - reserved - written,
		Used:      total - free + written,
	}, nil
}

func noPause() {}

// A correct driver passes however the disk moves before it settles.
func TestStatFSCheckAcceptsACorrectDriverOnAMovingDisk(t *testing.T) {
	for moves := range 8 {
		t.Run(fmt.Sprintf("moves=%d", moves), func(t *testing.T) {
			disk := &movingDisk{moves: moves}
			if err := checkStatFS(disk.read, disk.read, noPause); err != nil {
				t.Errorf("a correct driver was refused: %v", err)
			}
		})
	}
}

// A wrong field is refused by name, on a still disk and on one that settles.
func TestStatFSCheckRefusesAWrongDriver(t *testing.T) {
	for _, tc := range []struct {
		field  string
		breaks func(*api.FSInfo)
	}{
		{"Total", func(i *api.FSInfo) { i.Total++ }},
		{"Total", func(i *api.FSInfo) { i.Total = 0 }},
		{"Free", func(i *api.FSInfo) { i.Free++ }},
		{"Available", func(i *api.FSInfo) { i.Available = i.Free }},
		{"Used", func(i *api.FSInfo) { i.Used-- }},
	} {
		for _, moves := range []int{0, 5} {
			t.Run(fmt.Sprintf("%s/moves=%d", tc.field, moves), func(t *testing.T) {
				disk := &movingDisk{moves: moves}
				driver := func() (api.FSInfo, error) {
					info, err := disk.read()
					tc.breaks(&info)
					return info, err
				}
				err := checkStatFS(driver, disk.read, noPause)
				if err == nil {
					t.Fatalf("a wrong %s was accepted", tc.field)
				}
				if errors.Is(err, errStatFSNeverSettled) {
					t.Fatalf("the disk settled, but the check says: %v", err)
				}
				lines := strings.Split(err.Error(), "\n")
				for _, line := range lines {
					if !strings.HasPrefix(line, tc.field+" = ") {
						t.Errorf("a wrong %s was reported as %q", tc.field, line)
					}
				}
			})
		}
	}
}

// A disk that never settles is a failure that says so, after a bounded number
// of readings.
func TestStatFSCheckFailsWhenTheDiskNeverSettles(t *testing.T) {
	const never = 1 << 16
	disk := &movingDisk{moves: never}
	err := checkStatFS(disk.read, disk.read, noPause)
	if !errors.Is(err, errStatFSNeverSettled) {
		t.Errorf("err = %v, want %v", err, errStatFSNeverSettled)
	}
	if limit := 3 * statFSAttempts; disk.readings > limit {
		t.Errorf("the disk was read %d times, want at most %d", disk.readings, limit)
	}
}

// A reading that fails is a failure, not another attempt.
func TestStatFSCheckReportsAFailedReading(t *testing.T) {
	broken := errors.New("broken")
	fails := func() (api.FSInfo, error) { return api.FSInfo{}, broken }
	disk := &movingDisk{}
	if err := checkStatFS(fails, disk.read, noPause); !errors.Is(err, broken) {
		t.Errorf("driver failure: err = %v, want %v", err, broken)
	}
	if err := checkStatFS(disk.read, fails, noPause); !errors.Is(err, broken) {
		t.Errorf("host failure: err = %v, want %v", err, broken)
	}
}
