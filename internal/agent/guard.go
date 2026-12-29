// Package agent connects UndoBox to what runs around it: the background
// check, agents started through UndoBox, Claude Code's hooks, and login start.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mevinuu08/undobox/internal/core"
)

type FolderState struct {
	Checked time.Time `json:"checked"`
	Next    time.Time `json:"next"` // when it is looked at again, if that is not soon
	Error   string    `json:"error,omitempty"`
}

type GuardState struct {
	PID     int                    `json:"pid"`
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

// RunGuard checks all background folders until ctx ends or StopGuard is
// called. Only one runs at a time; a second one returns at once.
func RunGuard(ctx context.Context) error {
	if _, err := core.LoadConfig(); err != nil {
		return err
	}
	l, err := core.TryLockHome("guard.lock")
	if err != nil {
		if errors.Is(err, core.ErrBusy) {
			return nil
		}
		return err
	}
	defer l.Close()
	os.Remove(guardFile("guard.stop"))
	defer os.Remove(guardFile("guard.json"))
	state := GuardState{PID: os.Getpid(), Folders: map[string]FolderState{}}
	next := map[string]time.Time{}
	folders := map[string]*core.Folder{} // kept, because they remember the last state
	changed := map[string]time.Time{}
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
				if time.Now().Before(next[fc.ID]) {
					seen[fc.ID] = state.Folders[fc.ID]
					continue
				}
				rep, err := saveOnce(folders, c, fc)
				st := FolderState{Checked: time.Now()}
				if err != nil {
					st.Error, st.Checked = err.Error(), state.Folders[fc.ID].Checked
				}
				if err != nil || rep.New || changed[fc.ID].IsZero() {
					changed[fc.ID] = time.Now()
				}
				rest := Pause(rep, time.Since(changed[fc.ID]))
				next[fc.ID] = time.Now().Add(rest)
				if rest > 30*time.Second {
					st.Next = next[fc.ID]
				}
				seen[fc.ID] = st
				if stopping() {
					return nil
				}
			}
			state.Folders = seen
			for id := range folders {
				if _, ok := seen[id]; !ok {
					delete(folders, id)
				}
			}
		}
		// Tell the window when something is new, else once a minute: writing
		// every second would keep the disk awake.
		news := []string{}
		for id, st := range state.Folders {
			news = append(news, id+" "+st.Next.String()+" "+st.Error)
		}
		slices.Sort(news)
		now := strings.Join(news, "\n")
		state.Beat = time.Now()
		if now == told && time.Since(toldAt) < time.Minute {
			// nothing to tell
		} else if b, err := json.Marshal(state); err == nil {
			told, toldAt = now, time.Now()
			tmp := guardFile("guard.json.tmp")
			if os.WriteFile(tmp, b, 0o600) == nil {
				os.Rename(tmp, guardFile("guard.json"))
			}
		}
		for range 2 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(500 * time.Millisecond):
			}
			if stopping() {
				return nil
			}
		}
	}
}

func stopping() bool {
	_, err := os.Stat(guardFile("guard.stop"))
	return err == nil
}

func saveOnce(folders map[string]*core.Folder, c *core.Config, fc core.FolderConf) (*core.Report, error) {
	f := folders[fc.ID]
	if f == nil {
		var err error
		if f, err = core.OpenFolder(c, fc.ID); err != nil {
			return nil, err
		}
	}
	f.Conf, f.Conf0 = fc, c
	defer f.Close()
	_, rep, err := f.Save(true, nil)
	if err != nil || rep.New {
		delete(folders, fc.ID) // start afresh, so that memory does not grow
	} else {
		folders[fc.ID] = f
	}
	return rep, err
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
	if strings.ContainsAny(exe, "\r\n") {
		return "", nil, errors.New("the path of the program holds a line break; move it to another folder")
	}
	isApp := strings.HasPrefix(filepath.Base(exe), "UndoBoxApp")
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
	if !strings.HasPrefix(filepath.Base(exe), "UndoBoxApp") {
		return exe, nil
	}
	return "", errors.New("the undobox command was not found beside the app")
}

// StartGuard starts the background check if it is not running yet.
func StartGuard() error {
	if Guard() != nil {
		return nil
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
