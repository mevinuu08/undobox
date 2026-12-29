package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mevinuu08/undobox/internal/core"
)

// Tools that only read, or whose work arrives as tool calls of its own.
var readOnly = map[string]bool{"Read": true, "Grep": true, "Glob": true, "LS": true, "LSP": true, "WebFetch": true,
	"WebSearch": true, "TodoWrite": true, "AskUserQuestion": true, "ToolSearch": true, "Skill": true, "Agent": true,
	"Task": true, "TaskCreate": true, "TaskUpdate": true, "TaskList": true, "TaskGet": true, "TaskOutput": true,
	"BashOutput": true, "NotebookRead": true, "EnterPlanMode": true, "ExitPlanMode": true}

type hookIn struct {
	Event     string `json:"hook_event_name"`
	Session   string `json:"session_id"`
	Prompt    string `json:"prompt_id"`
	Cwd       string `json:"cwd"`
	Tool      string `json:"tool_name"`
	ToolUseID string `json:"tool_use_id"`
	Input     struct {
		Command  string `json:"command"`
		File     string `json:"file_path"`
		Notebook string `json:"notebook_path"`
	} `json:"tool_input"`
}

// Hook handles one Claude Code hook call. It never stops the agent by itself;
// if saving fails, it says so in the conversation. With strict set, a failed
// save blocks the tool call instead.
func Hook(in io.Reader, out io.Writer, strict bool) error {
	var h hookIn
	if err := json.NewDecoder(in).Decode(&h); err != nil {
		return fmt.Errorf("unexpected hook input: %w", err)
	}
	if readOnly[h.Tool] || h.ToolUseID == "" {
		return nil
	}
	pre := h.Event == "PreToolUse"
	c, err := core.LoadConfig()
	if err != nil {
		return err
	}
	ids, err := hookFolders(c, &h, pre)
	var msgs []string
	if err != nil && pre {
		if strict {
			return err
		}
		if firstTime("warned-" + h.Session) {
			msgs = append(msgs, fmt.Sprintf("UndoBox is NOT protecting this session: %v", err))
		}
	}
	if file := h.Input.File; pre && file != "" && c.FolderFor(file) == nil && firstTime("outside-"+h.Session) {
		msgs = append(msgs, fmt.Sprintf("UndoBox does NOT protect %s, because it is outside your protected folders.", core.Show(file)))
	}
	if !pre { // the command may have changed to another folder meanwhile
		for _, fc := range c.Folders {
			if !slices.Contains(ids, fc.ID) && core.HasOpen(fc.ID, h.ToolUseID) {
				ids = append(ids, fc.ID)
			}
		}
	}
	for _, id := range ids {
		f, err := core.OpenFolder(c, id)
		if err != nil {
			if strict && pre {
				return err
			}
			msgs = append(msgs, fmt.Sprintf("UndoBox could NOT save a folder: %v", err))
			continue // the others still count
		}
		f.Wait = 4 * time.Minute // Claude Code stops waiting for a hook after ten
		if pre {
			a := core.Activity{ID: h.ToolUseID, Kind: "tool", Agent: "Claude Code", Cmd: describe(&h), Group: h.Prompt}
			if a.Group == "" {
				a.Group = h.Session
			}
			var rep *core.Report
			if _, rep, err = f.Begin(a, nil); err == nil {
				if rep.First {
					msgs = append(msgs, fmt.Sprintf("UndoBox saved %s (%d files). Open UndoBox or run `undobox undo` to go back.", core.Show(f.Conf.Path), rep.Snap.Files))
				}
				if rep.Trouble != "" {
					msgs = append(msgs, "UndoBox: "+rep.Trouble)
				}
				if n := len(rep.Unsaved); n > 0 && (rep.First || n > rep.WasUnsaved) {
					msgs = append(msgs, fmt.Sprintf("UndoBox could NOT save %d item(s) in %s, for example %s (%s).", n, core.Show(f.Conf.Path), core.Show(rep.Unsaved[0].Path), rep.Unsaved[0].Reason))
				}
			}
		} else {
			_, err = f.EndByID(h.ToolUseID)
		}
		f.Close()
		if err != nil {
			if strict && pre {
				return fmt.Errorf("could not save %s first: %w", f.Conf.Path, err)
			}
			msgs = append(msgs, fmt.Sprintf("UndoBox could NOT save %s: %v", core.Show(f.Conf.Path), err))
		}
	}
	if len(msgs) > 0 {
		return json.NewEncoder(out).Encode(map[string]string{"systemMessage": strings.Join(msgs, "\n")})
	}
	return nil
}

func describe(h *hookIn) string {
	switch {
	case h.Input.Command != "":
		s := []rune(h.Input.Command)
		if len(s) > 500 {
			return string(s[:500]) + "…"
		}
		return string(s)
	case h.Input.File != "":
		return h.Tool + " " + filepath.Base(h.Input.File)
	case h.Input.Notebook != "":
		return h.Tool + " " + filepath.Base(h.Input.Notebook)
	}
	return h.Tool
}

// hookFolders picks the folders this tool call may touch: the project, the
// file being edited, and any protected folder the command names. A project
// that is not protected yet is added, because installing the hook asked for it.
func hookFolders(c *core.Config, h *hookIn, add bool) ([]string, error) {
	seen, ids := map[string]bool{}, []string{}
	use := func(p string) bool {
		if p == "" {
			return false
		}
		f := c.FolderFor(p)
		if f != nil && !seen[f.ID] {
			seen[f.ID] = true
			ids = append(ids, f.ID)
		}
		return f != nil
	}
	use(h.Input.File)
	use(h.Input.Notebook)
	for _, f := range c.Folders {
		if strings.Contains(h.Input.Command, f.Path) {
			use(f.Path)
		}
	}
	project := os.Getenv("CLAUDE_PROJECT_DIR")
	inProject := use(project)
	if use(h.Cwd) || inProject || !add {
		return ids, nil
	}
	if project == "" {
		project = h.Cwd
	}
	f, err := core.Protect(project, false, nil)
	if err != nil {
		return ids, err
	}
	if n, err := core.LoadConfig(); err == nil {
		*c = *n
	}
	return append(ids, f.ID), nil
}

func firstTime(name string) bool {
	h, err := core.Home()
	if err != nil {
		return true
	}
	dir := filepath.Join(h, "notes")
	os.MkdirAll(dir, 0o700)
	if des, err := os.ReadDir(dir); err == nil {
		for _, de := range des {
			if fi, err := de.Info(); err == nil && time.Since(fi.ModTime()) > 30*24*time.Hour {
				os.Remove(filepath.Join(dir, de.Name()))
			}
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(name)))), os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return !errors.Is(err, os.ErrExist)
	}
	f.Close()
	return true
}

// SettingsPath is Claude Code's own settings file for this user.
func SettingsPath() (string, error) {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "settings.json"), nil
	}
	h, err := os.UserHomeDir()
	return filepath.Join(h, ".claude", "settings.json"), err
}

// field and object keep the order of a JSON object, so that editing the
// person's settings file changes nothing but our own lines.
type field struct {
	key string
	val json.RawMessage
}
type object []field

func (o *object) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return errors.New("expected a JSON object")
	}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return err
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return err
		}
		*o = append(*o, field{k.(string), v})
	}
	return nil
}

// plainJSON keeps characters like & and < as they are.
func plainJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := plainJSON(f.key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(f.val)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (o object) get(k string) json.RawMessage {
	for _, f := range o {
		if f.key == k {
			return f.val
		}
	}
	return nil
}

func (o *object) set(k string, v any) error {
	b, err := plainJSON(v)
	if err != nil {
		return err
	}
	for i := range *o {
		if (*o)[i].key == k {
			(*o)[i].val = b
			return nil
		}
	}
	*o = append(*o, field{k, b})
	return nil
}

func (o *object) del(k string) {
	for i := range *o {
		if (*o)[i].key == k {
			*o = append((*o)[:i], (*o)[i+1:]...)
			return
		}
	}
}

var hookEvents = []string{"PreToolUse", "PostToolUse", "PostToolUseFailure"}

func ours(group json.RawMessage) bool {
	var g struct {
		Hooks []struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"hooks"`
	}
	json.Unmarshal(group, &g)
	for _, h := range g.Hooks {
		line := h.Command + " " + strings.Join(h.Args, " ")
		if strings.Contains(strings.ToLower(line), "undobox") && strings.Contains(line, "hook run") {
			return true
		}
	}
	return false
}

// HookInstalled reports whether Claude Code is set up to save before acting.
func HookInstalled(settings string) bool { return hookGroup(settings) != nil }

// HookProgram is the program that the installed hook starts, if there is one.
func HookProgram(settings string) (path string, strict bool) {
	var g struct {
		Hooks []struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"hooks"`
	}
	json.Unmarshal(hookGroup(settings), &g)
	for _, h := range g.Hooks {
		if len(h.Args) > 0 {
			return h.Command, slices.Contains(h.Args, "--strict")
		}
		if i := strings.LastIndex(h.Command, "' hook run"); i > 0 && h.Command[0] == '\'' {
			return strings.ReplaceAll(h.Command[1:i], `'\''`, "'"), strings.Contains(h.Command[i:], "--strict")
		}
	}
	return "", false
}

// hookGroup finds our entry in Claude Code's settings.
func hookGroup(settings string) json.RawMessage {
	b, err := os.ReadFile(settings)
	if err != nil {
		return nil
	}
	var top, hooks object
	json.Unmarshal(b, &top)
	json.Unmarshal(top.get("hooks"), &hooks)
	var groups []json.RawMessage
	json.Unmarshal(hooks.get("PreToolUse"), &groups)
	for _, g := range groups {
		if ours(g) {
			return g
		}
	}
	return nil
}

// SetHook adds or removes our lines in Claude Code's settings file. Everything
// else in the file keeps its place, and the old file is kept as a backup.
func SetHook(settings string, on, strict bool) error {
	b, err := os.ReadFile(settings)
	if errors.Is(err, os.ErrNotExist) {
		if !on {
			return nil
		}
		b, err = []byte("{}"), nil
	}
	if err != nil {
		return err
	}
	var top, hooks object
	if err := json.Unmarshal(b, &top); err != nil {
		return fmt.Errorf("%s is not valid JSON, so it was left alone: %w", settings, err)
	}
	if raw := top.get("hooks"); raw != nil {
		if err := json.Unmarshal(raw, &hooks); err != nil {
			return fmt.Errorf("the hooks part of %s has an unexpected shape, so it was left alone: %w", settings, err)
		}
	}
	entry, err := hookEntry(strict)
	if err != nil && on {
		return err
	}
	for _, ev := range hookEvents {
		var groups, keep []json.RawMessage
		if raw := hooks.get(ev); raw != nil {
			if err := json.Unmarshal(raw, &groups); err != nil {
				return fmt.Errorf("the hooks part of %s has an unexpected shape, so it was left alone: %w", settings, err)
			}
		}
		for _, g := range groups {
			if !ours(g) {
				keep = append(keep, g)
			}
		}
		if on {
			keep = append(keep, entry)
		}
		if len(keep) == 0 {
			hooks.del(ev)
		} else if err := hooks.set(ev, keep); err != nil {
			return err
		}
	}
	if len(hooks) == 0 {
		top.del("hooks")
	} else if err := top.set("hooks", hooks); err != nil {
		return err
	}
	raw, err := plainJSON(top)
	if err != nil {
		return err
	}
	var nice bytes.Buffer
	if err := json.Indent(&nice, raw, "", "  "); err != nil {
		return err
	}
	nice.WriteByte('\n')
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(settings); err == nil {
		mode = fi.Mode().Perm()
		if err := core.WriteAtomic(settings+".before-undobox", b, mode); err != nil {
			return err
		}
	} else if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(settings); err == nil {
		settings = r // keep a settings file that is a link a link
	}
	return core.WriteAtomic(settings, nice.Bytes(), mode)
}

func hookEntry(strict bool) (json.RawMessage, error) {
	if err := Settled(); err != nil {
		return nil, err
	}
	cli, err := CLIPath()
	if err != nil {
		return nil, err
	}
	args := []string{"hook", "run"}
	if strict {
		args = append(args, "--strict")
	}
	h := map[string]any{"type": "command", "timeout": 600}
	if runtime.GOOS == "windows" {
		h["command"], h["args"] = cli, args
	} else {
		h["command"] = "'" + strings.ReplaceAll(cli, "'", `'\''`) + "' " + strings.Join(args, " ")
	}
	return json.Marshal(map[string]any{"matcher": "*", "hooks": []any{h}})
}
