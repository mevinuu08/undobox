// Package agent connects UndoBox to what runs around it: the background
// check, agents started through UndoBox, Claude Code's hooks, and login start.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mevinuu08/undobox/internal/core"
)

type FolderState struct {
	Checked time.Time `json:"checked"`
	Next    time.Time `json:"next"` // when it is looked at again, if that is not soon
	Busy    time.Time `json:"busy"` // since when a check that takes unusually long is running
	Error   string    `json:"error,omitempty"`
}

type GuardState struct {
	PID     int                    `json:"pid"`
	Version string                 `json:"version"`
	Beat    time.Time              `json:"beat"`
	Folders map[string]FolderState `json:"folders"`
}

func guardFile(name string) string {
	h, _ := core.Home()
	return filepath.Join(h, name)
}

// Guard reports the background check's state, or nil if it is not running.
func Guard() *GuardState {
	b, err := os.ReadFile(guardFile("guard.json"))
	if err != nil {
		return nil
	}
	g := &GuardState{}
	if json.Unmarshal(b, g) != nil || !core.PidAlive(g.PID) || time.Since(g.Beat) > 15*time.Minute {
		return nil
	}
	return g
}

// Pause is the wait after a check. It keeps the work under about 5% of the
// time, and slows down when large files keep changing, so they do not fill
// the disk. It never rests for more than five minutes. A large folder where
// nothing has happened for a while is looked at less often, to spare the battery.
func Pause(r *core.Report, quiet time.Duration) time.Duration {
	const least, perSec = 3 * time.Second, 512 << 10
	if r == nil {
		return 10 * time.Second
	}
	if quiet > 2*time.Minute {
		return max(least, min(100*r.Took, 15*time.Second))
	}
	return min(max(least, 20*r.Took, time.Duration(r.NewBytes/perSec)*time.Second), 5*time.Minute)
}

// check is one look at one folder. Each has its own goroutine, so a folder on
// a drive that does not answer cannot keep the others from being saved.
type check struct {
	began time.Time
	done  chan struct{}
	f     *core.Folder // kept for the next check, because it remembers the last state
	rep   *core.Report
	err   error
}

func startCheck(f *core.Folder, c *core.Config, fc core.FolderConf) *check {
	k := &check{began: time.Now(), done: make(chan struct{}), f: f}
	go func() {
		defer close(k.done)
		defer func() {
			if r := recover(); r != nil {
				k.f, k.err = nil, fmt.Errorf("the check failed: %v", r)
			}
		}()
		k.run(c, fc)
	}()
	return k
}

func (k *check) run(c *core.Config, fc core.FolderConf) {
	if k.f == nil {
		if k.f, k.err = core.OpenFolder(c, fc.ID); k.err != nil {
			return
		}
	}
	f := k.f
	f.Conf, f.Conf0 = fc, c
	defer f.Close()
	_, k.rep, k.err = f.Save(true, nil)
	if k.err != nil || k.rep.New {
		k.f = nil // start afresh, so that memory does not grow
	}
}

// ended waits up to d for the check.
func (k *check) ended(d time.Duration) bool {
	select {
	case <-k.done:
		return true
	case <-time.After(d):
		return false
	}
}

// RunGuard checks all background folders until ctx ends or StopGuard is
// called. Only one runs at a time; a second one returns at once. When its
// program file is replaced by an update, the new one takes over.
func RunGuard(ctx context.Context) error {
	updated, err := runGuard(ctx)
	if updated {
		return StartGuard()
	}
	return err
}

func runGuard(ctx context.Context) (updated bool, err error) {
	if _, err := core.LoadConfig(); err != nil {
		return false, err
	}
	l, err := core.TryLockHome("guard.lock")
	if err != nil {
		if errors.Is(err, core.ErrBusy) {
			return false, nil
		}
		return false, err
	}
	defer l.Close()
	os.Remove(guardFile("guard.stop"))
	ours := func() bool { // false once someone deleted the saved copies by hand
		a, err := l.Stat()
		b, err2 := os.Stat(guardFile("guard.lock"))
		return err == nil && err2 == nil && os.SameFile(a, b)
	}
	defer func() {
		if ours() {
			os.Remove(guardFile("guard.json"))
		}
	}()
	state := GuardState{PID: os.Getpid(), Version: core.Version, Folders: map[string]FolderState{}}
	next := map[string]time.Time{}
	checks := map[string]*check{}
	folders := map[string]*core.Folder{}
	changed := map[string]time.Time{}
	defer func() { // let saves that are under way finish, but do not wait for a dead drive
		end := time.Now().Add(5 * time.Second)
		for _, k := range checks {
			k.ended(max(time.Until(end), 0))
		}
	}()
	replaced := watchProgram()
	var told string
	var toldAt time.Time
	for {
		c, err := core.LoadConfig()
		if err == nil {
			seen := map[string]FolderState{}
			for _, fc := range c.Folders {
				if !fc.Background {
					continue
				}
				st, wait := state.Folders[fc.ID], time.Duration(0)
				k := checks[fc.ID]
				if k == nil && !time.Now().Before(next[fc.ID]) {
					// Folders take turns, but a slow one does not hold up the rest.
					k, wait = startCheck(folders[fc.ID], c, fc), 2*time.Second
					checks[fc.ID] = k
					delete(folders, fc.ID)
				}
				if k != nil && k.ended(wait) {
					delete(checks, fc.ID)
					if k.f != nil {
						folders[fc.ID] = k.f
					}
					if k.err != nil {
						st = FolderState{Checked: st.Checked, Error: k.err.Error()}
					} else {
						st = FolderState{Checked: time.Now(), Error: k.rep.Trouble}
					}
					if k.err != nil || k.rep.New || changed[fc.ID].IsZero() {
						changed[fc.ID] = time.Now()
					}
					rest := Pause(k.rep, time.Since(changed[fc.ID]))
					next[fc.ID] = time.Now().Add(rest)
					if rest > 30*time.Second {
						st.Next = next[fc.ID]
					}
				} else if k != nil && time.Since(k.began) > slow {
					st = FolderState{Checked: st.Checked, Busy: k.began}
				}
				seen[fc.ID] = st
				if stopping() {
					return false, nil
				}
			}
			state.Folders = seen
			for id := range folders {
				if _, ok := seen[id]; !ok {
					delete(folders, id)
				}
			}
			for id, k := range checks {
				if _, ok := seen[id]; !ok && k.ended(0) {
					delete(checks, id)
				}
			}
		}
		// Tell the window when something is new, else once a minute: writing
		// every second would keep the disk awake. Round(0) makes this go by the
		// clock on the wall, which goes on while the computer sleeps.
		news := []string{}
		for id, st := range state.Folders {
			news = append(news, id+" "+st.Next.String()+" "+st.Busy.String()+" "+st.Error+" "+strconv.FormatBool(st.Checked.IsZero()))
		}
		slices.Sort(news)
		now := strings.Join(news, "\n")
		state.Beat = time.Now().Round(0)
		if now == told && state.Beat.Sub(toldAt).Abs() < time.Minute {
			// nothing to tell
		} else if b, err := json.Marshal(state); err == nil {
			told, toldAt = now, state.Beat
			tmp := guardFile("guard.json.tmp")
			if os.WriteFile(tmp, b, 0o600) == nil {
				os.Rename(tmp, guardFile("guard.json"))
			}
		}
		for range 2 {
			select {
			case <-ctx.Done():
				return false, nil
			case <-time.After(500 * time.Millisecond):
			}
			if stopping() {
				return false, nil
			}
		}
		if !ours() {
			return false, nil // another one may be at work by now
		}
		if replaced() {
			return true, nil
		}
	}
}

// slow is how long a check may take before the person is told about it.
const slow = time.Minute

// watchProgram returns a function that reports whether the file of the running
// program was replaced. It waits until the new file no longer changes.
func watchProgram() func() bool {
	exe, err := os.Executable()
	if err != nil {
		return func() bool { return false }
	}
	first, err := os.Stat(exe)
	if err != nil {
		return func() bool { return false }
	}
	same := func(a, b os.FileInfo) bool {
		return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
	}
	var last os.FileInfo
	at := time.Now()
	return func() bool {
		if time.Since(at) < 3*time.Second {
			return false
		}
		at = time.Now()
		fi, err := os.Stat(exe)
		if err != nil || same(fi, first) {
			last = nil // the same, or moved away: then this one goes on
			return false
		}
		settled := same(fi, last)
		last = fi
		return settled
	}
}

func stopping() bool {
	_, err := os.Stat(guardFile("guard.stop"))
	return err == nil
}

// StopGuard asks the background check to end and waits for it.
func StopGuard() bool {
	if Guard() == nil {
		return true
	}
	os.WriteFile(guardFile("guard.stop"), nil, 0o600)
	for i := 0; i < 100; i++ {
		if Guard() == nil {
			os.Remove(guardFile("guard.stop"))
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// guardCommand is the program that runs the background check. On Windows the
// window app is used, because a console program would flash a console.
func guardCommand() (string, []string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", nil, err
	}
	if err := settled(exe); err != nil {
		return "", nil, err
	}
	if strings.ContainsAny(exe, "\r\n") {
		return "", nil, errors.New("the path of the program holds a line break; move it to another folder")
	}
	isApp := isWindow(exe)
	if runtime.GOOS == "windows" {
		if app := filepath.Join(filepath.Dir(exe), "UndoBoxApp.exe"); !isApp && exists(app) {
			return app, []string{"--guard"}, nil
		}
	} else if cli, err := CLIPath(); err == nil {
		return cli, []string{"guard", "run"}, nil
	}
	if isApp {
		return exe, []string{"--guard"}, nil
	}
	return exe, []string{"guard", "run"}, nil
}

func isWindow(exe string) bool { return strings.HasPrefix(filepath.Base(exe), "UndoBoxApp") }

// settled refuses to set anything up from a place that will soon be gone.
func settled(exe string) error {
	switch {
	case strings.Contains(exe, "/AppTranslocation/"):
		// A Mac runs a downloaded app from a hidden copy until it is moved.
		return errors.New("move UndoBox to your Applications folder first, then open it from there")
	case runtime.GOOS == "windows" && isWindow(exe) && !exists(filepath.Join(filepath.Dir(exe), "undobox.exe")):
		// Opened inside the ZIP, Windows runs a temporary copy of this one file.
		return errors.New("unpack the whole ZIP file to a folder first, then open UndoBoxApp from there")
	}
	return nil
}

// Settled reports whether this program is in a place where it can stay.
func Settled() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return settled(exe)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// CLIPath finds the command-line program that belongs to this install.
func CLIPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	name := "undobox"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if p := filepath.Join(filepath.Dir(exe), name); exists(p) {
		return p, nil
	}
	if !isWindow(exe) {
		return exe, nil
	}
	return "", errors.New("the undobox command was not found beside the app")
}

// StartGuard starts the background check if it is not running yet. One that
// was started by an older version is replaced.
func StartGuard() error {
	if g := Guard(); g != nil {
		if !older(g.Version, core.Version) {
			return nil
		}
		if err := Settled(); err != nil {
			return err
		}
		if !StopGuard() {
			return errors.New("the background check of the older version did not stop")
		}
	}
	exe, args, err := guardCommand()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	core.Detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	for i := 0; i < 30 && Guard() == nil; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// older compares versions such as 0.1.0. Version 0.1.0 did not tell its own.
func older(a, b string) bool {
	num := func(v string) (n [3]int) {
		for i, p := range strings.SplitN(v, ".", 3) {
			n[i], _ = strconv.Atoi(p)
		}
		return n
	}
	x, y := num(a), num(b)
	return slices.Compare(x[:], y[:]) < 0
}

// Repair corrects the login start and the Claude Code hook after the program
// was moved or updated: they name its file, and would silently do nothing if
// that is gone. With all set they are pointed at this program in any case.
func Repair(all bool) error {
	if err := Settled(); err != nil {
		return err
	}
	stale := func(old, now string) bool { return old != "" && old != now && (all || !exists(old)) }
	exe, _, err := guardCommand()
	if err != nil {
		return err
	}
	if stale(LoginProgram(), exe) {
		err = SetAutostart(true)
	}
	settings, err2 := SettingsPath()
	cli, err3 := CLIPath()
	if err2 == nil && err3 == nil {
		if old, strict := HookProgram(settings); stale(old, cli) {
			err2 = SetHook(settings, true, strict)
		}
	}
	return errors.Join(err, err2, err3)
}

// Broken names what is switched on but cannot work, because the program it
// would start is gone.
func Broken() (login, hook bool) {
	if p := LoginProgram(); p != "" {
		login = !exists(p)
	}
	if sp, err := SettingsPath(); err == nil {
		if p, _ := HookProgram(sp); p != "" {
			hook = !exists(p)
		}
	}
	return login, hook
}
