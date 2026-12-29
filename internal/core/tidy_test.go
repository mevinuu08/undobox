package core

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testFolder(t *testing.T) (*Folder, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvHome, filepath.Join(base, "home"))
	dir := filepath.Join(base, "p")
	os.Mkdir(dir, 0o755)
	fc, err := Protect(dir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := LoadConfig()
	f, err := OpenFolder(c, fc.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close(); f.st.guard(false) })
	return f, dir
}

func write(t *testing.T, dir, name, s string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// age pretends that all points were made earlier.
func age(t *testing.T, f *Folder, by func(i int) time.Duration) {
	t.Helper()
	tl, err := readTimeline(f.tlPath())
	if err != nil {
		t.Fatal(err)
	}
	for i := range tl.Snaps {
		tl.Snaps[i].Time = tl.Snaps[i].Time.Add(-by(i))
	}
	if err := tl.rewrite(f.tlPath()); err != nil {
		t.Fatal(err)
	}
}

func big(i int) string { // random, so that it does not compress
	b := make([]byte, 300<<10)
	rand.New(rand.NewSource(int64(i))).Read(b)
	return string(b)
}

func TestCleanRemovesOldPointsOnly(t *testing.T) {
	f, dir := testFolder(t)
	var ids []int
	for i := range 6 {
		write(t, dir, "big.bin", big(i))
		write(t, dir, "small.txt", fmt.Sprint("version ", i))
		s, _, err := f.Save(false, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	age(t, f, func(i int) time.Duration {
		if i < 3 {
			return 40 * 24 * time.Hour
		}
		return time.Hour
	})
	freed, err := f.Clean()
	if err != nil || f.st.noClone.Load() && freed < 2*300<<10 { // clones take no space of their own
		t.Fatalf("freed %d, %v", freed, err)
	}
	if des, _ := os.ReadDir(filepath.Join(f.dir, "objects")); len(des) != 4 {
		t.Errorf("%d big files kept, want 4", len(des))
	}
	tl, _ := readTimeline(f.tlPath())
	// The newest old point stays too: it was the folder's state until an hour ago.
	if len(tl.Snaps) != 4 || tl.Snaps[0].ID != ids[2] {
		t.Fatalf("%d points left", len(tl.Snaps))
	}
	if _, bad, err := f.Check(); err != nil || len(bad) > 0 {
		t.Fatal(bad, err)
	}
	p, err := f.Preview(ids[3], nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Undo(p, []int{0, 1}, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "big.bin")); string(b) != big(3) {
		t.Error("a kept point did not restore")
	}
}

func TestRecentPointsSurviveAFullStore(t *testing.T) {
	f, dir := testFolder(t)
	f.Conf0.CapGB = 0 // everything is over the limit
	write(t, dir, "a.txt", "one")
	if _, rep, err := f.Save(false, nil); err != nil || len(rep.Unsaved) != 1 || rep.Unsaved[0].Reason != noteRoom {
		t.Fatalf("%+v %v", rep, err)
	}
	f.Conf0.CapGB = 1
	first, _, err := f.Save(false, nil)
	if err != nil || first.Unsaved != 0 {
		t.Fatalf("%+v %v", first, err)
	}
	f.Conf0.CapGB = 0
	if _, err := f.Clean(); err != nil {
		t.Fatal(err)
	}
	tl, _ := readTimeline(f.tlPath())
	if tl.index(first.ID) < 0 {
		t.Error("a point from today was removed to make room")
	}
}

func TestBackgroundPointsAreThinned(t *testing.T) {
	f, dir := testFolder(t)
	for i := range 30 {
		write(t, dir, "a.txt", fmt.Sprint(i))
		if _, _, err := f.Save(true, nil); err != nil {
			t.Fatal(err)
		}
	}
	age(t, f, func(int) time.Duration { return 2 * time.Hour })
	if _, err := f.Clean(); err != nil {
		t.Fatal(err)
	}
	tl, _ := readTimeline(f.tlPath())
	if n := len(tl.Snaps); n < 2 || n > 4 {
		t.Errorf("%d points left", n)
	}
}

func TestTornTimelineLine(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "1")
	f.Save(false, nil)
	h, _ := os.OpenFile(f.tlPath(), os.O_APPEND|os.O_WRONLY, 0)
	h.WriteString(`{"snap":{"id":2,"time":"2026-`)
	h.Close()
	write(t, dir, "a.txt", "2")
	if _, _, err := f.Save(false, nil); err != nil {
		t.Fatal(err)
	}
	tl, _ := readTimeline(f.tlPath())
	if len(tl.Snaps) != 2 {
		t.Errorf("%d points, want 2", len(tl.Snaps))
	}
}

func TestLostIndexIsRebuilt(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "hello")
	f.Save(false, nil)
	f.st.guard(false)
	idx, _ := filepath.Glob(filepath.Join(f.dir, "packs", "*.idx"))
	for _, p := range idx {
		os.Remove(p)
	}
	if n, bad, err := f.Check(); n != 1 || len(bad) > 0 || err != nil {
		t.Fatal(n, bad, err)
	}
}

// A file rewritten with the same size and time must still be noticed.
func TestSneakyChange(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "aaaa")
	old := time.Now().Add(-time.Hour)
	p := filepath.Join(dir, "a.txt")
	os.Chtimes(p, old, old)
	f.Save(false, nil)
	write(t, dir, "a.txt", "bbbb")
	os.Chtimes(p, old, old)
	if ct, _ := sysStat(mustStat(t, p)); ct == 0 {
		t.Skip("this system has no change time")
	}
	if _, rep, err := f.Save(false, nil); err != nil || !rep.New {
		t.Error("the change was missed", err)
	}
}

func mustStat(t *testing.T, p string) os.FileInfo {
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

func TestShowHidesTricks(t *testing.T) {
	for in, want := range map[string]string{"plain ü 日本.txt": "plain ü 日本.txt", "a\nb": `"a\nb"`, "x\x1b[2J": `"x\x1b[2J"`,
		"evil\u202etxt.exe": `"evil\u202etxt.exe"`, "bad\xff": `"bad\xff"`} {
		if got := Show(in); got != want {
			t.Errorf("Show(%q) = %s, want %s", in, got, want)
		}
	}
}

// Going back to an old point must not make clean-up remove that very point.
func TestOldPointSurvivesItsOwnUndo(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "old")
	first, _, err := f.Save(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "new")
	f.Save(false, nil)
	age(t, f, func(int) time.Duration { return 40 * 24 * time.Hour })
	stamp := filepath.Join(f.dir, "tidy.stamp")
	os.WriteFile(stamp, nil, 0o600)
	long := time.Now().Add(-48 * time.Hour)
	os.Chtimes(stamp, long, long)
	write(t, dir, "a.txt", "newest")
	p, err := f.Preview(first.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "other.txt", "x")
	if _, err := f.Undo(p, []int{0}, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "old" {
		t.Errorf("a.txt is %q", b)
	}
}
