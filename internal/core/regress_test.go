package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A point made long ago, but true until a moment ago, must survive clean-up
// by age and by size.
func TestStateFromAMomentAgoIsKept(t *testing.T) {
	for _, full := range []bool{false, true} {
		f, dir := testFolder(t)
		write(t, dir, "thesis.txt", "years of work")
		first, _, err := f.Save(false, nil)
		if err != nil {
			t.Fatal(err)
		}
		age(t, f, func(int) time.Duration { return 90 * 24 * time.Hour })
		os.Remove(filepath.Join(dir, "thesis.txt"))
		if _, _, err := f.Save(false, nil); err != nil {
			t.Fatal(err)
		}
		if full {
			f.Conf0.CapGB = 0
		}
		if _, err := f.Clean(); err != nil {
			t.Fatal(err)
		}
		p, err := f.Preview(first.ID, nil)
		if err != nil {
			t.Fatalf("full=%v: %v", full, err)
		}
		if _, err := f.Undo(p, []int{0}, nil); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "thesis.txt")); string(b) != "years of work" {
			t.Errorf("full=%v: thesis.txt is %q", full, b)
		}
	}
}

func TestJournalOfVanishedPointsCanBeCleared(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "a")
	f.Save(false, nil)
	j := &journal{Target: 998, Before: 999, Temp: "gone", Act: Activity{ID: "gone", Kind: "undo"}}
	if err := f.saveJournal(j); err != nil {
		t.Fatal(err)
	}
	write(t, dir, tempPrefix+"gone-1", "half")
	if _, err := f.Resume(false, nil); err == nil || !strings.Contains(err.Error(), "--cancel") {
		t.Fatalf("no way out is named: %v", err)
	}
	if _, err := f.Resume(true, nil); err != nil {
		t.Fatal(err)
	}
	if f.pending() != nil {
		t.Error("still blocked")
	}
	if des, _ := os.ReadDir(dir); len(des) != 1 {
		t.Error("the half-written file is still there")
	}
	if _, _, err := f.Save(false, nil); err != nil {
		t.Error(err)
	}
}

// A process number that now belongs to another program is not our command.
func TestReusedProcessNumber(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "a")
	s, _, _ := f.Save(false, nil)
	if err := f.logAct(&Activity{ID: "crashed", Kind: "run", PID: os.Getpid(), Begin: s.ID}); err != nil {
		t.Fatal(err)
	}
	tl, _ := readTimeline(f.tlPath())
	if tl.running(tl.Acts[0]) {
		t.Error("a dead command counts as running")
	}
	a, _, err := f.Begin(Activity{Kind: "run", PID: os.Getpid()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tl, _ = readTimeline(f.tlPath())
	if !tl.running(tl.Acts[1]) {
		t.Error("a live command counts as dead")
	}
	if _, err := f.End(a, nil); err != nil {
		t.Fatal(err)
	}
	if l, _ := filepath.Glob(filepath.Join(f.dir, "run-*.lock")); len(l) > 0 {
		t.Error("lock file left behind", l)
	}
}

func TestLostPackFailsTheSave(t *testing.T) {
	f, _ := testFolder(t)
	if err := f.st.begin(1 << 30); err != nil {
		t.Fatal(err)
	}
	f.st.fail = errors.New("disk trouble")
	if err := f.st.commit(); err == nil {
		t.Error("the save counts although a pack is missing")
	}
}

// spoil overwrites a saved listing inside its pack.
func spoil(t *testing.T, f *Folder, h Hash) {
	t.Helper()
	l, err := f.st.find(h)
	if err != nil || l.pack < 0 {
		t.Fatal(l, err)
	}
	p := f.st.packPath(f.st.packs[l.pack])
	f.st.closeFiles()
	os.Chmod(p, 0o600)
	h2, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	h2.WriteAt([]byte{0xff, 0xff, 0xff, 0xff}, l.off+int64(l.clen)-4)
	f.st.trees = map[Hash][]Entry{}
	h2.Close()
	if _, err := f.st.tree(h); err == nil {
		t.Fatal("the damage has no effect")
	}
}

func TestDamagedListInTheMiddle(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "one")
	act, _, err := f.Begin(Activity{Kind: "run", Agent: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "two")
	if _, err := f.End(act, nil); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "three")
	if _, _, err := f.Save(false, nil); err != nil {
		t.Fatal(err)
	}
	tl, _ := readTimeline(f.tlPath())
	s := tl.Snaps
	spoil(t, f, s[1].root())
	h, err := f.History(10)
	if err != nil || len(h.Rows) != 2 {
		t.Fatalf("%+v %v", h, err)
	}
	p, err := f.Preview(s[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || !p.Items[0].Later || p.Items[0].On {
		t.Errorf("a change of unknown origin is chosen by default: %+v", p.Items)
	}
	if _, err := f.Undo(p, []int{0}, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "one" {
		t.Errorf("a.txt is %q", b)
	}
}

// Check sets a damaged listing aside, and saving the same state repairs it.
func TestDamagedListIsRepaired(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "one")
	s, _, err := f.Save(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	spoil(t, f, s.root())
	if _, bad, err := f.Check(); err != nil || len(bad) != 1 {
		t.Fatal(bad, err)
	}
	if _, _, err := f.Save(false, nil); err != nil {
		t.Fatal(err)
	}
	if n, bad, err := f.Check(); err != nil || len(bad) != 0 || n != 1 {
		t.Fatal(n, bad, err)
	}
}

// A save that waited while the folder was forgotten must not bring it back.
func TestForgetWins(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "a")
	f.Save(false, nil)
	if err := Forget(f.Conf.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Save(false, nil); err == nil {
		t.Error("saved a folder that is no longer protected")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "packs")); err == nil {
		t.Error("the store came back")
	}
}

// On disks that ignore upper and lower case, one folder is one folder.
func TestSameFolderInOtherCase(t *testing.T) {
	f, dir := testFolder(t)
	other := filepath.Join(filepath.Dir(dir), "P")
	if _, err := os.Stat(other); err != nil {
		t.Skip("this disk tells upper and lower case apart: " + runtime.GOOS)
	}
	fc, err := Protect(other, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fc.ID != f.Conf.ID {
		t.Errorf("%s and %s are protected separately", dir, other)
	}
}

func TestJournalFormat(t *testing.T) { // names need not be valid text
	b, _ := json.Marshal(journal{Paths: [][]byte{[]byte("x\xff")}})
	var j journal
	if err := json.Unmarshal(b, &j); err != nil || string(j.Paths[0]) != "x\xff" {
		t.Error(j, err)
	}
}

// After a power cut a restored file can have its name and date, but not its
// content. That is not an edit by the person.
func TestTornFileIsRestoredAgain(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "torn.txt", "good content")
	write(t, dir, "mine.txt", "good content")
	date := mustStat(t, filepath.Join(dir, "torn.txt")).ModTime()
	first := save(t, f)
	os.Remove(filepath.Join(dir, "torn.txt"))
	os.Remove(filepath.Join(dir, "mine.txt"))
	before := save(t, f)
	if err := f.saveJournal(&journal{Target: first.ID, Before: before.ID, Temp: "x", Paths: [][]byte{[]byte("torn.txt"), []byte("mine.txt")}}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "torn.txt", "")
	os.Chtimes(filepath.Join(dir, "torn.txt"), date, date)
	write(t, dir, "mine.txt", "written since")
	later := date.Add(time.Hour)
	os.Chtimes(filepath.Join(dir, "mine.txt"), later, later)
	res, err := f.Resume(false, nil)
	if err != nil || len(res.Kept) != 1 {
		t.Errorf("%+v %v", res, err)
	}
	for name, want := range map[string]string{"torn.txt": "good content", "mine.txt": "written since"} {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != want {
			t.Errorf("%s holds %q", name, b)
		}
	}
}

// A renamed folder keeps its history, and its old place can be used again.
func TestMovedFolder(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "one")
	first := save(t, f)
	write(t, dir, "a.txt", "two!")
	save(t, f)
	id, to := f.Conf.ID, dir+"-new"
	if _, err := Moved(id, t.TempDir()); err == nil {
		t.Error("accepted while the folder is still there")
	}
	if err := os.Rename(dir, to); err != nil {
		t.Fatal(err)
	}
	if _, err := Moved(id, t.TempDir()); err == nil {
		t.Error("accepted a folder that holds none of the files")
	}
	fc, err := Moved(id, to)
	if err != nil || fc.ID != id {
		t.Fatal(fc, err)
	}
	c, _ := LoadConfig()
	if f, err = OpenFolder(c, id); err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := undoAll(t, f, first.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(to, "a.txt")); string(b) != "one" {
		t.Errorf("holds %q", b)
	}
	os.Mkdir(dir, 0o755)
	again, err := Protect(dir, false, nil)
	if err != nil || again.ID == id {
		t.Error("the new folder in the old place shares the saved copies of the moved one:", again.ID, err)
	}
}

// A drive that does not answer must not freeze the window.
func TestSilentDrive(t *testing.T) {
	answer, asked := make(chan struct{}), atomic.Int32{}
	hang := func(string) (os.FileInfo, error) { asked.Add(1); <-answer; return nil, os.ErrNotExist }
	t0 := time.Now()
	for range 3 {
		if gone, silent := missing("x", hang); gone || !silent {
			t.Error(gone, silent)
		}
	}
	if d := time.Since(t0); d > 10*time.Second || asked.Load() != 1 {
		t.Error(d, asked.Load())
	}
	close(answer)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if gone, silent := missing("x", os.Stat); gone && !silent {
			break
		}
		if time.Now().After(end) {
			t.Fatal("never recovered")
		}
	}
}
