package calldeadline

import (
	"testing"
	"time"
)

// near fails unless a call on mount 1 has about ms left, or none for zero.
func near(t *testing.T, d *Deadlines, what string, ms int) {
	t.Helper()
	ctx, cancel := d.Context(1)
	defer cancel()
	end, ok := ctx.Deadline()
	if ok != (ms > 0) {
		t.Errorf("%s: has a deadline: %v, want %v", what, ok, ms > 0)
		return
	}
	want := time.Duration(ms) * time.Millisecond
	if left := time.Until(end); ok && (left > want || left < want-30*time.Second) {
		t.Errorf("%s: %v left, want %v", what, left, want)
	}
}

func TestWhereADeadlineComesFrom(t *testing.T) {
	const env, fallback, own = 100_000, 200_000, 300_000
	t.Setenv(Env, "")
	d := &Deadlines{}
	near(t, d, "nothing set", 0)
	t.Setenv(Env, "soon")
	near(t, d, "an invalid environment", 0)
	t.Setenv(Env, "-5")
	near(t, d, "a negative environment", 0)
	t.Setenv(Env, "100000")
	near(t, d, "the environment", env)
	d.SetDefault(fallback)
	near(t, d, "the default over the environment", fallback)
	d.Configure(2, map[string]string{"deadline_ms": "300000"})
	near(t, d, "another mount's own", fallback)
	d.Configure(1, map[string]string{"deadline_ms": "300000"})
	near(t, d, "the mount's own over the default", own)
	for _, config := range []map[string]string{{}, {"deadline_ms": "x"}, {"deadline_ms": "-1"}} {
		d.Configure(1, config)
		near(t, d, "a config with no valid deadline", own)
	}
	d.Configure(1, map[string]string{"deadline_ms": "0"})
	near(t, d, "zero", fallback)
	d.Configure(1, map[string]string{"deadline_ms": "300000"})
	d.Forget(1)
	near(t, d, "after an unmount", fallback)
	d.SetDefault(0)
	near(t, d, "the default cleared", env)
}

// A very large timeout must not overflow time.Duration into a negative value
// that expires immediately.
func TestAHugeDeadlineIsInTheFuture(t *testing.T) {
	for name, configure := range map[string]func(*testing.T, *Deadlines){
		"environment": func(t *testing.T, d *Deadlines) {
			t.Setenv(Env, "9223372036854775807")
		},
		"mount config": func(t *testing.T, d *Deadlines) {
			d.Configure(1, map[string]string{"deadline_ms": "9223372036854775807"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := &Deadlines{}
			configure(t, d)
			ctx, cancel := d.Context(1)
			defer cancel()
			end, ok := ctx.Deadline()
			if !ok {
				t.Fatal("no deadline from a huge timeout")
			}
			if !time.Now().Before(end) {
				t.Fatalf("deadline %v is already in the past (now %v)", end, time.Now())
			}
		})
	}
}
