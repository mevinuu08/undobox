package agent

import (
	"testing"
	"time"

	"github.com/mevinuu08/undobox/internal/core"
)

func TestPause(t *testing.T) {
	for _, c := range []struct {
		r     *core.Report
		quiet time.Duration
		want  time.Duration
	}{
		{nil, 0, 10 * time.Second},
		{&core.Report{}, 0, 3 * time.Second},
		{&core.Report{Took: time.Second}, 0, 20 * time.Second},
		{&core.Report{Took: time.Second}, time.Hour, 15 * time.Second},
		{&core.Report{Took: time.Millisecond}, time.Hour, 3 * time.Second},
		{&core.Report{NewBytes: 100 << 20}, 0, 200 * time.Second},
		{&core.Report{NewBytes: 1 << 40}, 0, 5 * time.Minute}, // never switched off by a huge file
	} {
		if got := Pause(c.r, c.quiet); got != c.want {
			t.Errorf("Pause(%+v) = %v, want %v", c.r, got, c.want)
		}
	}
}

// Different sessions must not share a note, whatever they call themselves.
func TestNotesPerSession(t *testing.T) {
	t.Setenv(core.EnvHome, t.TempDir())
	for _, s := range []string{"warned-s/..", "warned-t/..", "warned-..", "warned-s\x00"} {
		if !firstTime(s) || firstTime(s) {
			t.Errorf("%q", s)
		}
	}
}
