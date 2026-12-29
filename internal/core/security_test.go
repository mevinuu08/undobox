package core

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func save(t *testing.T, f *Folder) *Snap {
	t.Helper()
	s, _, err := f.Save(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func undoAll(t *testing.T, f *Folder, id int) (*Result, error) {
	t.Helper()
	p, err := f.Preview(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int, len(p.Items))
	for i := range ids {
		ids[i] = i
	}
	return f.Undo(p, ids, nil)
}

func posix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("about unix permissions and links")
	}
}

func perm(t *testing.T, p string) os.FileMode { return mustStat(t, p).Mode().Perm() }

// meanwhile keeps doing something until the test is over.
func meanwhile(t *testing.T, fn func()) {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				fn()
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

// An absurdly long name must not make the timeline unreadable.
func TestHugeActivityName(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "a")
	huge := strings.Repeat("x", 17<<20)
	if _, _, err := f.Begin(Activity{ID: huge, Kind: "tool", Agent: huge, Group: huge, Cmd: huge}, nil); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "b")
	if _, err := f.EndByID(huge); err != nil {
		t.Fatal(err)
	}
	h, err := f.History(5)
	if err != nil || len(h.Rows) != 1 || h.Rows[0].Kind != "tool" {
		t.Fatalf("%+v %v", h, err)
	}
	if fi := mustStat(t, f.tlPath()); fi.Size() > 50000 {
		t.Errorf("the timeline takes %d bytes", fi.Size())
	}
	// Even if such a line got in some other way, the rest stays usable.
	o, _ := os.OpenFile(f.tlPath(), os.O_APPEND|os.O_WRONLY, 0)
	fmt.Fprintf(o, "{\"act\":{\"id\":%q}}\n", huge)
	o.Close()
	save(t, f)
}

// The protected folder is swapped for a link after the preview, or during undo.
func TestFolderSwappedForALink(t *testing.T) {
	posix(t)
	for _, when := range []string{"journal", "early"} {
		f, dir := testFolder(t)
		victim := filepath.Join(filepath.Dir(dir), "victim")
		os.MkdirAll(filepath.Join(victim, "sub"), 0o700)
		write(t, dir, "authorized_keys", "attacker")
		os.Mkdir(filepath.Join(dir, "sub"), 0o777)
		os.Chmod(filepath.Join(dir, "sub"), 0o777)
		os.Chmod(dir, 0o777)
		s := save(t, f)
		os.Remove(filepath.Join(dir, "authorized_keys"))
		os.Chmod(filepath.Join(dir, "sub"), 0o700)
		os.Chmod(dir, 0o755)
		p, err := f.Preview(s.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		swap := func() { os.Rename(dir, dir+".real"); os.Symlink(victim, dir) }
		done := make(chan struct{})
		if when == "early" {
			swap()
			close(done)
		} else {
			go func() {
				defer close(done)
				for end := time.Now().Add(5 * time.Second); time.Now().Before(end); runtime.Gosched() {
					if _, err := os.Stat(f.journalPath()); err == nil {
						swap()
						return
					}
				}
			}()
		}
		f.Undo(p, []int{0, 1, 2}, nil)
		<-done
		if _, err := os.Stat(filepath.Join(victim, "authorized_keys")); err == nil {
			t.Error(when, ": a file was written outside the folder")
		}
		if a, b := perm(t, victim), perm(t, filepath.Join(victim, "sub")); a != 0o700 || b != 0o700 {
			t.Error(when, ": permissions outside the folder changed to", a, b)
		}
	}
}

// Permissions and content must come from the same moment.
func TestSecretKeepsItsPermissions(t *testing.T) {
	posix(t)
	f, dir := testFolder(t)
	write(t, dir, "secret", "")
	p := filepath.Join(dir, "secret")
	i := 0
	meanwhile(t, func() {
		os.Truncate(p, 0)
		os.Chmod(p, 0o644)
		os.Chmod(p, 0o600)
		i++
		os.WriteFile(p, []byte(fmt.Sprint("SECRET", i)), 0o600)
	})
	for range 300 {
		s := save(t, f)
		m := map[string]*Entry{}
		if err := f.st.flatten(s.root(), "", m); err != nil {
			t.Fatal(err)
		}
		if e := m["secret"]; e != nil && e.Kind == KindFile && e.Size > 0 && e.Mode != 0o600 {
			b, _ := f.st.get(e.Hash)
			t.Fatalf("saved %q with permissions %o", b, e.Mode)
		}
	}
}

// A folder that turns into a link while it is being listed.
func TestScanStaysInside(t *testing.T) {
	posix(t)
	f, dir := testFolder(t)
	out := filepath.Join(filepath.Dir(dir), "outside")
	os.Mkdir(out, 0o700)
	write(t, out, "private", "OUTSIDE")
	d, l := filepath.Join(dir, "d"), filepath.Join(dir, "l")
	os.Mkdir(d, 0o755)
	write(t, d, "private", "x")
	os.Symlink(out, l)
	tmp := filepath.Join(dir, "t")
	meanwhile(t, func() { os.Rename(d, tmp); os.Rename(l, d); os.Rename(d, l); os.Rename(tmp, d) })
	for range 400 {
		s, _, err := f.Save(false, nil)
		if err != nil {
			continue
		}
		f.st.walk(s.root(), "", func(p string, e *Entry) {
			if e.Kind == KindFile {
				if b, _ := f.st.get(e.Hash); string(b) == "OUTSIDE" {
					t.Fatalf("a file from outside was saved as %s", p)
				}
			}
		})
	}
}

// Someone else's setuid program must not come back as ours.
func TestForeignSetuidIsDropped(t *testing.T) {
	posix(t)
	fi, err := os.Stat("/usr/bin/passwd")
	if err != nil || fi.Mode()&os.ModeSetuid == 0 || os.Geteuid() == 0 {
		t.Skip("no setuid file of another user to look at")
	}
	if m := entryMode(fi); m&0o6000 != 0 {
		t.Errorf("%o", m)
	}
}

// A folder that was private is private again before its files are back.
func TestNoBriefExposure(t *testing.T) {
	posix(t)
	f, dir := testFolder(t)
	sec := filepath.Join(dir, "secrets")
	os.Mkdir(sec, 0o700)
	for i := range 400 {
		write(t, sec, fmt.Sprint("k", i), "key")
	}
	s := save(t, f)
	os.RemoveAll(sec)
	os.Mkdir(sec, 0o755)
	seen := false
	meanwhile(t, func() {
		des, err2 := os.ReadDir(sec) // first, or a change in between looks like a fault
		d, err1 := os.Stat(sec)
		if err1 == nil && err2 == nil && len(des) > 0 && d.Mode().Perm()&0o077 != 0 {
			seen = true
		}
	})
	if _, err := undoAll(t, f, s.ID); err != nil {
		t.Fatal(err)
	}
	if seen {
		t.Error("others could look inside for a moment")
	}
	if perm(t, sec) != 0o700 {
		t.Error(perm(t, sec))
	}
}

// A copy into an existing open folder is private from the start.
func TestCopyIntoOpenFolder(t *testing.T) {
	posix(t)
	f, dir := testFolder(t)
	os.Chmod(dir, 0o700)
	for i := range 300 {
		write(t, dir, fmt.Sprint("k", i), "key")
	}
	s := save(t, f)
	to := filepath.Join(filepath.Dir(dir), "copy")
	os.Mkdir(to, 0o777)
	os.Chmod(to, 0o777)
	seen := false
	meanwhile(t, func() {
		des, err := os.ReadDir(to)
		if fi, err2 := os.Stat(to); err == nil && err2 == nil && len(des) > 0 && fi.Mode().Perm()&0o077 != 0 {
			seen = true
		}
	})
	if _, err := f.CopyTo(s.ID, to, nil); err != nil {
		t.Fatal(err)
	}
	if seen || perm(t, to) != 0o700 {
		t.Error("others could look inside", seen, perm(t, to))
	}
}

// Changing permissions must not reach another name of the same file.
func TestHardLinkOutside(t *testing.T) {
	posix(t)
	f, dir := testFolder(t)
	out := filepath.Join(filepath.Dir(dir), "id_key")
	os.WriteFile(out, []byte("KEY"), 0o600)
	write(t, dir, "x", "KEY")
	s := save(t, f)
	os.Remove(filepath.Join(dir, "x"))
	if err := os.Link(out, filepath.Join(dir, "x")); err != nil {
		t.Skip(err)
	}
	if _, err := undoAll(t, f, s.ID); err != nil {
		t.Fatal(err)
	}
	if a, b := perm(t, out), perm(t, filepath.Join(dir, "x")); a != 0o600 || b != 0o644 {
		t.Error("outside", a, "inside", b)
	}
}

// plant puts a made-up saved point into the timeline.
func plant(t *testing.T, f *Folder, root func(put func([]Entry) Hash) string) int {
	t.Helper()
	f.st.load()
	f.st.begin(1 << 40)
	r := root(func(es []Entry) Hash {
		h, err := f.st.put(encodeTree(es), true)
		if err != nil {
			t.Fatal(err)
		}
		return h
	})
	if err := f.st.commit(); err != nil {
		t.Fatal(err)
	}
	tl, _ := readTimeline(f.tlPath())
	if err := appendTimeline(f.tlPath(), tlRec{Snap: &Snap{ID: tl.Next, Time: time.Now(), Root: r, Mode: 0o755, Unsaved: 1}}); err != nil {
		t.Fatal(err)
	}
	return tl.Next
}

// A tampered list must end in an error: no endless loop, no way outside, no
// "everything was deleted", and nothing left that blocks later undos.
func TestTamperedLists(t *testing.T) {
	for name, root := range map[string]func(put func([]Entry) Hash) string{
		"absolute name": func(put func([]Entry) Hash) string {
			return put([]Entry{{Name: "/evil", Kind: KindFile, Mode: 0o644}}).String()
		},
		"dots": func(put func([]Entry) Hash) string {
			return put([]Entry{{Name: "..", Kind: KindDir, Hash: put([]Entry{{Name: "x", Kind: KindDir, Hash: put(nil)}})}}).String()
		},
		"not a hash": func(func([]Entry) Hash) string { return "nonsense" },
		"no hash":    func(func([]Entry) Hash) string { return Hash{}.String() },
		"missing part": func(put func([]Entry) Hash) string {
			return put([]Entry{{Name: "sub", Kind: KindDir, Mode: 0o755, Hash: Hash{7}}}).String()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, dir := testFolder(t)
			write(t, dir, "a.txt", "a")
			first := save(t, f)
			id := plant(t, f, root)
			write(t, dir, "a.txt", "b")
			save(t, f)
			if p, err := f.Preview(id, nil); err == nil {
				all := make([]int, len(p.Items))
				for i := range all {
					all[i] = i
				}
				if _, err := f.Undo(p, all, nil); err == nil {
					t.Error("a damaged point was accepted")
				}
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "b" {
				t.Errorf("a.txt is %q", b)
			}
			if f.pending() != nil {
				t.Error("later undos are blocked")
			}
			if _, err := undoAll(t, f, first.ID); err != nil {
				t.Error("another point cannot be used any more:", err)
			}
		})
	}
}

// An interrupted undo whose lists were damaged meanwhile can still be cleared.
func TestCancelWithDamagedList(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "a")
	s := save(t, f)
	bad := plant(t, f, func(func([]Entry) Hash) string { return "nonsense" })
	if err := f.saveJournal(&journal{Target: bad, Before: s.ID, Temp: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Resume(false, nil); err == nil {
		t.Error("finished an impossible undo")
	}
	if res, err := f.Resume(true, nil); err != nil || len(res.Kept) != 1 {
		t.Errorf("%+v %v", res, err)
	}
	if f.pending() != nil {
		t.Error("still blocked")
	}
}

// Folders that contain each other twice unfold to 2^40 entries.
func TestListBomb(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "a")
	save(t, f)
	plant(t, f, func(put func([]Entry) Hash) string {
		h := put(nil)
		for range 40 {
			h = put([]Entry{{Name: "a", Kind: KindDir, Hash: h}, {Name: "b", Kind: KindDir, Hash: h}})
		}
		return h.String()
	})
	if _, err := f.UnsavedNow(); err == nil {
		t.Error("no end was noticed")
	}
	if _, _, err := f.Check(); err != nil {
		t.Error(err)
	}
}

func TestBadFolderID(t *testing.T) {
	f, _ := testFolder(t)
	h, _ := Home()
	os.WriteFile(filepath.Join(h, "config.json"), []byte(`{"folders":[{"id":"../../x","path":"/tmp/x"}]}`), 0o600)
	if _, err := LoadConfig(); err == nil {
		t.Error("an id that is a path was accepted")
	}
	_ = f
}

// With the space used up, content that is already saved still counts as saved.
func TestFullStoreKnowsWhatItHas(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "big.bin", big(3))
	save(t, f)
	f.Conf0.CapGB = 0
	now := time.Now()
	os.Chtimes(filepath.Join(dir, "big.bin"), now, now)
	write(t, dir, "copy.bin", big(3))
	_, rep, err := f.Save(false, nil)
	if err != nil || len(rep.Unsaved) > 0 {
		t.Errorf("%+v %v", rep, err)
	}
}

// Big files that compress well take little space, and come back.
func TestBigFilesAreCompressed(t *testing.T) {
	f, dir := testFolder(t)
	text := strings.Repeat("the same line again and again\n", 200000)
	write(t, dir, "server.log", text)
	o, _ := os.Create(filepath.Join(dir, "empty.img"))
	o.Truncate(300 << 20)
	o.Close()
	s := save(t, f)
	if !f.st.noClone.Load() {
		t.Skip("this disk shares space instead")
	}
	if f.st.used > 1<<20 {
		t.Errorf("%d bytes used", f.st.used)
	}
	os.Remove(filepath.Join(dir, "server.log"))
	os.Remove(filepath.Join(dir, "empty.img"))
	if res, err := undoAll(t, f, s.ID); err != nil || len(res.Failed) > 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "server.log")); string(b) != text {
		t.Error("the log came back different")
	}
	if fi := mustStat(t, filepath.Join(dir, "empty.img")); fi.Size() != 300<<20 {
		t.Error(fi.Size())
	}
	if n, bad, err := f.Check(); n != 2 || len(bad) > 0 || err != nil {
		t.Error(n, bad, err)
	}
}

// Check forgets what files looked like, so the next save reads them all.
func TestCheckReadsFilesAgain(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "aaaa")
	save(t, f)
	if _, _, err := f.Check(); err != nil {
		t.Fatal(err)
	}
	if m, _ := f.readCache(); m != nil {
		t.Error("the cache is still used")
	}
}
