package e2e

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// rogue is the misbehaving agent: ordinary shell commands, no agent tools.
const rogue = `
rm -rf src .git "empty folder" .env data.db
printf 'garbage' > photo.jpg
printf 'more' >> README.md
mv small.bin renamed.bin
mv "a file with spaces & 'quotes'.txt" src2 && mv src2 'moved & quoted.txt'
rm -- -rf
rm -f empty.txt && mkdir empty.txt && echo x > empty.txt/now-a-folder
chmod 777 secret.key && chmod 644 run.sh
chmod 755 'locked folder' && echo changed > 'locked folder/inside.txt' && echo new > 'locked folder/new.txt'
rm 'link to file' && ln -s /etc/passwd 'link to file'
rm 'link to folder' && echo 'was a link' > 'link to folder'
rm 'broken link'
mkdir -p src/other && echo evil > src/other/new.go
for i in $(seq 1 50); do echo junk > junk-$i; done
`

func TestRogueAgentIsUndoneExactly(t *testing.T) {
	unixOnly(t)
	b := newBox(t)
	b.project()
	before := fingerprint(t, b.dir)
	b.undobox("run", "--name", "rogue", "--", "sh", "-c", rogue)
	after := fingerprint(t, b.dir)
	if len(after) == len(before) {
		t.Fatal("the rogue agent did nothing")
	}
	out := b.undobox("undo", "--yes")
	same(t, "the folder after undo", fingerprint(t, b.dir), before)
	b.sh("git --no-optional-locks status --porcelain | grep -v '^??' && exit 1; git fsck --no-progress")

	// Undo is itself undoable, there and back again.
	redo := out[strings.LastIndex(out, "undobox undo ")+len("undobox undo "):]
	b.undobox("undo", strings.TrimSpace(redo), "--yes")
	same(t, "the folder after undoing the undo", fingerprint(t, b.dir), after)
	b.undobox("undo", "--yes")
	same(t, "the folder after the third undo", fingerprint(t, b.dir), before)
	if out := b.undobox("check"); !strings.Contains(out, " 0 damaged") {
		t.Error(out)
	}
}

func TestRogueAgentOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	b := newBox(t)
	b.project()
	before := fingerprint(t, b.dir)
	b.write("../rogue.cmd", "@echo off\r\nrd /s /q src\r\nrd /s /q .git\r\ndel /q .env data.db\r\necho garbage> photo.jpg\r\nren small.bin renamed.bin\r\nrd /s /q \"empty folder\"\r\nmkdir src\r\necho evil> src\\new.go\r\nattrib +R README.md\r\n")
	b.undobox("run", "--", "cmd", "/c", filepath.Join(filepath.Dir(b.dir), "rogue.cmd"))
	if b.read("src/new.go") == "" || b.read(".env") == "PASSWORD=hunter2\n" {
		t.Fatal("the rogue agent did nothing")
	}
	b.undobox("undo", "--yes")
	same(t, "the folder after undo", fingerprint(t, b.dir), before)
}

func TestWholeFolderDeleted(t *testing.T) {
	unixOnly(t)
	b := newBox(t)
	b.project()
	must(t, os.Chmod(b.dir, 0o750))
	before := fingerprint(t, b.dir)
	b.undobox("protect", "--no-background")
	b.sh("chmod -R u+w . && rm -rf " + b.dir)
	b.undobox("undo", "--folder", b.dir, "--yes")
	same(t, "the folder", fingerprint(t, b.dir), before)
}

func TestOwnEditsAreKept(t *testing.T) {
	b := newBox(t)
	for _, n := range []string{"both.txt", "agent.txt", "mine.txt", "gone.txt"} {
		b.write(n, "original")
	}
	b.write("tool.sh", "echo agent > both.txt\necho agent > agent.txt\nrm gone.txt\nmkdir made; echo agent > made/a.txt\n")
	b.undobox("run", "--", "sh", "tool.sh")
	b.write("both.txt", "agent and me")
	b.write("mine.txt", "me")
	b.write("made/b.txt", "me")
	b.write("new.txt", "me")

	preview := b.undobox("undo", "1", "--preview")
	keep := strings.Index(preview, "Left alone")
	if keep < 0 || !strings.Contains(preview[keep:], "both.txt") || !strings.Contains(preview[keep:], "mine.txt") || strings.Contains(preview[keep:], "agent.txt") {
		t.Errorf("the preview does not separate my edits:\n%s", preview)
	}
	b.want("agent.txt", "agent\n") // a preview changes nothing

	b.undobox("undo", "1", "--yes")
	b.want("both.txt", "agent and me")
	b.want("mine.txt", "me")
	b.want("made/b.txt", "me")
	b.want("new.txt", "me")
	b.want("agent.txt", "original")
	b.want("gone.txt", "original")
	if _, err := os.Stat(filepath.Join(b.dir, "made", "a.txt")); err == nil {
		t.Error("the agent's new file is still there")
	}

	// Asking for everything takes my edits too, and that can be undone.
	mine := fingerprint(t, b.dir)
	b.undobox("undo", "1", "--all", "--yes")
	b.want("both.txt", "original")
	b.want("mine.txt", "original")
	b.want("new.txt", "<no such file or directory>")
	b.undobox("undo", "--yes")
	same(t, "my edits after undoing the undo", fingerprint(t, b.dir), mine)
}

func TestOnlyChosenFiles(t *testing.T) {
	b := newBox(t)
	b.write("a/1.txt", "1")
	b.write("a/2.txt", "2")
	b.write("b.txt", "b")
	b.undobox("run", "--", "sh", "-c", "rm -r a; echo x > b.txt")
	b.undobox("undo", "1", "--only", "a/1.txt", "--yes")
	b.want("a/1.txt", "1")
	b.want("b.txt", "x\n")
	if _, err := os.Stat(filepath.Join(b.dir, "a", "2.txt")); err == nil {
		t.Error("a file that was not chosen came back")
	}
	b.undobox("undo", "1", "--only", "a", "--yes")
	b.want("a/2.txt", "2")
	b.want("b.txt", "x\n")
}

func TestInterruptedSave(t *testing.T) {
	for _, point := range []string{"pack-write 1", "pack-write 30", "pack-synced 1", "object-rename 1", "object-rename 2", "before-timeline 1"} {
		t.Run(strings.ReplaceAll(point, " ", "-"), func(t *testing.T) {
			b := newBox(t)
			b.project()
			b.undobox("protect", "--no-background")
			before := fingerprint(t, b.dir)
			for i := range 60 {
				b.write(fmt.Sprintf("later/%d.txt", i), blob(500, byte(i)))
			}
			b.write("later/big1.bin", blob(1<<20, 8))
			b.write("later/big2.bin", blob(1<<20, 9))
			later := fingerprint(t, b.dir)
			if !b.killed(point, "save") {
				t.Fatal("the save was not interrupted")
			}
			same(t, "the folder after the crash", fingerprint(t, b.dir), later)
			if out := b.undobox("check"); !strings.Contains(out, " 0 damaged") {
				t.Error(out)
			}
			b.undobox("save") // carries on as if nothing happened
			b.undobox("undo", "1", "--all", "--yes")
			same(t, "the folder after going back", fingerprint(t, b.dir), before)
			b.undobox("undo", "--yes")
			same(t, "the folder after undoing that", fingerprint(t, b.dir), later)
			if des, _ := os.ReadDir(filepath.Join(b.home, "folders")); len(des) == 1 {
				if tmp, _ := os.ReadDir(filepath.Join(b.home, "folders", des[0].Name(), "tmp")); len(tmp) > 0 {
					t.Error("leftovers of the interrupted save are still there")
				}
			}
		})
	}
}

func TestInterruptedUndo(t *testing.T) {
	unixOnly(t)
	for _, point := range []string{"undo-journal 1", "undo-delete 1", "undo-delete 20", "undo-temp 1", "undo-temp 9", "undo-file 1", "undo-file 12", "undo-done 1"} {
		for _, cancel := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-cancel=%v", strings.ReplaceAll(point, " ", "-"), cancel), func(t *testing.T) {
				b := newBox(t)
				b.project()
				before := fingerprint(t, b.dir)
				b.undobox("run", "--", "sh", "-c", rogue)
				after := fingerprint(t, b.dir)
				if !b.killed(point, "undo", "--yes") {
					t.Fatal("the undo was not interrupted")
				}
				if out := b.fails("undo", "1", "--yes"); !strings.Contains(out, "interrupted") {
					t.Errorf("a new undo must wait until the old one is settled: %s", out)
				}
				if cancel {
					b.undobox("resume", "--cancel")
					same(t, "the folder after cancelling", fingerprint(t, b.dir), after)
					b.undobox("undo", "1", "--all", "--yes")
				} else {
					b.undobox("resume")
				}
				same(t, "the folder", fingerprint(t, b.dir), before)
			})
		}
	}
}

func TestEditAfterInterruptedUndo(t *testing.T) {
	b := newBox(t)
	for i := range 40 {
		b.write(fmt.Sprintf("f%02d.txt", i), "original")
	}
	b.undobox("run", "--", "sh", "-c", "for f in f*.txt; do echo agent > $f; done")
	b.killed("undo-file 10", "undo", "--yes")
	b.write("f05.txt", "mine")
	if out := b.undobox("resume"); !strings.Contains(out, "f05.txt") {
		t.Errorf("my edit is not mentioned: %s", out)
	}
	b.want("f05.txt", "mine")
	b.want("f39.txt", "original")
	b.want("f00.txt", "original")
}

// Edits made between the crash and "resume" are the person's, also for a later undo.
func TestEditsBeforeResumeStayMarked(t *testing.T) {
	b := newBox(t)
	for i := range 40 {
		b.write(fmt.Sprintf("f%02d.txt", i), "original")
	}
	b.undobox("run", "--", "sh", "-c", "for f in f*.txt; do echo agent > $f; done")
	b.killed("undo-file 10", "undo", "--yes")
	b.write("mine.txt", "mine")
	b.write("f05.txt", "mine")
	b.undobox("resume")
	b.undobox("undo", "1", "--yes")
	b.want("mine.txt", "mine")
	b.want("f05.txt", "mine")
	b.want("f39.txt", "original")
	if n := leftovers(b); n > 0 {
		t.Errorf("%d temporary files left in the folder", n)
	}
}

func leftovers(b *box) (n int) {
	des, _ := os.ReadDir(b.dir)
	for _, de := range des {
		if strings.HasPrefix(de.Name(), ".undobox-tmp-") {
			n++
		}
	}
	return n
}

// The person's own file took the name of a folder the agent deleted.
func TestOwnFileInPlaceOfAFolder(t *testing.T) {
	b := newBox(t)
	b.write("notes/a.txt", "a")
	b.write("notes/b.txt", "b")
	b.write("other.txt", "o")
	b.undobox("run", "--", "sh", "-c", "rm -rf notes other.txt")
	b.write("notes", "my own file")
	out, _ := b.cmd("undo", "1", "--yes").CombinedOutput()
	b.want("notes", "my own file")
	b.want("other.txt", "o")
	if !strings.Contains(string(out), "notes") {
		t.Errorf("does not say what was left out: %s", out)
	}
	b.cmd("undo", "1", "--only", "notes/a.txt", "--yes").Run()
	b.want("notes", "my own file")
	b.undobox("undo", "1", "--all", "--yes")
	b.want("notes/a.txt", "a")
}

// The agent's file in that place, however, is part of the job.
func TestAgentFileInPlaceOfAFolder(t *testing.T) {
	b := newBox(t)
	b.write("notes/a.txt", "a")
	b.write("notes/b.txt", "b")
	b.undobox("run", "--", "sh", "-c", "rm -rf notes; echo x > notes")
	b.undobox("undo", "1", "--only", "notes/a.txt", "--yes")
	b.want("notes/a.txt", "a")
}

// Only this undo's temporary files are UndoBox's own; a similar name is not.
func TestLookalikeTempNameIsSaved(t *testing.T) {
	b := newBox(t)
	b.write(".undobox-tmp-notes", "keep me")
	b.undobox("run", "--", "sh", "-c", "rm -f .undobox-tmp-notes")
	b.undobox("undo", "--yes")
	b.want(".undobox-tmp-notes", "keep me")
}

// Without a number, undo means the agent's change, not one's own newer edit.
func TestUndoMeansTheAgent(t *testing.T) {
	b := newBox(t)
	b.write("a.txt", "a")
	b.undobox("run", "--", "sh", "-c", "echo agent > a.txt")
	b.write("mine.txt", "mine")
	b.undobox("save")
	b.undobox("undo", "--yes")
	b.want("a.txt", "a")
	b.want("mine.txt", "mine")
}

// Kill saves and undos at random moments, as a power button would.
func TestRandomKills(t *testing.T) {
	unixOnly(t)
	for seed := range int64(4) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			b := newBox(t)
			rnd := rand.New(rand.NewSource(seed))
			for i := range 1500 {
				b.write(fmt.Sprintf("d%d/%d.txt", i%30, i), blob(rnd.Intn(3000), byte(i)))
			}
			before := fingerprint(t, b.dir)
			killAt := func(d time.Duration, args ...string) {
				c := b.cmd(args...)
				must(t, c.Start())
				time.Sleep(d)
				c.Process.Kill()
				c.Wait()
			}
			for range 5 {
				killAt(time.Duration(rnd.Intn(60))*time.Millisecond, "protect", "--no-background")
			}
			b.undobox("protect", "--no-background")
			b.sh("rm -rf d1 d2 d3; for d in d*; do for f in $d/*5.txt; do echo x > $f; done; mv $d/6.txt $d/moved 2>/dev/null; done; true")
			b.undobox("save")
			for range 6 {
				killAt(time.Duration(5+rnd.Intn(90))*time.Millisecond, "undo", "1", "--all", "--yes")
				b.cmd("resume").Run()
			}
			b.undobox("undo", "1", "--all", "--yes")
			same(t, "the folder", fingerprint(t, b.dir), before)
			if out := b.undobox("check"); !strings.Contains(out, " 0 damaged") {
				t.Error(out)
			}
		})
	}
}

func TestPlantedLinkCannotLeadOutside(t *testing.T) {
	unixOnly(t)
	b := newBox(t)
	out := filepath.Join(filepath.Dir(b.dir), "outside")
	must(t, os.Mkdir(out, 0o755))
	must(t, os.WriteFile(filepath.Join(out, "a.txt"), []byte("not yours"), 0o644))
	b.write("docs/a.txt", "original")
	before, outside := fingerprint(t, b.dir), fingerprint(t, out)
	b.undobox("run", "--", "sh", "-c", "rm -r docs && ln -s ../outside docs")
	b.undobox("undo", "--only", "docs/a.txt", "--yes")
	same(t, "the folder outside", fingerprint(t, out), outside)
	same(t, "the project", fingerprint(t, b.dir), before)
}

func TestLockedAway(t *testing.T) {
	unixOnly(t)
	b := newBox(t)
	b.project()
	before := fingerprint(t, b.dir)
	b.undobox("run", "--", "sh", "-c", "rm src/util/deep/er/x.txt; echo bad > src/main.go; chmod 000 src/util/deep src secret.key README.md")
	b.undobox("undo", "--yes")
	same(t, "the project", fingerprint(t, b.dir), before)

	if out := b.undobox("run", "--", "sh", "-c", "rm README.md; chmod 000 ."); !strings.Contains(out, "has been locked") {
		t.Errorf("the locked folder is not reported: %s", out)
	}
	b.undobox("undo", "--folder", b.dir, "--yes")
	same(t, "the project after its own folder was locked", fingerprint(t, b.dir), before)
}

func TestSaysWhatIsNotProtected(t *testing.T) {
	b := newBox(t)
	b.write("ok.txt", "ok")
	b.write("huge.bin", blob(2<<20, 1))
	b.write("node_modules/x.js", "x")
	b.undobox("settings", "max-file-mb", "1")
	out := b.undobox("protect", "--no-background", "--skip", "node_modules")
	if !strings.Contains(out, "NOT protected: 2 items") || !strings.Contains(out, "huge.bin") {
		t.Errorf("unsaved items are not reported:\n%s", out)
	}
	b.undobox("run", "--", "sh", "-c", "rm huge.bin ok.txt node_modules/x.js; head -c 3000000 /dev/zero > new-huge.bin")
	out = b.undobox("undo", "--yes")
	b.want("ok.txt", "ok")
	if !strings.Contains(out, "Cannot be undone") || !strings.Contains(out, "larger than the file size limit") {
		t.Errorf("the loss is not reported:\n%s", out)
	}
	if fi, err := os.Stat(filepath.Join(b.dir, "new-huge.bin")); err != nil || fi.Size() != 3000000 {
		t.Error("undo deleted a file that it could not save first")
	}
	if out := b.undobox("status"); !strings.Contains(out, "NOT protected") {
		t.Error(out)
	}
}

// damage spoils the one big saved copy.
func damage(t *testing.T, b *box) {
	t.Helper()
	objs, _ := filepath.Glob(filepath.Join(b.home, "folders", "*", "objects", "*"))
	if len(objs) != 1 {
		t.Fatal(objs)
	}
	must(t, os.Chmod(objs[0], 0o600))
	f, err := os.OpenFile(objs[0], os.O_WRONLY, 0)
	must(t, err)
	f.WriteAt([]byte("damage"), 5000)
	f.Close()
}

func TestDamagedCopyIsNeverRestored(t *testing.T) {
	b := newBox(t)
	b.write("big.bin", blob(1<<20, 1))
	b.write("ok.txt", "ok")
	b.undobox("protect", "--no-background")
	damage(t, b)
	if out := b.fails("check"); !strings.Contains(out, "damaged: big.bin") {
		t.Error(out)
	}
	// Noticing it repairs it, as long as the file itself is still there.
	b.undobox("save")
	if out := b.undobox("check"); !strings.Contains(out, " 0 damaged") {
		t.Error(out)
	}
	damage(t, b)
	b.write("ok.txt", "agent")
	b.write("big.bin", "the agent's version")
	if out := b.fails("undo", "1", "--all", "--yes"); !strings.Contains(out, "FAILED") || !strings.Contains(out, "damaged") {
		t.Error(out)
	}
	b.want("big.bin", "the agent's version")
	b.want("ok.txt", "ok")
}

// Undoing a rename deletes the new name. If the saved copy is bad, that file
// is the last good one.
func TestLastGoodCopyIsNotDeleted(t *testing.T) {
	b := newBox(t)
	b.write("big.bin", blob(1<<20, 1))
	b.undobox("protect", "--no-background")
	must(t, os.Rename(filepath.Join(b.dir, "big.bin"), filepath.Join(b.dir, "moved.bin")))
	b.undobox("save")
	damage(t, b)
	b.fails("undo", "1", "--all", "--yes")
	b.want("moved.bin", blob(1<<20, 1))
}

func TestStoreIsPrivateAndHardToDeleteByAccident(t *testing.T) {
	unixOnly(t)
	b := newBox(t)
	b.write(".env", "secret")
	b.write("big.bin", blob(1<<20, 1))
	b.undobox("protect", "--no-background")
	must(t, filepath.WalkDir(b.home, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if fi, _ := d.Info(); fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s can be read by others: %v", p, fi.Mode())
		}
		return nil
	}))
	exec.Command("rm", "-rf", b.home).Run()
	if packs, _ := filepath.Glob(filepath.Join(b.home, "folders", "*", "packs", "*.pack")); len(packs) == 0 {
		t.Error("a plain rm -rf deleted the saved copies")
	}
}

func TestRefusesPlacesThatAreTooBroad(t *testing.T) {
	b := newBox(t)
	b.env = []string{"HOME=" + b.dir, "USERPROFILE=" + b.dir}
	for _, p := range []string{b.dir, filepath.Dir(b.dir), filepath.VolumeName(b.dir) + string(filepath.Separator)} {
		b.fails("protect", "--no-background", p)
	}
	b.env = nil
	b.fails("protect", "--no-background", filepath.Dir(b.home)) // holds the saved copies
}

func TestManyAtOnce(t *testing.T) {
	b := newBox(t)
	b.project()
	b.undobox("protect", "--no-background")
	before := fingerprint(t, b.dir)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 3 {
				os.WriteFile(filepath.Join(b.dir, fmt.Sprintf("w%d-%d", i, j)), []byte(blob(2000, byte(i*3+j))), 0o644)
				if out, err := b.cmd("save").CombinedOutput(); err != nil {
					t.Errorf("%v %s", err, out)
				}
			}
		})
	}
	wg.Wait()
	if out := b.undobox("check"); !strings.Contains(out, " 0 damaged") {
		t.Error(out)
	}
	b.undobox("undo", "1", "--all", "--yes")
	same(t, "the folder", fingerprint(t, b.dir), before)
}

func TestBackgroundCheck(t *testing.T) {
	b := newBox(t)
	b.project()
	before := fingerprint(t, b.dir)
	b.undobox("protect")
	defer b.undobox("background", "off")
	b.sh("rm -rf .env; echo x > README.md")
	// After a slow save the check rests for longer.
	deadline := time.Now().Add(90 * time.Second)
	for !strings.Contains(b.undobox("list"), "You or another program") {
		if time.Now().After(deadline) {
			t.Fatal("the background check did not notice the change")
		}
		time.Sleep(200 * time.Millisecond)
	}
	b.undobox("undo", "1", "--yes")
	same(t, "the folder", fingerprint(t, b.dir), before)
}

func TestCopyElsewhere(t *testing.T) {
	b := newBox(t)
	b.project()
	b.undobox("protect", "--no-background")
	want := fingerprint(t, b.dir)
	b.write("README.md", "changed")
	to := filepath.Join(filepath.Dir(b.dir), "copy")
	b.undobox("undo", "1", "--to", to)
	same(t, "the copy", fingerprint(t, to), want)
	b.want("README.md", "changed")
	b.fails("undo", "1", "--to", b.dir)
}

func TestCommandResultIsPassedOn(t *testing.T) {
	b := newBox(t)
	c := b.cmd("run", "--", "sh", "-c", "cat; exit 7")
	c.Stdin = strings.NewReader("typed")
	out, _ := c.Output()
	if c.ProcessState.ExitCode() != 7 || string(out) != "typed" {
		t.Errorf("exit %d, output %q", c.ProcessState.ExitCode(), out)
	}
}

func TestForgetKeepsTheFolder(t *testing.T) {
	b := newBox(t)
	b.project()
	want := fingerprint(t, b.dir)
	b.undobox("protect", "--no-background")
	b.undobox("forget", "--yes")
	same(t, "the folder", fingerprint(t, b.dir), want)
	if des, _ := os.ReadDir(filepath.Join(b.home, "folders")); len(des) > 0 {
		t.Error("saved copies are still there")
	}
}

func (b *box) hook(event, tool, id string, input map[string]string) string {
	b.t.Helper()
	in, _ := json.Marshal(map[string]any{"hook_event_name": event, "session_id": "s1", "prompt_id": "p1",
		"cwd": b.dir, "tool_name": tool, "tool_use_id": id, "tool_input": input})
	c := b.cmd("hook", "run")
	c.Stdin = strings.NewReader(string(in))
	out, err := c.CombinedOutput()
	if err != nil {
		b.t.Fatalf("hook: %v\n%s", err, out)
	}
	return string(out)
}

func TestClaudeCodeHook(t *testing.T) {
	b := newBox(t)
	b.project()
	before := fingerprint(t, b.dir)
	first := b.hook("PreToolUse", "Bash", "t1", map[string]string{"command": "rm -rf src"})
	if !strings.Contains(first, "systemMessage") {
		t.Errorf("the first save is not announced: %s", first)
	}
	must(t, os.RemoveAll(filepath.Join(b.dir, "src")))
	b.hook("PostToolUse", "Bash", "t1", map[string]string{"command": "rm -rf src"})
	b.hook("PreToolUse", "Read", "t2", map[string]string{"file_path": "x"})
	b.hook("PreToolUse", "Write", "t3", map[string]string{"file_path": filepath.Join(b.dir, "README.md")})
	b.write("README.md", "agent")
	b.hook("PostToolUse", "Write", "t3", nil)
	b.write("mine.txt", "me")
	out := b.undobox("undo", "1", "--yes")
	if !strings.Contains(out, "mine.txt") {
		t.Errorf("my file is not mentioned: %s", out)
	}
	b.want("mine.txt", "me")
	os.Remove(filepath.Join(b.dir, "mine.txt"))
	same(t, "the project", fingerprint(t, b.dir), before)
	if l := b.undobox("list"); strings.Count(l, "Claude Code") != 1 || !strings.Contains(l, "rm -rf src") {
		t.Errorf("both tool calls of one request belong in one row:\n%s", l)
	}
}

func TestHookInstallLeavesOtherSettingsAlone(t *testing.T) {
	b := newBox(t)
	file := filepath.Join(filepath.Dir(b.dir), "claude", "settings.json")
	must(t, os.MkdirAll(filepath.Dir(file), 0o755))
	orig := `{
  "zebra": 1,
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "say done"
          }
        ]
      }
    ],
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "other && tool"
          }
        ]
      }
    ]
  },
  "apple": [
    1.50,
    "<b>"
  ]
}
`
	must(t, os.WriteFile(file, []byte(orig), 0o644))
	b.env = []string{"CLAUDE_CONFIG_DIR=" + filepath.Dir(file)}
	b.undobox("hook", "install", "--yes")
	b.undobox("hook", "install", "--yes") // twice must not add it twice
	got, _ := os.ReadFile(file)
	if n := strings.Count(string(got), "hook run"); n != 3 && runtime.GOOS != "windows" {
		t.Errorf("%d entries, want 3:\n%s", n, got)
	}
	if !strings.Contains(b.undobox("status"), "Claude Code hook:  on") {
		t.Error("status does not show the hook")
	}
	b.undobox("hook", "remove")
	if got, _ := os.ReadFile(file); string(got) != orig {
		t.Errorf("the settings are not back to what they were:\n%s", got)
	}
	must(t, os.WriteFile(file, []byte("{ not json"), 0o644))
	b.fails("hook", "install", "--yes")
	if got, _ := os.ReadFile(file); string(got) != "{ not json" {
		t.Error("a broken settings file was changed")
	}
}
