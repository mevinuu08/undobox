package e2e

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func copyProgram(t *testing.T, to string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(to), 0o755))
	in, err := os.Open(bin)
	must(t, err)
	defer in.Close()
	out, err := os.OpenFile(to+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	must(t, err)
	_, err = io.Copy(out, in)
	must(t, err)
	must(t, out.Close())
	must(t, os.Rename(to+".new", to))
}

func (b *box) with(prog, input string, args ...string) string {
	b.t.Helper()
	c := b.cmd(args...)
	c.Path, c.Args[0], c.Stdin = prog, prog, strings.NewReader(input)
	out, err := c.CombinedOutput()
	if err != nil {
		b.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

// After the program was moved, the login start and the hook name a file that
// is gone. That must be said, and the new place must take over.
func TestMovedProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("would change the login start of the person who runs the tests")
	}
	b := newBox(t)
	base := filepath.Dir(b.dir)
	b.env = append(b.env, "HOME="+base, "XDG_CONFIG_HOME="+filepath.Join(base, "conf"), "CLAUDE_CONFIG_DIR="+filepath.Join(base, "claude"))
	old, now := filepath.Join(base, `an "old" $pl'ace %x \y`+" `z`", "undobox"), filepath.Join(base, "new", "undobox")
	copyProgram(t, old)
	b.with(old, "", "login", "on")
	b.with(old, "", "hook", "install", "--yes", "--strict")
	if s := b.with(old, "", "status"); strings.Contains(s, "PROBLEM") {
		t.Fatal(s)
	}
	copyProgram(t, now)
	must(t, os.Remove(old))
	if s := b.with(now, "", "status"); strings.Count(s, "PROBLEM: UndoBox was moved") != 2 {
		t.Error("not said:", s)
	}
	b.with(now, "", "background", "on")
	defer b.with(now, "", "background", "off")
	if s := b.with(now, "", "status"); strings.Contains(s, "PROBLEM") {
		t.Error("not repaired:", s)
	}
	set, err := os.ReadFile(filepath.Join(base, "claude", "settings.json"))
	must(t, err)
	if !strings.Contains(string(set), now) || strings.Contains(string(set), "old") || strings.Count(string(set), "--strict") == 0 {
		t.Error(string(set))
	}
}

// When an update replaces the program, the background check changes over too.
func TestUpdatedProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not let a running program be replaced")
	}
	b := newBox(t)
	base := filepath.Dir(b.dir)
	b.env = append(b.env, "HOME="+base, "XDG_CONFIG_HOME="+filepath.Join(base, "conf"))
	prog := filepath.Join(base, "bin", "undobox")
	copyProgram(t, prog)
	b.with(prog, "", "background", "on")
	defer b.with(prog, "", "background", "off")
	pid := func() int {
		var g struct{ PID int }
		x, _ := os.ReadFile(filepath.Join(b.home, "guard.json"))
		json.Unmarshal(x, &g)
		return g.PID
	}
	first := pid()
	if first == 0 {
		t.Fatal("not running")
	}
	copyProgram(t, prog)
	for end := time.Now().Add(25 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if p := pid(); p != 0 && p != first {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the old program goes on")
		}
	}
	for end := time.Now().Add(10 * time.Second); exec.Command("kill", "-0", strconv.Itoa(first)).Run() == nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the old one did not end")
		}
	}
}

func TestMovedCommand(t *testing.T) {
	b := newBox(t)
	must(t, os.WriteFile(filepath.Join(b.dir, "a"), []byte("x"), 0o644))
	b.undobox("protect", "--no-background")
	to := b.dir + " 2"
	must(t, os.Rename(b.dir, to))
	b.undobox("moved", b.dir, to)
	b.dir = to
	b.undobox("save")
	if s := b.undobox("status"); strings.Contains(s, "PROBLEM") || !strings.Contains(s, " 2") {
		t.Error(s)
	}
}
