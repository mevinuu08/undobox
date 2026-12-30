package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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

// A folder that is busy, or on a drive that hangs, must not keep the others
// from being saved.
func TestStuckFolderDoesNotStopOthers(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv(core.EnvHome, filepath.Join(base, "store"))
	t.Cleanup(func() { // read-only folders would stop the clean-up
		filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	var ids []string
	for _, n := range []string{"a", "b"} {
		dir := filepath.Join(base, n)
		os.Mkdir(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "f"), []byte("one"), 0o644)
		fc, err := core.Protect(dir, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, fc.ID)
	}
	l, err := core.TryLockHome(filepath.Join("folders", ids[0], "lock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- RunGuard(ctx); close(ended) }()
	t.Cleanup(func() { // Windows cannot delete files that are still open
		l.Close()
		stop()
		<-ended
	})
	saves := func(id string) int {
		c, _ := core.LoadConfig()
		f, err := core.OpenFolder(c, id)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		h, err := f.History(0)
		if err != nil {
			t.Fatal(err)
		}
		if h.Last == nil {
			return 0
		}
		return h.Last.ID
	}
	// After a save the check rests 20 times as long as that took, so on a slow
	// computer the next one can be a good while away.
	const limit = 90 * time.Second
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(limit); !ok(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(end) {
				state, _ := os.ReadFile(guardFile("guard.json"))
				t.Fatalf("%s; the check says %s", what, state)
			}
		}
	}
	wait("the second folder was not saved", func() bool { return saves(ids[1]) > 0 })
	n := saves(ids[1])
	os.WriteFile(filepath.Join(base, "b", "f"), []byte("two!"), 0o644)
	wait("the change in the second folder was not saved", func() bool { return saves(ids[1]) > n })
	if saves(ids[0]) != 0 {
		t.Error("the first folder was not held up, so this test shows nothing")
	}
	l.Close()
	wait("the first folder was not saved once it was free again", func() bool { return saves(ids[0]) > 0 })
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

func TestOlder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"", "0.2.0", true}, {"0.1.0", "0.2.0", true}, {"0.2.0", "0.2.0", false}, {"0.10.0", "0.9.1", false}, {"0.9.9", "0.10.0", true}} {
		if got := older(c.a, c.b); got != c.want {
			t.Errorf("older(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestSettled(t *testing.T) {
	if settled("/private/var/folders/x/T/AppTranslocation/1-2/d/UndoBox.app/Contents/MacOS/UndoBoxApp") == nil {
		t.Error("a Mac's temporary copy was accepted")
	}
	if err := settled("/Applications/UndoBox.app/Contents/MacOS/UndoBoxApp"); err != nil && runtime.GOOS != "windows" {
		t.Error(err)
	}
}

// Someone deleted the whole store by hand. The old check must end, or it would
// go on beside the new one.
func TestGuardEndsWithoutItsStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not let a file in use be deleted")
	}
	home := filepath.Join(t.TempDir(), "store")
	t.Setenv(core.EnvHome, home)
	ended := make(chan error, 1)
	go func() { ended <- RunGuard(t.Context()) }()
	for end := time.Now().Add(10 * time.Second); Guard() == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it did not start")
		}
	}
	os.RemoveAll(home)
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it goes on without a lock")
	}
}
