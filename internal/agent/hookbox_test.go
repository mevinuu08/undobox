package agent

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mevinuu08/undobox/internal/core"
)

type hookBox struct {
	t   *testing.T
	dir string
}

func newHookBox(t *testing.T) *hookBox {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv(core.EnvHome, filepath.Join(base, "home"))
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	t.Cleanup(func() {
		filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	b := &hookBox{t, filepath.Join(base, "p")}
	os.Mkdir(b.dir, 0o755)
	return b
}

func (b *hookBox) hook(ev, tool, id, prompt, cwd string, input map[string]any) {
	b.t.Helper()
	j, _ := json.Marshal(map[string]any{"hook_event_name": ev, "session_id": "s", "prompt_id": prompt, "cwd": cwd,
		"tool_name": tool, "tool_use_id": id, "tool_input": input})
	if err := Hook(strings.NewReader(string(j)), io.Discard, false); err != nil {
		b.t.Fatal(err)
	}
}

func (b *hookBox) open(dir string) *core.Folder {
	c, _ := core.LoadConfig()
	f, err := core.OpenFolder(c, c.FolderFor(dir).ID)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(f.Close)
	return f
}

func (b *hookBox) put(name, s string) { os.WriteFile(filepath.Join(b.dir, name), []byte(s), 0o644) }

// The command changes the working folder from one protected folder to another.
func TestCdAway(t *testing.T) {
	b := newHookBox(t)
	b.put("a", "1")
	other := b.dir + "2"
	os.Mkdir(other, 0o755)
	core.Protect(b.dir, false, nil)
	core.Protect(other, false, nil)
	in := map[string]any{"command": "rm a; cd ../p2"}
	b.hook("PreToolUse", "Bash", "t1", "p1", b.dir, in)
	os.Remove(filepath.Join(b.dir, "a"))
	b.hook("PostToolUse", "Bash", "t1", "p1", other, in)
	f := b.open(b.dir)
	h, _ := f.History(5)
	if len(h.Rows) == 0 {
		t.Fatal("the change was not saved after the call")
	}
}

// One protected folder cannot be saved; the other must be all the same.
func TestOneBrokenFolder(t *testing.T) {
	b := newHookBox(t)
	b.put("a", "1")
	other := b.dir + "2"
	os.Mkdir(other, 0o755)
	if _, err := core.Protect(other, false, nil); err != nil {
		t.Fatal(err)
	}
	fc, err := core.Protect(b.dir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := core.Home()
	c, _ := core.LoadConfig()
	broken := filepath.Join(home, "folders", c.FolderFor(other).ID)
	os.RemoveAll(broken)
	os.WriteFile(broken, []byte("not a folder"), 0o600)
	b.hook("PreToolUse", "Bash", "t", "p", b.dir, map[string]any{"command": "cp " + other + "/x ."})
	if h, err := b.open(b.dir).History(5); err != nil || h.Last == nil {
		t.Error(fc.ID, "was not saved:", err)
	}
}

// No PostToolUse comes for a call the person refused.
func TestRefusedCall(t *testing.T) {
	b := newHookBox(t)
	b.put("a", "1")
	b.hook("PreToolUse", "Bash", "t1", "p1", b.dir, map[string]any{"command": "rm -rf REFUSED"})
	b.hook("PreToolUse", "Bash", "t2", "p2", b.dir, map[string]any{"command": "rm a"})
	os.Remove(filepath.Join(b.dir, "a"))
	b.hook("PostToolUse", "Bash", "t2", "p2", b.dir, map[string]any{"command": "rm a"})
	h, _ := b.open(b.dir).History(5)
	if r := h.Rows[0]; r.Cmds[0] != "rm a" || r.Unsure {
		t.Errorf("shown as %q, unsure=%v", r.Cmds, r.Unsure)
	}
}
