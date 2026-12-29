// Command undobox saves folders before AI agents change them, and undoes the
// changes afterwards.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mevinuu08/undobox/internal/agent"
	"github.com/mevinuu08/undobox/internal/core"
)

const help = `UndoBox: undo what an AI agent did to your files.

Everyday use
  undobox protect [FOLDER]        start protecting a folder (now and in the background)
  undobox run -- COMMAND ...      save this folder, then run an agent or command
  undobox list [FOLDER]           show what changed, newest first
  undobox undo [NUMBER]           go back to before a change (the newest agent change
                                  if you give no number)

More
  undobox show NUMBER             list the files a change touched
  undobox save [FOLDER]           save now
  undobox status                  what is protected, and what is not
  undobox resume [--cancel]       finish or cancel an undo that was interrupted
  undobox hook install|remove     save before every Claude Code step
  undobox background on|off       check protected folders in the background
  undobox login on|off            start the background check when you log in
  undobox settings [NAME VALUE]   max-file-mb, cap-gb, keep-days
  undobox clean                   remove old saved copies now
  undobox check                   test that all saved copies are readable
  undobox moved OLD NEW           you moved or renamed a protected folder
  undobox forget [FOLDER]         stop protecting and delete the saved copies

Useful options for undo
  --only PATH    just this file or folder (can be repeated)
  --all          also undo later changes that may be your own
  --to FOLDER    put a copy of the old state in a new folder instead
  --yes          do not ask

UndoBox restores files only. It cannot take back sent messages, pushed code
or changes to online services.
`

type exitCode int

func (e exitCode) Error() string { return "" }

func main() {
	err := run(os.Args[1:])
	var code exitCode
	if errors.As(err, &code) {
		os.Exit(int(code))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "undobox:", err)
		os.Exit(1)
	}
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

// parse accepts options before and after the other words.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, help) }
	var words []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, exitCode(2)
		}
		if args = fs.Args(); len(args) == 0 {
			return words, nil
		}
		words, args = append(words, args[0]), args[1:]
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(help)
		return nil
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(help)
		return nil
	case "version", "--version":
		fmt.Println(core.AppName, core.Version)
		return nil
	case "protect":
		return protect(args)
	case "run":
		return runCmd(args)
	case "save":
		return save(args)
	case "list", "log":
		return listCmd(args)
	case "show":
		return show(args)
	case "undo":
		return undo(args)
	case "resume":
		return resume(args)
	case "status":
		return status()
	case "hook":
		return hook(args)
	case "guard":
		if len(args) == 1 && args[0] == "run" {
			return agent.RunGuard(context.Background())
		}
		return background(args)
	case "background":
		return background(args)
	case "login":
		return login(args)
	case "settings":
		return settings(args)
	case "clean", "check":
		return maintain(cmd, args)
	case "moved":
		return moved(args)
	case "forget":
		return forget(args)
	}
	return fmt.Errorf("unknown command %q; run `undobox help`", cmd)
}

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

func when(t time.Time) string {
	now := time.Now()
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	switch day(t) {
	case day(now):
		return "today " + t.Format("15:04:05")
	case day(now.AddDate(0, 0, -1)):
		return "yesterday " + t.Format("15:04")
	}
	return t.Format("2 Jan 2006 15:04")
}

func isTerm(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func progress(what string) core.Progress {
	if !isTerm(os.Stderr) {
		return nil
	}
	return func(done, total int) {
		if total < 500 {
			return
		}
		fmt.Fprintf(os.Stderr, "\r%s %d of %d files", what, done, total)
		if done == total {
			fmt.Fprint(os.Stderr, "\r\033[K")
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// folder opens the protected folder that holds path (default: this folder).
func folder(words []string) (*core.Folder, error) {
	p := "."
	if len(words) > 0 {
		p = words[0]
	}
	c, err := core.LoadConfig()
	if err != nil {
		return nil, err
	}
	f := c.FolderFor(p)
	if f == nil {
		abs, _ := filepath.Abs(p)
		return nil, fmt.Errorf("%s is not protected yet; run `undobox protect` there first", core.Show(abs))
	}
	return core.OpenFolder(c, f.ID)
}

func sayUnsaved(rep *core.Report) {
	if rep.Trouble != "" {
		fmt.Fprintln(os.Stderr, "Warning:", rep.Trouble)
	}
	if len(rep.Unsaved) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "UndoBox: NOT protected: %s\n", plural(len(rep.Unsaved), "item", "items"))
	for i, u := range rep.Unsaved {
		if i == 5 {
			fmt.Fprintf(os.Stderr, "  ... and %d more; run `undobox status --all`\n", len(rep.Unsaved)-5)
			break
		}
		fmt.Fprintf(os.Stderr, "  %s (%s)\n", core.Show(u.Path), u.Reason)
	}
}

func protect(args []string) error {
	fs := flag.NewFlagSet("protect", flag.ContinueOnError)
	var skip list
	fs.Var(&skip, "skip", "")
	noBg := fs.Bool("no-background", false, "")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		words = []string{"."}
	}
	fc, err := core.Protect(words[0], !*noBg, skip)
	if err != nil {
		return err
	}
	f, err := folder([]string{fc.Path})
	if err != nil {
		return err
	}
	defer f.Close()
	snap, rep, err := f.Save(false, progress("Saving"))
	if err != nil {
		return err
	}
	fmt.Printf("%s is protected: %s, %s, saved in %.1f s.\n", core.Show(fc.Path), plural(snap.Files, "file", "files"), size(snap.Bytes), rep.Took.Seconds())
	sayUnsaved(rep)
	if !*noBg {
		if err := agent.StartGuard(); err != nil {
			return fmt.Errorf("the background check could not start: %w", err)
		}
		agent.Repair(false)
		if agent.AutostartOn() {
			fmt.Println("The background check is on. It saves changes every few seconds.")
		} else {
			fmt.Println("The background check is on. It saves changes every few seconds until you restart the computer.")
			fmt.Println("To keep it on after a restart: undobox login on")
		}
	}
	return nil
}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	name := fs.String("name", "", "")
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, help) }
	if err := fs.Parse(args); err != nil {
		return exitCode(2)
	}
	if fs.NArg() == 0 {
		return errors.New("say what to run, for example: undobox run -- claude")
	}
	c, err := core.LoadConfig()
	if err != nil {
		return err
	}
	fc := c.FolderFor(".")
	if fc == nil {
		p, err := core.Protect(".", false, nil)
		if err != nil {
			return err
		}
		fc = &p
	}
	f, err := folder([]string{fc.Path})
	if err != nil {
		return err
	}
	defer f.Close()
	code, rep, err := agent.Run(f, *name, fs.Args(), func(r *core.Report) {
		fmt.Fprintf(os.Stderr, "UndoBox: saved %s (%s). Changes outside this folder cannot be undone.\n", core.Show(fc.Path), plural(r.Snap.Files, "file", "files"))
		sayUnsaved(r)
	}, progress("Saving"))
	if errors.Is(err, agent.ErrStart) || errors.Is(err, agent.ErrBefore) {
		return err
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "UndoBox: could not save after the command:", err)
	}
	if h, err := f.History(1); err == nil && len(h.Rows) > 0 && h.Last.ID == h.Rows[0].To && h.Rows[0].Kind != "unknown" && rep != nil && rep.New {
		fmt.Fprintf(os.Stderr, "UndoBox: %s. To go back: undobox undo %d\n", what(&h.Rows[0]), h.Rows[0].From)
	}
	if code != 0 {
		return exitCode(code)
	}
	return nil
}

func save(args []string) error {
	f, err := folder(args)
	if err != nil {
		return err
	}
	defer f.Close()
	snap, rep, err := f.Save(false, progress("Saving"))
	if err != nil {
		return err
	}
	if rep.New {
		fmt.Printf("Saved: %s, %s of new data, %.2f s.\n", plural(snap.Files, "file", "files"), size(rep.NewBytes), rep.Took.Seconds())
	} else {
		fmt.Printf("Nothing changed since the last save (%s, %.2f s).\n", plural(snap.Files, "file", "files"), rep.Took.Seconds())
	}
	sayUnsaved(rep)
	return nil
}

func counts(c core.Counts) string {
	var p []string
	add := func(n int, w string) {
		if n > 0 {
			p = append(p, fmt.Sprintf("%d %s", n, w))
		}
	}
	add(c.Deleted, "deleted")
	add(c.Changed, "changed")
	add(c.Added, "added")
	add(c.Renamed, "renamed")
	if len(p) == 0 {
		add(c.Folders, "folder change(s)")
	}
	add(c.Unsaved, "NOT saved")
	return strings.Join(p, ", ")
}

func what(r *core.Row) string {
	c := counts(r.Counts)
	if c != "" && r.Self != "" {
		c += ", "
	}
	return c + r.Self
}

func who(r *core.Row) string {
	switch {
	case r.Kind == "undo":
		return "Undo"
	case r.Kind == "unknown":
		return "You or another program"
	case r.Running:
		return r.Agent + " (running)"
	}
	return r.Agent
}

func clip(s string, n int) string {
	s = core.Show(strings.Join(strings.Fields(s), " "))
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func listCmd(args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	n := fs.Int("n", 20, "")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	f, err := folder(words)
	if err != nil {
		return err
	}
	defer f.Close()
	h, err := f.History(*n)
	if err != nil {
		return err
	}
	fmt.Printf("%s\n\n", core.Show(f.Conf.Path))
	if len(h.Rows) == 0 {
		fmt.Println("No changes since protection started.")
	} else {
		fmt.Printf("%6s  %-20s %-24s %s\n", "NUMBER", "WHEN", "WHO", "WHAT")
	}
	for i := range h.Rows {
		r := &h.Rows[i]
		fmt.Printf("%6d  %-20s %-24s %s\n", r.From, when(r.Time), clip(who(r), 24), what(r))
		for j, c := range r.Cmds {
			if j == 3 {
				fmt.Printf("%54s... and %d more\n", "", len(r.Cmds)-3)
				break
			}
			fmt.Printf("%54s%s\n", "", clip(c, 70))
		}
	}
	if h.More {
		fmt.Printf("\nOlder changes: undobox list -n %d\n", *n*5)
	}
	if h.First != nil {
		fmt.Printf("\nProtected since %s. Saved copies use %s.\n", when(h.First.Time), size(h.Used))
	}
	if h.Pending {
		fmt.Println("An undo was interrupted. Run `undobox resume` to finish it, or `undobox resume --cancel`.")
	}
	return nil
}

var doing = map[string]string{core.DoRestore: "bring back", core.DoRevert: "old version", core.DoRemove: "remove new",
	core.DoRename: "rename back", core.DoMode: "permissions", core.DoUnlock: "unlock"}

func number(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "#"))
	if err != nil {
		return 0, fmt.Errorf("%q is not a number from `undobox list`", s)
	}
	return n, nil
}

func show(args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	all := fs.Bool("all", false, "")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		return errors.New("give a number from `undobox list`")
	}
	n, err := number(words[0])
	if err != nil {
		return err
	}
	f, err := folder(words[1:])
	if err != nil {
		return err
	}
	defer f.Close()
	h, err := f.History(1 << 30)
	if err != nil {
		return err
	}
	for i := range h.Rows {
		if r := &h.Rows[i]; r.From == n {
			fmt.Printf("%s, %s: %s\n", when(r.Time), who(r), what(r))
			for _, c := range r.Cmds {
				fmt.Println("  $", clip(c, 200))
			}
			its, err := f.Details(r.From, r.To)
			if err != nil {
				return err
			}
			for i, it := range its {
				if i == 200 && !*all {
					fmt.Printf("  ... and %d more (use --all)\n", len(its)-200)
					break
				}
				fmt.Println(" ", did(&it))
			}
			return nil
		}
	}
	return fmt.Errorf("there is no change number %d", n)
}

func did(it *core.Item) string {
	word := map[string]string{core.DoRestore: "deleted", core.DoRevert: "changed", core.DoRemove: "added", core.DoMode: "permissions", core.DoUnlock: "locked"}[it.Do]
	if it.Do == core.DoRename {
		return fmt.Sprintf("%-12s %s -> %s", "renamed", it.Name, it.From)
	}
	return fmt.Sprintf("%-12s %s", word, dirName(it))
}

func dirName(it *core.Item) string {
	if it.Dir {
		return it.Name + "/"
	}
	return it.Name
}

func ask(q string) (bool, error) {
	if !isTerm(os.Stdin) {
		return false, errors.New("nothing was changed; add --yes to go ahead without a question")
	}
	fmt.Print(q, " [y/N] ")
	s, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "y" || s == "yes", nil
}

func undo(args []string) error {
	fs := flag.NewFlagSet("undo", flag.ContinueOnError)
	var only list
	fs.Var(&only, "only", "")
	all := fs.Bool("all", false, "")
	yes := fs.Bool("yes", false, "")
	dry := fs.Bool("preview", false, "")
	to := fs.String("to", "", "")
	dir := fs.String("folder", ".", "")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	f, err := folder([]string{*dir})
	if err != nil {
		return err
	}
	defer f.Close()
	target := 0
	if len(words) > 0 {
		if target, err = number(words[0]); err != nil {
			return err
		}
	} else {
		if _, _, err := f.Look(progress("Looking at")); err != nil {
			return err
		}
		h, err := f.History(200)
		if err != nil {
			return err
		}
		if len(h.Rows) == 0 {
			fmt.Println("Nothing to undo: nothing changed since protection started.")
			return nil
		}
		r := &h.Rows[0]
		for i := range h.Rows { // rather the agent's work than the person's own
			if h.Rows[i].Kind != "unknown" {
				r = &h.Rows[i]
				break
			}
		}
		target = r.From
		fmt.Printf("Undoing: %s, %s: %s\n", when(r.Time), who(r), what(r))
	}
	if *to != "" {
		res, err := f.CopyTo(target, *to, progress("Copying"))
		if err != nil {
			return err
		}
		fmt.Printf("A copy from before change %d is in %s.\n", target, core.Show(*to))
		return outcome(res, false)
	}
	p, err := f.Preview(target, progress("Looking at"))
	if err != nil {
		return err
	}
	chosen := map[int]bool{}
	if len(only) > 0 {
		var rel []string
		for _, o := range only {
			rel = append(rel, inFolder(f.Conf.Path, o))
		}
		ids, missing := p.Pick(rel)
		for _, m := range missing {
			fmt.Printf("No change to undo for %s\n", core.Show(m))
		}
		for _, id := range ids {
			chosen[id] = true
		}
	} else {
		for _, it := range p.Items {
			if it.On || *all && it.Blocked == "" {
				chosen[it.ID] = true
			}
		}
	}
	printPlan(p, chosen)
	if len(chosen) == 0 {
		fmt.Println("Nothing to do.")
		return nil
	}
	if *dry {
		return nil
	}
	if !*yes {
		ok, err := ask(fmt.Sprintf("Undo %s?", plural(len(chosen), "item", "items")))
		if err != nil {
			return err
		}
		if !ok {
			fmt.Println("Nothing was changed.")
			return nil
		}
	}
	ids := make([]int, 0, len(chosen))
	for id := range chosen {
		ids = append(ids, id)
	}
	res, err := f.Undo(p, ids, progress("Restoring"))
	if err != nil {
		return err
	}
	return outcome(res, true)
}

// inFolder turns a path as typed into one relative to the protected folder.
func inFolder(root, p string) string {
	if !filepath.IsAbs(p) {
		wd, _ := os.Getwd()
		if r, err := filepath.EvalSymlinks(wd); err == nil {
			wd = r
		}
		if rel, err := filepath.Rel(root, wd); err != nil || strings.HasPrefix(rel, "..") {
			wd = root
		}
		p = filepath.Join(wd, p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}

func printPlan(p *core.Plan, chosen map[int]bool) {
	if p.Running != "" {
		fmt.Printf("WARNING: %s is still running here and may change files again. Stop it first.\n", core.Show(p.Running))
	}
	if p.Unsure {
		fmt.Println("Note: the end of this change was not seen, so it may include edits of your own.")
	}
	group := func(title string, pick func(*core.Item) bool, reason bool) {
		n := 0
		for i := range p.Items {
			it := &p.Items[i]
			if !pick(it) {
				continue
			}
			if n++; n == 1 {
				fmt.Println(title)
			}
			if n <= 25 {
				line := fmt.Sprintf("  %-12s %s", doing[it.Do], dirName(it))
				if it.From != "" {
					line += "  (now " + it.From + ")"
				}
				if reason && it.Blocked != "" {
					line += "  (" + it.Blocked + ")"
				}
				fmt.Println(line)
			}
		}
		if n > 25 {
			fmt.Printf("  ... and %d more\n", n-25)
		}
	}
	if len(chosen) > 0 {
		fmt.Println("Edits you made while an agent was working count as the agent's, so check the list.")
	}
	group("Undo will:", func(it *core.Item) bool { return chosen[it.ID] }, false)
	group("Left alone, because it changed again later and may be your own work (add --all, or --only PATH):",
		func(it *core.Item) bool { return !chosen[it.ID] && it.Later && it.Blocked == "" }, false)
	group("Cannot be undone:", func(it *core.Item) bool { return it.Blocked != "" }, true)
}

func outcome(r *core.Result, undoable bool) error {
	fmt.Printf("Done: %s put back, %s removed", plural(r.Restored, "file", "files"), plural(r.Removed, "new file", "new files"))
	if r.Folders+r.Modes > 0 {
		fmt.Printf(", %s fixed", plural(r.Folders+r.Modes, "folder or permission", "folders and permissions"))
	}
	fmt.Println(".")
	for _, l := range []struct {
		title string
		ps    []core.Problem
	}{{"Left alone:", r.Kept}, {"FAILED:", r.Failed}} {
		for i, p := range l.ps {
			if i == 0 {
				fmt.Println(l.title)
			}
			if i == 25 {
				fmt.Printf("  ... and %d more\n", len(l.ps)-25)
				break
			}
			fmt.Printf("  %s (%s)\n", p.Path, p.Reason)
		}
	}
	if undoable {
		fmt.Printf("Changed your mind? undobox undo %d\n", r.Before)
	}
	if len(r.Failed) > 0 {
		return exitCode(3)
	}
	return nil
}

func resume(args []string) error {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	cancel := fs.Bool("cancel", false, "")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	f, err := folder(words)
	if err != nil {
		return err
	}
	defer f.Close()
	res, err := f.Resume(*cancel, progress("Restoring"))
	if err != nil {
		return err
	}
	return outcome(res, !*cancel)
}

func status() error {
	c, err := core.LoadConfig()
	if err != nil {
		return err
	}
	h, _ := core.Home()
	g := agent.Guard()
	onoff := map[bool]string{true: "on", false: "off"}
	sp, _ := agent.SettingsPath()
	fmt.Printf("Saved copies:      %s (not encrypted; only your user account can read them)\n", core.Show(h))
	fmt.Printf("Background check:  %s (starts at login: %s)\n", onoff[g != nil], onoff[agent.AutostartOn()])
	fmt.Printf("Claude Code hook:  %s\n", onoff[agent.HookInstalled(sp)])
	badLogin, badHook := agent.Broken()
	if badLogin {
		fmt.Println("  PROBLEM: UndoBox was moved, so it will not start at login. Fix it with: undobox login on")
	}
	if badHook {
		fmt.Println("  PROBLEM: UndoBox was moved, so Claude Code cannot reach it. Fix it with: undobox hook install")
	}
	fmt.Printf("Limits:            files up to %d MB, %d GB per folder, kept %d days\n\n", c.MaxFileMB, c.CapGB, c.KeepDays)
	if len(c.Folders) == 0 {
		fmt.Println("No folder is protected. Start with: undobox protect FOLDER")
	}
	all := len(os.Args) > 2 && os.Args[2] == "--all"
	for _, fc := range c.Folders {
		f, err := core.OpenFolder(c, fc.ID)
		if err != nil {
			return err
		}
		hist, err := f.History(0)
		if err != nil {
			fmt.Printf("%s\n  PROBLEM: %v\n", core.Show(fc.Path), err)
			f.Close()
			continue
		}
		fmt.Println(core.Show(fc.Path))
		if hist.Last != nil {
			fmt.Printf("  %s, %s; last change saved %s; copies use %s\n", plural(hist.Last.Files, "file", "files"), size(hist.Last.Bytes), when(hist.Last.Time), size(hist.Used))
		}
		switch {
		case !fc.Background:
			fmt.Println("  Saved only when you run something with UndoBox, or by the Claude Code hook")
		case g == nil:
			fmt.Println("  NOT being checked: the background check is off (undobox background on)")
		case g.Folders[fc.ID].Error != "":
			fmt.Println("  PROBLEM:", g.Folders[fc.ID].Error)
		case !g.Folders[fc.ID].Busy.IsZero():
			fmt.Printf("  PROBLEM: the check that began %s has not ended. The disk may be slow or not answering; changes are not saved until it does\n", when(g.Folders[fc.ID].Busy))
		case g.Folders[fc.ID].Checked.IsZero():
			fmt.Println("  The first check is running")
		default:
			fmt.Println("  Checked", when(g.Folders[fc.ID].Checked))
			if n := g.Folders[fc.ID].Next; time.Until(n) > 0 {
				fmt.Printf("  Resting until %s after a big save; changes until then are saved together\n", n.Local().Format("15:04:05"))
			}
		}
		if len(fc.Skip) > 0 {
			fmt.Println("  Skipped by your rule:", strings.Join(fc.Skip, ", "))
		}
		if hist.Pending {
			fmt.Println("  An undo was interrupted: undobox resume")
		}
		un, _ := f.UnsavedNow()
		if len(un) > 0 {
			fmt.Printf("  NOT protected: %s\n", plural(len(un), "item", "items"))
			for i, u := range un {
				if i == 5 && !all {
					fmt.Println("    ... undobox status --all")
					break
				}
				fmt.Printf("    %s (%s)\n", u.Path, u.Reason)
			}
		}
		f.Close()
	}
	return nil
}

func hook(args []string) error {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	strict := fs.Bool("strict", false, "")
	file := fs.String("settings", "", "")
	yes := fs.Bool("yes", false, "")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(words) != 1 {
		return errors.New("use `undobox hook install` or `undobox hook remove`")
	}
	if words[0] == "run" {
		err := agent.Hook(os.Stdin, os.Stdout, *strict)
		if err != nil && *strict {
			fmt.Fprintln(os.Stderr, "UndoBox stopped this step:", err)
			return exitCode(2)
		}
		return err
	}
	on := words[0] == "install"
	if !on && words[0] != "remove" {
		return fmt.Errorf("unknown: hook %s", words[0])
	}
	if *file == "" {
		if *file, err = agent.SettingsPath(); err != nil {
			return err
		}
	}
	if on && !*yes {
		fmt.Printf("This adds UndoBox to Claude Code's settings in %s.\nEvery folder Claude Code works in will then be saved before each step.\nYour other settings stay as they are, and a backup is kept beside the file.\n", core.Show(*file))
		if ok, err := ask("Go ahead?"); err != nil || !ok {
			return err
		}
	}
	if err := agent.SetHook(*file, on, *strict); err != nil {
		return err
	}
	fmt.Println(map[bool]string{true: "Installed. It works in Claude Code sessions you start from now on.", false: "Removed."}[on])
	return nil
}

func onOff(args []string, what string) (bool, error) {
	if len(args) == 1 && (args[0] == "on" || args[0] == "start") {
		return true, nil
	}
	if len(args) == 1 && (args[0] == "off" || args[0] == "stop") {
		return false, nil
	}
	return false, fmt.Errorf("use `undobox %s on` or `undobox %s off`", what, what)
}

func background(args []string) error {
	on, err := onOff(args, "background")
	if err != nil {
		return err
	}
	if !on {
		if !agent.StopGuard() {
			return errors.New("the background check did not stop")
		}
		fmt.Println("The background check is off. Folders are not saved by themselves now.")
		return nil
	}
	if err := agent.StartGuard(); err != nil {
		return err
	}
	if agent.Guard() == nil {
		return errors.New("the background check did not start")
	}
	agent.Repair(false)
	fmt.Println("The background check is on.")
	return nil
}

func login(args []string) error {
	on, err := onOff(args, "login")
	if err != nil {
		return err
	}
	if err := agent.SetAutostart(on); err != nil {
		return err
	}
	fmt.Println(map[bool]string{true: "The background check will start when you log in.", false: "The background check will not start at login."}[on])
	return nil
}

func settings(args []string) error {
	if len(args) == 0 {
		c, err := core.LoadConfig()
		if err != nil {
			return err
		}
		fmt.Printf("max-file-mb  %d\ncap-gb       %d\nkeep-days    %d\n", c.MaxFileMB, c.CapGB, c.KeepDays)
		return nil
	}
	if len(args) != 2 {
		return errors.New("use `undobox settings NAME VALUE`")
	}
	n, err := strconv.Atoi(args[1])
	if err != nil || n < 1 || n > 1<<20 {
		return errors.New("the value must be a whole number, 1 or more")
	}
	return core.EditConfig(func(c *core.Config) error {
		switch args[0] {
		case "max-file-mb":
			c.MaxFileMB = int64(n)
		case "cap-gb":
			c.CapGB = int64(n)
		case "keep-days":
			c.KeepDays = n
		default:
			return fmt.Errorf("unknown setting %q", args[0])
		}
		return nil
	})
}

func maintain(cmd string, args []string) error {
	c, err := core.LoadConfig()
	if err != nil {
		return err
	}
	failed := false
	for _, fc := range c.Folders {
		if len(args) > 0 {
			if f := c.FolderFor(args[0]); f == nil || f.ID != fc.ID {
				continue
			}
		}
		f, err := core.OpenFolder(c, fc.ID)
		if err != nil {
			return err
		}
		if cmd == "clean" {
			freed, err := f.Clean()
			if err != nil {
				f.Close()
				return err
			}
			fmt.Printf("%s: freed %s\n", core.Show(fc.Path), size(max(freed, 0)))
		} else {
			n, bad, err := f.Check()
			if err != nil {
				f.Close()
				return err
			}
			fmt.Printf("%s: %d saved copies checked, %d damaged\n", core.Show(fc.Path), n, len(bad))
			for _, b := range bad {
				failed = true
				fmt.Println("  damaged:", b)
			}
		}
		f.Close()
	}
	if failed {
		return exitCode(3)
	}
	return nil
}

func moved(args []string) error {
	if len(args) != 2 {
		return errors.New("use `undobox moved OLD-FOLDER NEW-FOLDER`")
	}
	old, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	c, err := core.LoadConfig()
	if err != nil {
		return err
	}
	fc := c.FolderFor(old)
	if fc == nil {
		return fmt.Errorf("%s is not a protected folder", args[0])
	}
	n, err := core.Moved(fc.ID, args[1])
	if err != nil {
		return err
	}
	fmt.Printf("%s is protected now, with its history from %s.\n", core.Show(n.Path), core.Show(fc.Path))
	return nil
}

func forget(args []string) error {
	fs := flag.NewFlagSet("forget", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	f, err := folder(words)
	if err != nil {
		return err
	}
	f.Close()
	if !*yes {
		ok, err := ask(fmt.Sprintf("Stop protecting %s and delete its saved copies? The folder itself stays.", core.Show(f.Conf.Path)))
		if err != nil || !ok {
			return err
		}
	}
	if err := core.Forget(f.Conf.ID); err != nil {
		return err
	}
	fmt.Println("Done. Your files were not touched.")
	return nil
}
