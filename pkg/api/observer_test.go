package api

import (
	"context"
	"testing"
	"time"
)

type countingObserver struct{ starts, ends int }

func (o *countingObserver) OpStart(string, string)                     { o.starts++ }
func (o *countingObserver) OpEnd(string, string, error, time.Duration) { o.ends++ }

func TestObserverTravelsInTheContext(t *testing.T) {
	observer := &countingObserver{}
	if got := ObserverFromContext(WithObserver(context.Background(), observer)); got != Observer(observer) {
		t.Errorf("ObserverFromContext = %v, want the attached observer", got)
	}
}

func TestObserverDefaultsToDoingNothing(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"none": context.Background(),
		"nil":  WithObserver(context.Background(), nil),
	} {
		if got := ObserverFromContext(ctx); got != Observer(NopObserver{}) {
			t.Errorf("%s: ObserverFromContext = %v, want NopObserver", name, got)
		}
	}
}

// observedDriver reports the observer its mount was given.
type observedDriver struct {
	Driver
	got *Observer
}

func (d observedDriver) Mount(ctx context.Context, _ map[string]string) error {
	*d.got = ObserverFromContext(ctx)
	return nil
}

func TestMountManagerPassesTheObserverOn(t *testing.T) {
	const driverType = 9194
	var got Observer
	RegisterDriver(driverType, func() Driver { return observedDriver{got: &got} })
	defer delete(registry, driverType)
	observer := &countingObserver{}
	if err := NewMountManager().Mount(WithObserver(context.Background(), observer), 7, driverType, nil); err != nil {
		t.Fatal(err)
	}
	if got != Observer(observer) {
		t.Errorf("the driver was mounted with observer %v, want the attached one", got)
	}
}
