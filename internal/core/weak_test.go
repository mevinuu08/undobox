package core

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func saved(t *testing.T, f *Folder, auto bool) *Snap {
	t.Helper()
	s, _, err := f.Save(auto, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func content(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "MISSING"
	}
	return string(b)
}

// undoOn undoes everything that is ticked by default.
func undoOn(t *testing.T, f *Folder, target int) *Result {
	t.Helper()
	p, err := f.Preview(target, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int
	for _, it := range p.Items {
		if it.On {
			ids = append(ids, it.ID)
		}
	}
	r, err := f.Undo(p, ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The person says No to a tool call (no PostToolUse ever comes). The next tool
// call starts from the same saved point.
func TestRejectedCallHidesNextCall(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "one")
	write(t, dir, "b.txt", "one")
	first := saved(t, f, false)
	// an earlier agent step, so that there is an older row to undo
	a0, _, _ := f.Begin(Activity{ID: "t0", Kind: "tool", Agent: "Claude Code", Cmd: "edit a", Group: "p0"}, nil)
	write(t, dir, "a.txt", "agent")
	f.End(a0, nil)
	f.Begin(Activity{ID: "t1", Kind: "tool", Agent: "Claude Code", Cmd: "rm -rf REJECTED", Group: "p1"}, nil)
	a2, _, _ := f.Begin(Activity{ID: "t2", Kind: "tool", Agent: "Claude Code", Cmd: "rm b.txt", Group: "p2"}, nil)
	os.Remove(filepath.Join(dir, "b.txt"))
	f.End(a2, nil)
	h, _ := f.History(10)
	r := h.Rows[0]
	if r.Unsure || len(r.Cmds) != 1 || r.Cmds[0] != "rm b.txt" {
		t.Errorf("the newest row says cmds=%q unsure=%v", r.Cmds, r.Unsure)
	}
	undoOn(t, f, first.ID)
	if got := content(dir, "b.txt"); got != "one" {
		t.Errorf("after the undo b.txt is %s", got)
	}
}

// A rejected call, then the person's own edit much later.
func TestRejectedCallClaimsOwnEdit(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "one")
	f.Begin(Activity{ID: "t1", Kind: "tool", Agent: "Claude Code", Cmd: "rm REJECTED", Group: "p1"}, nil)
	age(t, f, func(int) time.Duration { return 5 * time.Hour })
	tl, _ := readTimeline(f.tlPath())
	tl.Acts[0].Time = tl.Acts[0].Time.Add(-5 * time.Hour)
	tl.rewrite(f.tlPath())
	write(t, dir, "a.txt", "my own work")
	saved(t, f, true)
	h, _ := f.History(10)
	if h.Rows[0].Kind != "unknown" {
		t.Errorf("my own edit, 5 hours later, is shown as %s %s", h.Rows[0].Agent, h.Rows[0].Cmds)
	}
}

// The agent deletes one of two equal files; later the person makes an equal one.
func TestFalseRename(t *testing.T) {
	for _, only := range []bool{false, true} {
		f, dir := testFolder(t)
		os.MkdirAll(filepath.Join(dir, "one"), 0o755)
		os.MkdirAll(filepath.Join(dir, "two"), 0o755)
		write(t, dir, "one/LICENSE", "MIT")
		write(t, dir, "keep", "x")
		s := saved(t, f, false)
		a, _, _ := f.Begin(Activity{ID: "t", Kind: "tool", Agent: "Claude Code"}, nil)
		os.Remove(filepath.Join(dir, "one/LICENSE"))
		f.End(a, nil)
		write(t, dir, "two/LICENSE", "MIT") // mine
		saved(t, f, true)
		if !only {
			undoOn(t, f, s.ID)
		} else {
			p, _ := f.Preview(s.ID, nil)
			ids, _ := p.Pick([]string{"one/LICENSE"})
			if _, err := f.Undo(p, ids, nil); err != nil {
				t.Fatal(err)
			}
		}
		if got := content(dir, "one/LICENSE"); got != "MIT" {
			t.Errorf("only=%v: the deleted file is %s after the undo", only, got)
		}
		if got := content(dir, "two/LICENSE"); got != "MIT" {
			t.Errorf("only=%v: my own file is %s after the undo", only, got)
		}
	}
}

// Few points, all old, store over its limit: nothing is ever freed.
func TestFullStoreWithFewPoints(t *testing.T) {
	for _, n := range []int{3, 7, 8, 12} {
		f, dir := testFolder(t)
		for i := range n {
			write(t, dir, "big.bin", big(i))
			saved(t, f, false)
		}
		age(t, f, func(i int) time.Duration { return time.Duration(20-i) * 24 * time.Hour })
		f.Conf0.CapGB = 0 // over the limit
		if _, err := f.Clean(); err != nil {
			t.Fatal(err)
		}
		tl, _ := readTimeline(f.tlPath())
		if len(tl.Snaps) > 1 {
			t.Errorf("%d points, all older than 8 days and over the limit: %d are left", n, len(tl.Snaps))
		}
	}
}

// One save while the clock was wrong (years ahead) stops all later cleaning.
func TestOneSaveInTheFuture(t *testing.T) {
	f, dir := testFolder(t)
	for i := range 60 {
		write(t, dir, "a.txt", fmt.Sprint(i))
		saved(t, f, false)
	}
	age(t, f, func(i int) time.Duration {
		if i == 1 {
			return -4 * 365 * 24 * time.Hour
		}
		return time.Duration(200-i) * 24 * time.Hour
	})
	if _, err := f.Clean(); err != nil {
		t.Fatal(err)
	}
	if tl, _ := readTimeline(f.tlPath()); len(tl.Snaps) > 1 {
		t.Errorf("%d points older than 140 days are left", len(tl.Snaps))
	}
}

func TestStampInTheFuture(t *testing.T) {
	f, dir := testFolder(t)
	for i := range 60 {
		write(t, dir, "a.txt", fmt.Sprint(i))
		saved(t, f, false)
	}
	age(t, f, func(i int) time.Duration { return time.Duration(200-i) * 24 * time.Hour })
	stamp := filepath.Join(f.dir, "tidy.stamp")
	os.WriteFile(stamp, nil, 0o600)
	fut := time.Now().Add(4 * 365 * 24 * time.Hour)
	os.Chtimes(stamp, fut, fut)
	write(t, dir, "a.txt", "x")
	saved(t, f, false)
	if tl, _ := readTimeline(f.tlPath()); len(tl.Snaps) > 3 {
		t.Errorf("%d points older than 140 days are left", len(tl.Snaps))
	}
}

// Background only: a file made and then deleted within the same ten minutes.
func TestThinningLosesDeletedFile(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "x", "x")
	saved(t, f, true)
	write(t, dir, "thesis.txt", "two pages")
	saved(t, f, true)
	os.Remove(filepath.Join(dir, "thesis.txt")) // the agent
	saved(t, f, true)
	write(t, dir, "x", "y")
	saved(t, f, true)
	tl, _ := readTimeline(f.tlPath())
	base := time.Now().Add(-2 * time.Hour).Truncate(10 * time.Minute)
	for i := range tl.Snaps {
		tl.Snaps[i].Time = base.Add(time.Duration(i*2) * time.Minute)
	}
	tl.rewrite(f.tlPath())
	f.Clean()
	tl, _ = readTimeline(f.tlPath())
	for i := range tl.Snaps {
		m := map[string]*Entry{}
		f.st.flatten(tl.Snaps[i].root(), "", m)
		if m["thesis.txt"] != nil {
			return
		}
	}
	h, _ := f.History(10)
	t.Errorf("two hours later no saved point has thesis.txt; %d points, rows: %+v", len(tl.Snaps), h.Rows)
}

// A log that keeps growing while it is saved.
func TestGrowingFileStoredThreeTimes(t *testing.T) {
	f, dir := testFolder(t)
	p := filepath.Join(dir, "server.log")
	os.WriteFile(p, []byte(big(1)+big(2)+big(3)+big(4)+big(5)+big(6)), 0o644)
	stop := make(chan bool)
	var wg sync.WaitGroup
	wg.Go(func() {
		h, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		defer h.Close()
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Microsecond):
				h.WriteString("one more line\n")
			}
		}
	})
	for range 5 {
		saved(t, f, true)
	}
	close(stop)
	wg.Wait()
	des, _ := os.ReadDir(filepath.Join(f.dir, "objects"))
	fi, _ := os.Stat(p)
	if len(des) > 5 {
		t.Errorf("5 saves of a %d KB file made %d copies, %d KB", fi.Size()>>10, len(des), f.st.used>>10)
	}
}

// Files that did not fit are read completely by every save.
func TestNoRoomIsReadEveryTime(t *testing.T) {
	f, dir := testFolder(t)
	for i := range 4 {
		h, _ := os.Create(filepath.Join(dir, fmt.Sprint("video", i)))
		h.Truncate(100 << 20)
		h.WriteString(fmt.Sprint(i))
		h.Close()
	}
	f.Conf0.CapGB = 0
	saved(t, f, false)
	time.Sleep(2100 * time.Millisecond)
	saved(t, f, false)
	t0 := time.Now()
	_, rep, _ := f.Save(false, nil)
	slow := time.Since(t0)
	f.Conf0.MaxFileMB = 1 // the same files, but known to be left out
	saved(t, f, false)
	t0 = time.Now()
	saved(t, f, false)
	quick := time.Since(t0)
	if slow > 20*quick+50*time.Millisecond { // reading 400 MB takes far longer
		t.Errorf("nothing changed, new=%v: %v with 400 MB of files that did not fit, %v without", rep.New, slow, quick)
	}
}

// CopyTo reads from several goroutines without the folder lock. Another process
// has cleaned up since this one read the index. The first goroutine that misses
// a pack reloads the index; the others still hold numbers of the old pack list.
func TestCopyAfterCleaning(t *testing.T) {
	f, dir := testFolder(t)
	c, _ := LoadConfig()
	var hs []Hash
	for j := range 40 { // many small packs, as an hour of work leaves them
		write(t, dir, fmt.Sprint("f", j), fmt.Sprint("content ", j))
		saved(t, f, false)
	}
	g, _ := OpenFolder(c, f.Conf.ID)
	defer g.Close()
	tl, _ := readTimeline(f.tlPath())
	m := map[string]*Entry{}
	g.st.flatten(tl.last().root(), "", m)
	for _, e := range m {
		hs = append(hs, e.Hash)
	}
	idx, packs := g.st.idx, g.st.packs // as this process knew them
	f.Clean()
	var mu sync.Mutex
	odd := map[string]int{}
	for range 300 {
		g.st.close()
		g.st.idx, g.st.packs = idx, packs
		parallelN(8, hs, func(h Hash) {
			defer func() {
				if r := recover(); r != nil {
					mu.Lock()
					odd[fmt.Sprint("PANIC ", r)]++
					mu.Unlock()
				}
			}()
			if _, err := g.st.get(h); err != nil {
				mu.Lock()
				odd[err.Error()]++
				mu.Unlock()
			}
		})
	}
	if len(odd) > 0 {
		t.Errorf("reading a healthy store: %v", odd)
	}
}

// cargo and others make two names for one new file.
func TestNewHardLinks(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "x", "x")
	s := saved(t, f, false)
	a, _, _ := f.Begin(Activity{ID: "t", Kind: "tool", Agent: "Claude Code"}, nil)
	os.MkdirAll(filepath.Join(dir, "target/deps"), 0o755)
	for i := range 20 {
		write(t, dir, fmt.Sprint("target/deps/app", i), "binary")
		os.Link(filepath.Join(dir, fmt.Sprint("target/deps/app", i)), filepath.Join(dir, fmt.Sprint("target/app", i)))
	}
	f.End(a, nil)
	r := undoOn(t, f, s.ID)
	if len(r.Kept)+len(r.Failed) > 0 {
		t.Errorf("%d left behind, for example %v", len(r.Kept)+len(r.Failed), r.Kept[0])
	}
}

// An agent edits a file that has two names, in place. Undo brings back one name.
func TestHardLinkedEdit(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a.txt", "one")
	os.Link(filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt"))
	s := saved(t, f, false)
	write(t, dir, "a.txt", "agent") // writes into the same file
	saved(t, f, false)
	undoOn(t, f, s.ID)
	if a, b := content(dir, "a.txt"), content(dir, "b.txt"); a != "one" || b != "one" {
		t.Errorf("after the undo a.txt=%s b.txt=%s", a, b)
	}
}

// A new file needs more than what is left, but the store is less than 90% full.
func TestOldPointsAreNotFreedForNewFiles(t *testing.T) {
	f, dir := testFolder(t)
	f.Conf0.CapGB = 1
	f.st.noClone.Store(true)
	write(t, dir, "old.bin", big(1))
	saved(t, f, false)
	// Pretend that the old copy is 900 MB. Only its size matters here.
	f.st.guard(false)
	des, _ := os.ReadDir(filepath.Join(f.dir, "objects"))
	obj := filepath.Join(f.dir, "objects", des[0].Name())
	os.Chmod(obj, 0o600)
	os.Truncate(obj, 900<<20)
	f.st.load()
	os.Remove(filepath.Join(dir, "old.bin"))
	for i := range 20 {
		write(t, dir, "x", fmt.Sprint(i))
		saved(t, f, false)
	}
	age(t, f, func(i int) time.Duration { return time.Duration(25-i) * 24 * time.Hour })
	h, _ := os.Create(filepath.Join(dir, "new.bin"))
	h.Truncate(200 << 20)
	h.Close()
	for range 3 {
		os.Remove(filepath.Join(f.dir, "tidy.stamp")) // an hour passes
		write(t, dir, "x", fmt.Sprint(time.Now()))
		f.Save(false, nil)
	}
	f.Clean()
	_, rep, _ := f.Save(false, nil)
	tl, _ := readTimeline(f.tlPath())
	if len(rep.Unsaved) > 0 {
		t.Errorf("%v, while a deleted file's copy from %d days ago takes %d of 1024 MB", rep.Unsaved, int(time.Since(tl.Snaps[0].Time).Hours()/24), f.st.used>>20)
	}
}

// The computer loses power during `undobox run`.
func TestRunCutShort(t *testing.T) {
	f, dir := testFolder(t)
	for i := range 5 {
		write(t, dir, fmt.Sprint("f", i), "mine")
	}
	a, _, err := f.Begin(Activity{Kind: "run", Agent: "codex", Cmd: "codex", PID: os.Getpid()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 { // the saves every few seconds
		os.Remove(filepath.Join(dir, fmt.Sprint("f", i)))
		if err := f.Saw(a, saved(t, f, true)); err != nil {
			t.Fatal(err)
		}
	}
	f.alive.Close() // the process is gone
	f.alive = nil
	undoOn(t, f, a.Begin)
	n := 0
	for i := range 5 {
		if content(dir, fmt.Sprint("f", i)) != "MISSING" {
			n++
		}
	}
	if n != 5 {
		t.Errorf("%d of the 5 files that the agent deleted came back", n)
	}
}

// Agents, clean-up and undo from several "processes" at once.
func TestStress(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "base", "base")
	first := saved(t, f, false).ID
	c, _ := LoadConfig()
	var wg sync.WaitGroup
	stop := time.Now().Add(4 * time.Second)
	for w := range 5 {
		wg.Go(func() {
			for i := 0; time.Now().Before(stop); i++ {
				g, err := OpenFolder(c, f.Conf.ID)
				if err != nil {
					t.Error(err)
					return
				}
				a, _, err := g.Begin(Activity{ID: fmt.Sprintf("t%d-%d", w, i), Kind: "tool", Agent: "A"}, nil)
				if err != nil {
					t.Error("begin", err)
					return
				}
				os.WriteFile(filepath.Join(dir, fmt.Sprint("w", w)), []byte(big(w*1000 + i)[:1000+(i%3)*300000/2]), 0o644)
				if _, err := g.EndByID(a.ID); err != nil {
					t.Error("end", err)
					return
				}
				g.Close()
			}
		})
	}
	wg.Go(func() {
		for time.Now().Before(stop) {
			g, _ := OpenFolder(c, f.Conf.ID)
			if _, err := g.Clean(); err != nil {
				t.Error("clean", err)
			}
			if _, err := g.History(20); err != nil {
				t.Error("history", err)
			}
			g.Close()
		}
	})
	wg.Go(func() {
		for time.Now().Before(stop) {
			g, _ := OpenFolder(c, f.Conf.ID)
			p, err := g.Preview(first, nil)
			if err != nil {
				t.Error("preview", err)
				return
			}
			p.Items = p.Items[:min(1, len(p.Items))]
			if _, err := g.Undo(p, []int{0}, nil); err != nil {
				t.Error("undo", err)
			}
			g.Close()
		}
	})
	wg.Wait()
	_, bad, err := f.Check()
	if len(bad) > 0 || err != nil {
		t.Error(bad, err)
	}
}

// A computer without a clock battery starts in 1970 until the network sets the
// time. One save happens before that.
func TestOneSaveInThePast(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "thesis.txt", "years of work")
	first := saved(t, f, false)
	os.Remove(filepath.Join(dir, "thesis.txt")) // the agent, right after the start
	saved(t, f, false)
	write(t, dir, "x", "x")
	saved(t, f, false)
	age(t, f, func(i int) time.Duration {
		if i == 1 {
			return 40 * 365 * 24 * time.Hour
		}
		return time.Hour
	})
	f.Clean()
	if tl, _ := readTimeline(f.tlPath()); tl.index(first.ID) < 0 {
		t.Error("the point from one hour ago, with the only copy of thesis.txt, was thrown away")
	}
}

// Weeks of tool calls must not make every new one slow.
func TestLongHistoryStaysQuick(t *testing.T) {
	f, dir := testFolder(t)
	write(t, dir, "a", "0")
	s0 := *saved(t, f, false)
	write(t, dir, "a", "1")
	s1 := *saved(t, f, false)
	const n = 20000
	tl := &timeline{Next: n + 1, dir: f.dir, live: map[string]bool{}}
	start := time.Now().Add(-20 * 24 * time.Hour)
	for i := 1; i <= n; i++ {
		s := s0
		if i%2 == 0 {
			s = s1
		}
		s.ID, s.Time = i, start.Add(time.Duration(i)*20*time.Second)
		tl.Snaps = append(tl.Snaps, s)
		if i < n {
			tl.Acts = append(tl.Acts, &Activity{ID: fmt.Sprintf("toolu_%020d", i), Kind: "tool", Agent: "Claude Code", Cmd: "go test ./...", Group: fmt.Sprintf("prompt-%030d", i/5), Begin: i, End: i + 1, Time: s.Time})
		}
	}
	if err := tl.rewrite(f.tlPath()); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(f.dir, "tidy.stamp"), nil, 0o600)
	t0 := time.Now()
	h, err := f.History(20)
	if err != nil || len(h.Rows) != 20 {
		t.Fatal(err, len(h.Rows))
	}
	slow := time.Since(t0)
	t0 = time.Now()
	a, _, err := f.Begin(Activity{ID: "new", Kind: "tool"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !HasOpen(f.Conf.ID, "new") {
		t.Error("the open call was not found")
	}
	if _, err := f.EndByID("new"); err != nil {
		t.Fatal(err)
	}
	call := time.Since(t0)
	if HasOpen(f.Conf.ID, "new") {
		t.Error("the call is still open")
	}
	if a.Begin != n {
		t.Errorf("the call begins at point %d, not at the last one", a.Begin)
	}
	if slow > 3*time.Second || call > 500*time.Millisecond {
		t.Errorf("with %d saved points the list takes %v and one tool call %v", n, slow, call)
	}
}

func TestManyEqualFiles(t *testing.T) {
	const n = 20000
	var cs []change
	e := &Entry{Kind: KindFile, Size: 5}
	for i := range n {
		cs = append(cs, change{fmt.Sprintf("labels/%06d.txt", i), e, nil}, change{fmt.Sprintf("out/img%06d.txt", i), nil, e})
	}
	cs = append(cs, change{"labels/z.txt", e, nil}, change{"out/z.txt", nil, e})
	t0 := time.Now()
	ren := renames(cs, nil)
	if took := time.Since(t0); took > 2*time.Second || len(ren) != n+1 || ren["labels/z.txt"] != "out/z.txt" {
		t.Errorf("%d pairs in %v; z went to %q", len(ren), took, ren["labels/z.txt"])
	}
}

// Cleaning up can fail, for example on a full disk. The save itself is good.
func TestFailedCleaningKeepsTheSave(t *testing.T) {
	f, dir := testFolder(t)
	for i := range 60 {
		write(t, dir, "a.txt", fmt.Sprint(i))
		saved(t, f, false)
	}
	stamp := filepath.Join(f.dir, "tidy.stamp")
	os.Remove(stamp)
	os.MkdirAll(filepath.Join(stamp, "x"), 0o755) // the stamp cannot be written
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(stamp, old, old)
	write(t, dir, "a.txt", "last")
	s, rep, err := f.Save(false, nil)
	if err != nil || s == nil || !rep.New {
		t.Fatal("the save was reported as failed:", err)
	}
	if rep.Trouble == "" {
		t.Error("nobody is told that cleaning does not work")
	}
}
