// Command undobox-app is UndoBox's window: a timeline and one Undo button.
// It uses the system's own web view, so nothing big has to be bundled, and it
// opens no network port.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wr "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/mevinuu08/undobox/internal/agent"
	"github.com/mevinuu08/undobox/internal/core"
)

//go:embed ui
var ui embed.FS

//go:embed icon.png
var icon []byte

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--guard" {
		if err := agent.RunGuard(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "undobox:", err)
			os.Exit(1)
		}
		return
	}
	assets, err := fs.Sub(ui, "ui")
	if err != nil {
		panic(err)
	}
	a := &App{}
	letFront()
	err = wails.Run(&options.App{
		Title: core.AppName, Width: 960, Height: 680, MinWidth: 620, MinHeight: 440,
		AssetServer:        &assetserver.Options{Assets: assets},
		OnStartup:          a.start,
		Bind:               []any{a},
		SingleInstanceLock: &options.SingleInstanceLock{UniqueId: "io.undobox.app", OnSecondInstanceLaunch: a.again},
		Windows:            &windows.Options{Theme: windows.SystemDefault},
		Mac:                &mac.Options{About: &mac.AboutInfo{Title: core.AppName, Message: "Undo what an AI agent did to your files. Version " + core.Version, Icon: icon}},
		Linux:              &linux.Options{Icon: icon, ProgramName: "undobox"},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "undobox:", err)
		os.Exit(1)
	}
}

// App holds what the window can ask for. All paths and file choices stay on
// this side; the page only passes back ids it was given.
type App struct {
	ctx  context.Context
	mu   sync.Mutex
	plan *core.Plan
	of   string // the folder the plan belongs to

	unsettled error // why this program cannot stay where it is
}

func (a *App) start(ctx context.Context) {
	a.ctx = ctx
	if a.unsettled = agent.Settled(); a.unsettled != nil {
		return
	}
	go agent.Repair(true) // after an update or a move, use this program from now on
	if c, err := core.LoadConfig(); err == nil {
		for _, f := range c.Folders {
			if f.Background {
				go agent.StartGuard()
				break
			}
		}
	}
}

// again brings the window to the front when UndoBox is opened while it is
// already open. Showing it is not enough: on Windows it would stay behind the
// other windows, and opening UndoBox would seem to do nothing.
func (a *App) again(options.SecondInstanceData) {
	if a.ctx == nil {
		return // still starting, so it is about to appear anyway
	}
	if wr.WindowIsMinimised(a.ctx) {
		wr.WindowUnminimise(a.ctx)
	}
	wr.WindowShow(a.ctx)
	wr.WindowSetAlwaysOnTop(a.ctx, true)
	wr.WindowSetAlwaysOnTop(a.ctx, false)
}

// step tells the page what is happening now, once a folder has been chosen.
func (a *App) step(text string) { wr.EventsEmit(a.ctx, "step", text) }

func (a *App) progress(done, total int) {
	wr.EventsEmit(a.ctx, "progress", done, total)
}

type FolderView struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Path       string      `json:"path"`
	Background bool        `json:"background"`
	Glance     core.Glance `json:"glance"`
	Checked    time.Time   `json:"checked"`
	Rests      bool        `json:"rests"` // until next, after a big save
	Next       time.Time   `json:"next"`
	Busy       bool        `json:"busy"` // with a check that takes unusually long
	Since      time.Time   `json:"since"`
	Error      string      `json:"error"`
}

type State struct {
	Folders []FolderView `json:"folders"`
	Guard   bool         `json:"guard"`
	Login   bool         `json:"login"`
	Hook    bool         `json:"hook"`
	Version string       `json:"version"`
	Home    string       `json:"home"`
	Move    string       `json:"move"` // set if the program must be moved first
	Conf    core.Config  `json:"conf"`
}

func (a *App) State() (*State, error) {
	c, err := core.LoadConfig()
	if err != nil {
		return nil, err
	}
	g := agent.Guard()
	sp, _ := agent.SettingsPath()
	home, _ := core.Home()
	s := &State{Folders: []FolderView{}, Guard: g != nil, Login: agent.AutostartOn(), Hook: agent.HookInstalled(sp),
		Version: core.Version, Home: core.Show(home), Conf: core.Config{MaxFileMB: c.MaxFileMB, CapGB: c.CapGB, KeepDays: c.KeepDays}}
	if a.unsettled != nil {
		s.Move = a.unsettled.Error()
	}
	for _, f := range c.Folders {
		v := FolderView{ID: f.ID, Name: core.Show(filepath.Base(f.Path)), Path: core.Show(f.Path), Background: f.Background, Glance: core.Look(f.ID, f.Path)}
		if g != nil {
			v.Checked, v.Error = g.Folders[f.ID].Checked, g.Folders[f.ID].Error
			v.Next = g.Folders[f.ID].Next
			v.Rests = time.Until(v.Next) > 0
			v.Since = g.Folders[f.ID].Busy
			v.Busy = !v.Since.IsZero()
		}
		s.Folders = append(s.Folders, v)
	}
	return s, nil
}

func open(id string) (*core.Folder, error) {
	c, err := core.LoadConfig()
	if err != nil {
		return nil, err
	}
	return core.OpenFolder(c, id)
}

// AddFolder lets the person choose a folder, then saves and protects it.
func (a *App) AddFolder() (string, error) {
	home, _ := os.UserHomeDir()
	p, err := wr.OpenDirectoryDialog(a.ctx, wr.OpenDialogOptions{Title: "Choose a folder to protect", DefaultDirectory: home})
	if err != nil || p == "" {
		return "", err
	}
	a.step("Saving the folder…")
	return a.protect(p)
}

func (a *App) protect(p string) (string, error) {
	fc, err := core.Protect(p, true, nil)
	if err != nil {
		return "", err
	}
	f, err := open(fc.ID)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, _, err := f.Save(false, a.progress); err != nil {
		return fc.ID, err
	}
	return fc.ID, agent.StartGuard()
}

// MovedFolder lets the person show where a protected folder went.
func (a *App) MovedFolder(id string) error {
	home, _ := os.UserHomeDir()
	p, err := wr.OpenDirectoryDialog(a.ctx, wr.OpenDialogOptions{Title: "Where is the folder now?", DefaultDirectory: home})
	if err != nil || p == "" {
		return err
	}
	a.step("Looking at the folder…")
	_, err = core.Moved(id, p)
	return err
}

func (a *App) Forget(id string) error { return core.Forget(id) }

func (a *App) History(id string, limit int) (*core.History, error) {
	f, err := open(id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h, err := f.History(limit)
	if err != nil {
		return nil, err
	}
	for i := range h.Rows {
		for j, c := range h.Rows[i].Cmds {
			h.Rows[i].Cmds[j] = core.Show(c)
		}
	}
	return h, nil
}

func (a *App) Unsaved(id string) ([]core.Unsaved, error) {
	f, err := open(id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.UnsavedNow()
}

// Preview works out what going back would do, and remembers it for Undo.
func (a *App) Preview(id string, target int) (*core.Plan, error) {
	f, err := open(id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	p, err := f.Preview(target, a.progress)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.plan, a.of = p, id
	a.mu.Unlock()
	return p, nil
}

// Undo carries out the previewed plan for the chosen items.
func (a *App) Undo(id string, ids []int) (*core.Result, error) {
	a.mu.Lock()
	p := a.plan
	if a.of != id {
		p = nil
	}
	a.plan = nil
	a.mu.Unlock()
	if p == nil {
		return nil, errors.New("please look at the preview again")
	}
	f, err := open(id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Undo(p, ids, a.progress)
}

func (a *App) Resume(id string, cancel bool) (*core.Result, error) {
	f, err := open(id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Resume(cancel, a.progress)
}

func (a *App) SetGuard(on bool) error {
	if on {
		return agent.StartGuard()
	}
	if !agent.StopGuard() {
		return errors.New("the background check did not stop")
	}
	return nil
}

func (a *App) SetLogin(on bool) error { return agent.SetAutostart(on) }

func (a *App) SetHook(on bool) error {
	p, err := agent.SettingsPath()
	if err != nil {
		return err
	}
	return agent.SetHook(p, on, false)
}

// Reveal shows a protected folder in the file manager.
func (a *App) Reveal(id string) error {
	c, err := core.LoadConfig()
	if err != nil {
		return err
	}
	for _, f := range c.Folders {
		if f.ID == id {
			if fi, err := os.Stat(f.Path); err != nil || !fi.IsDir() {
				return errors.New("the folder is not there right now")
			}
			tool := map[string]string{"windows": "explorer", "darwin": "open"}[runtime.GOOS]
			if tool == "" {
				tool = "xdg-open"
			}
			cmd := exec.Command(tool, f.Path)
			if err := cmd.Start(); err != nil {
				return err
			}
			go cmd.Wait()
		}
	}
	return nil
}
