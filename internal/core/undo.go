package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Problem struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type Result struct {
	Restored int       `json:"restored"` // files and links put back
	Removed  int       `json:"removed"`  // new files and links taken away
	Folders  int       `json:"folders"`
	Modes    int       `json:"modes"`
	Kept     []Problem `json:"kept"`   // left alone on purpose
	Failed   []Problem `json:"failed"` // could not be done
	Before   int       `json:"before"` // going back to this snapshot undoes the undo
	mu       sync.Mutex
}

func (r *Result) kept(p, why string) {
	r.mu.Lock()
	r.Kept = append(r.Kept, Problem{Show(p), why})
	r.mu.Unlock()
}

func (r *Result) failed(p string, err error) {
	r.mu.Lock()
	r.Failed = append(r.Failed, Problem{Show(p), plainErr(err)})
	r.mu.Unlock()
}

// journal is on disk while an undo runs. If the undo is cut short, it holds
// everything needed to finish it or to cancel it.
type journal struct {
	Act    Activity          `json:"act"`
	Target int               `json:"target"`
	Before int               `json:"before"`
	Paths  [][]byte          `json:"paths"` // bytes, because names need not be valid text
	Temp   string            `json:"temp"`  // marks this undo's temporary files
	Modes  map[string]uint32 `json:"modes"` // folders opened up for a moment, by quoted name
}

func (f *Folder) journalPath() string { return filepath.Join(f.dir, "undo.journal") }

func (f *Folder) pending() *journal {
	b, err := os.ReadFile(f.journalPath())
	if err != nil {
		return nil
	}
	j := &journal{}
	if json.Unmarshal(b, j) != nil {
		return nil
	}
	return j
}

func (f *Folder) saveJournal(j *journal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return writeAtomic(f.journalPath(), b, 0o600)
}

// Undo carries out the chosen items of a plan. The folder is saved first, so
// the undo can itself be undone.
func (f *Folder) Undo(p *Plan, ids []int, prog Progress) (*Result, error) {
	l, err := f.lock()
	if err != nil {
		return nil, err
	}
	defer l.Close()
	if f.pending() != nil {
		return nil, ErrPending
	}
	f.keep = true
	defer func() { f.keep = false }()
	before, _, err := f.save(false, nil)
	if err != nil {
		return nil, fmt.Errorf("nothing was undone, because the folder could not be saved first: %w", err)
	}
	res := &Result{Before: before.ID, Kept: []Problem{}, Failed: []Problem{}}

	// Whatever changed since the preview was not agreed to.
	var cs []change
	if err := f.st.diff(p.Now.root(), before.root(), "", &cs); err != nil {
		return nil, err
	}
	fresh := map[string]bool{}
	for _, c := range cs {
		fresh[c.path] = true
	}
	sel, unlock := map[string]bool{}, map[string]bool{}
	for _, id := range ids {
		if id < 0 || id >= len(p.Items) {
			continue
		}
		it := &p.Items[id]
		if it.Blocked != "" {
			res.kept(it.path, it.Blocked)
			continue
		}
		if fresh[it.path] || it.from != "" && fresh[it.from] {
			res.kept(it.path, "it changed after the preview")
			continue
		}
		sel[it.path] = true
		if it.from != "" {
			sel[it.from] = true
		}
		if it.Do == DoUnlock {
			unlock[it.path] = true
		}
	}
	if len(sel) == 0 {
		return res, nil
	}
	// Another program may have cleaned up since the preview.
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return nil, err
	}
	if t.index(p.Target.ID) < 0 {
		return nil, errors.New("that saved point was cleaned up in the meantime; nothing was changed")
	}
	j := &journal{Target: p.Target.ID, Before: before.ID,
		Act: Activity{ID: tmpName(), Kind: "undo", Begin: before.ID, Time: time.Now()}}
	j.Temp = j.Act.ID
	return res, f.run(j, sel, unlock, &p.Target, before, res, prog)
}

func (f *Folder) run(j *journal, sel, unlock map[string]bool, target, before *Snap, res *Result, prog Progress) error {
	// Both lists must be readable before anything is promised or changed.
	want := map[string]*Entry{}
	if err := f.st.flatten(target.root(), "", want); err != nil {
		return damagedList(err)
	}
	if err := f.st.flatten(before.root(), "", map[string]*Entry{}); err != nil {
		return damagedList(err)
	}
	j.Paths = nil
	for p := range sel {
		j.Paths = append(j.Paths, []byte(p))
	}
	if err := f.saveJournal(j); err != nil {
		return err
	}
	if err := appendTimeline(f.tlPath(), tlRec{Act: &j.Act}); err != nil {
		return err
	}
	crashPoint("undo-journal")

	// Open what was locked, look inside, and include what is found there.
	cur := before
	for round := 0; len(unlock) > 0 && round < 100; round++ {
		root, err := f.openDir()
		if err != nil {
			return err
		}
		for p := range unlock {
			if err := root.Chmod(filepath.FromSlash(p), fileMode(want[p].Mode)); err != nil {
				res.failed(p, err)
			}
		}
		root.Close()
		if cur, _, err = f.save(false, nil); err != nil {
			return err
		}
		var cs []change
		if err := f.st.diff(target.root(), cur.root(), "", &cs); err != nil {
			return err
		}
		next := map[string]bool{}
		for _, it := range items(cs, nil) {
			under := false
			for d := it.path; d != "."; d = path.Dir(d) {
				under = under || unlock[d]
			}
			if !under {
				continue
			}
			if it.Blocked != "" {
				res.kept(it.path, it.Blocked)
				continue
			}
			sel[it.path] = true
			if it.from != "" {
				sel[it.from] = true
			}
			if it.Do == DoUnlock {
				next[it.path] = true
			}
		}
		for p := range next {
			if unlock[p] {
				delete(next, p) // opening it did not help; do not try for ever
			}
		}
		unlock = next
		j.Paths = nil
		for p := range sel {
			j.Paths = append(j.Paths, []byte(p))
		}
		if err := f.saveJournal(j); err != nil {
			return err
		}
	}
	return f.apply(j, sel, target, cur, res, prog)
}

func (f *Folder) apply(j *journal, sel map[string]bool, target, cur *Snap, res *Result, prog Progress) error {
	a, c := map[string]*Entry{}, map[string]*Entry{}
	if err := f.st.flatten(target.root(), "", a); err != nil {
		return err
	}
	if err := f.st.flatten(cur.root(), "", c); err != nil {
		return err
	}
	withParents(sel, a, c, res)
	for p := range sel { // promise nothing that the store cannot deliver
		if e := a[p]; e != nil && e.Kind == KindFile && (c[p] == nil || c[p].Kind != KindFile || c[p].Hash != e.Hash) && !f.st.has(e.Hash) {
			res.failed(p, errors.New("its saved copy is missing"))
			delete(sel, p)
		}
	}
	j.Paths = nil
	for p := range sel {
		j.Paths = append(j.Paths, []byte(p))
	}
	if err := f.saveJournal(j); err != nil {
		return err
	}
	if cur.Gone {
		if err := os.Mkdir(f.Conf.Path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		fi, err := os.Lstat(f.Conf.Path)
		if err != nil {
			return err
		}
		f.rootInfo = fi
		sel["."] = true
	}
	w := &writer{f: f, open: f.openDir, a: a, c: c, sel: sel, res: res, prog: prog, rootMode: target.Mode, curMode: cur.Mode, check: true, tag: j.Temp}
	w.reopened = map[string]uint32{}
	for q, mode := range j.Modes {
		if p, err := strconv.Unquote(q); err == nil {
			w.reopened[p] = mode
		}
	}
	w.opened = func(m map[string]uint32) error {
		if len(m) == 0 {
			return nil
		}
		if j.Modes == nil {
			j.Modes = map[string]uint32{}
		}
		for p, mode := range m {
			if _, ok := j.Modes[fmt.Sprintf("%q", p)]; !ok {
				j.Modes[fmt.Sprintf("%q", p)] = mode
			}
		}
		return f.saveJournal(j)
	}
	stop := syncEarly(f.Conf.Path)
	err := w.run()
	stop()
	if err != nil {
		return err
	}
	if err := syncTree(f.Conf.Path); err != nil {
		return err
	}
	crashPoint("undo-done")
	after, _, err := f.save(false, nil)
	if err != nil {
		return err
	}
	j.Act.End = after.ID
	if err := appendTimeline(f.tlPath(), tlRec{Act: &j.Act}); err != nil {
		return err
	}
	return os.Remove(f.journalPath())
}

// giveUp ends an interrupted undo that can be neither finished nor reversed,
// so that it does not stand in the way of others.
func (f *Folder) giveUp(res *Result) (*Result, error) {
	res.Kept = append(res.Kept, Problem{"(the whole folder)", "left as it is, because the interrupted undo can no longer be reversed; use another row in the timeline"})
	return res, os.Remove(f.journalPath())
}

func damagedList(err error) error {
	if !errors.Is(err, errCorrupt) {
		return err
	}
	return fmt.Errorf("nothing was changed, because the saved list of files is damaged. Run `undobox check`, save again, or choose another row (%w)", err)
}

// openDir opens the protected folder, if it is still the one just looked at.
func (f *Folder) openDir() (*os.Root, error) {
	if f.rootInfo == nil {
		return nil, ErrAway
	}
	r, err := openSame(f.Conf.Path, f.rootInfo)
	if errors.Is(err, errReplaced) {
		err = fmt.Errorf("%s was replaced by something else while UndoBox was working, so it stopped", f.Conf.Path)
	}
	return r, err
}

// syncEarly keeps the disk busy while files are being written, so that less is
// left to wait for at the end. It only saves time; the sync that counts is the
// one after the last file.
func syncEarly(dir string) (stop func()) {
	if runtime.GOOS != "linux" {
		return func() {}
	}
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-quit:
				return
			case <-time.After(300 * time.Millisecond):
				syncTree(dir)
			}
		}
	})
	return func() { close(quit); wg.Wait() }
}

// Resume finishes an interrupted undo, or cancels it by putting the folder
// back as it was before that undo started.
func (f *Folder) Resume(cancel bool, prog Progress) (*Result, error) {
	l, err := f.lock()
	if err != nil {
		return nil, err
	}
	defer l.Close()
	j := f.pending()
	if j == nil {
		return nil, errors.New("there is no interrupted undo here")
	}
	f.keep = true
	defer func() { f.keep = false }()
	now, _, err := f.save(false, nil)
	if err != nil {
		return nil, err
	}
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return nil, err
	}
	if root, err := f.openDir(); err == nil {
		for _, p := range f.temps {
			root.Remove(filepath.FromSlash(p)) // half-written copies; the real ones are in the store
		}
		root.Close()
	}
	ti, bi := t.index(j.Target), t.index(j.Before)
	res := &Result{Before: j.Before, Kept: []Problem{}, Failed: []Problem{}}
	if ti < 0 || bi < 0 {
		if cancel {
			return f.giveUp(res)
		}
		return nil, errors.New("the saved points of the interrupted undo are gone; `undobox resume --cancel` clears it and leaves the folder as it is")
	}
	target, before := t.Snaps[ti], t.Snaps[bi]
	a, b, n := map[string]*Entry{}, map[string]*Entry{}, map[string]*Entry{}
	for _, x := range []struct {
		s *Snap
		m map[string]*Entry
	}{{&target, a}, {&before, b}, {now, n}} {
		if err := f.st.flatten(x.s.root(), "", x.m); err != nil {
			if cancel {
				return f.giveUp(res)
			}
			return nil, damagedList(err)
		}
	}
	sel := map[string]bool{}
	same := func(x, y *Entry) bool { return x == nil && y == nil || x != nil && y != nil && sameThing(x, y) }
	for _, pb := range j.Paths {
		p := string(pb)
		cur := n[p]
		// A half-made folder has temporary permissions; that is our own doing.
		ours := cur == nil || same(cur, a[p]) || same(cur, b[p]) || cur.Kind == KindDir && (isDirLike(a[p]) || isDirLike(b[p]))
		// So is a file with the date we gave it but other content: the power went
		// before the content was on the disk.
		torn := func(want *Entry) bool {
			return cur.Kind == KindFile && want != nil && want.Kind == KindFile && cur.MTime == want.MTime
		}
		if !ours && !torn(a[p]) && !(cancel && torn(b[p])) {
			res.kept(p, "it changed after the undo was interrupted")
			continue
		}
		sel[p] = true
	}
	goal := &target
	if cancel {
		goal = &before
	}
	// The first activity stays open, because edits made since the interruption
	// are mixed into it. What we do from here on is ours alone.
	j.Act = Activity{ID: tmpName(), Kind: "undo", Begin: now.ID, Time: time.Now()}
	if err := appendTimeline(f.tlPath(), tlRec{Act: &j.Act}); err != nil {
		return res, err
	}
	if err := f.apply(j, sel, goal, now, res, prog); err != nil {
		return res, err
	}
	return res, nil
}

// withParents adds the folders that must exist before the chosen files can
// come back. If something else now has a folder's name and was not chosen, it
// stays, and so the files under that name cannot come back.
func withParents(sel map[string]bool, a, c map[string]*Entry, res *Result) {
	need := map[string]bool{}
	for p := range sel {
		if a[p] == nil {
			continue
		}
		var up []string
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if a[d] == nil || a[d].Kind != KindDir || c[d] != nil && c[d].Kind == KindDir || sel[d] {
				continue
			}
			if c[d] != nil {
				res.kept(p, "its folder's name now belongs to something else, which was left alone")
				delete(sel, p)
				up = nil
				break
			}
			up = append(up, d)
		}
		for _, d := range up {
			need[d] = true
		}
	}
	for d := range need {
		sel[d] = true
	}
}

// CopyTo writes a saved state into a new or empty folder and leaves the
// protected folder alone.
func (f *Folder) CopyTo(target int, dir string, prog Progress) (*Result, error) {
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return nil, err
	}
	i := t.index(target)
	if i < 0 {
		return nil, fmt.Errorf("there is no saved point %d", target)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if des, err := os.ReadDir(dir); err != nil {
		return nil, err
	} else if len(des) > 0 {
		return nil, fmt.Errorf("%s is not empty; choose a new or empty folder", dir)
	}
	if within(realPath(dir), f.dir) {
		return nil, errors.New("choose a folder outside UndoBox's own storage")
	}
	a, sel := map[string]*Entry{}, map[string]bool{".": true}
	if err := f.st.flatten(t.Snaps[i].root(), "", a); err != nil {
		return nil, err
	}
	res := &Result{Kept: []Problem{}, Failed: []Problem{}}
	for p, e := range a {
		if e.Kind == KindUnsaved {
			res.kept(p, "no saved copy: "+e.Note)
			continue
		}
		sel[p] = true
	}
	// It may be a folder that others can look into.
	fi, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	open := func() (*os.Root, error) {
		r, err := openSame(dir, fi)
		if err == nil {
			if err = r.Chmod(".", 0o700); err != nil {
				r.Close()
			}
		}
		return r, err
	}
	w := &writer{f: f, open: open, a: a, c: map[string]*Entry{}, sel: sel, res: res, prog: prog,
		rootMode: t.Snaps[i].Mode, tag: tmpName(), opened: func(map[string]uint32) error { return nil }}
	return res, w.run()
}

// writer changes a folder from state c to state a, for the selected paths.
// All access goes through os.Root, so a link that an agent planted can never
// lead it outside the folder.
type writer struct {
	f                 *Folder
	open              func() (*os.Root, error)
	root              *os.Root
	a, c              map[string]*Entry
	sel               map[string]bool
	res               *Result
	prog              Progress
	rootMode, curMode uint32
	check             bool // compare with the last scan before touching a file
	opened            func(map[string]uint32) error
	reopened          map[string]uint32 // folders that an interrupted undo had opened
	tag               string            // goes into the names of temporary files
	mu                sync.Mutex
	twins             map[uint64]int // how many of the chosen paths are the same file
	unflushed         []string       // restored, but maybe not on the disk yet
	done              atomic.Int64
	total, toWrite    int
}

var errMoved = errors.New("it changed while undo was running")

func (w *writer) run() (err error) {
	if w.root, err = w.open(); err != nil {
		return err
	}
	defer w.root.Close()

	w.twins = map[uint64]int{}
	for p := range w.sel {
		if st, ok := w.f.stats[p]; ok {
			w.twins[st.ino]++
		}
	}
	var delFiles, delDirs, mkDirs, files, links, modes []string
	for p := range w.sel {
		if p == "." {
			continue
		}
		o, n := w.a[p], w.c[p]
		if o != nil && o.Kind == KindUnsaved || n != nil && n.Kind == KindUnsaved {
			if !(o != nil && n != nil && sameThing(o, n)) {
				w.res.kept(p, "it has no saved copy, so undo does not touch it")
			}
			continue
		}
		if o != nil && n != nil && sameThing(o, n) {
			continue
		}
		if n != nil && (o == nil || o.Kind != n.Kind) {
			if n.Kind == KindDir {
				delDirs = append(delDirs, p)
			} else {
				delFiles = append(delFiles, p)
			}
		}
		switch {
		case o == nil:
		case o.Kind == KindDir && (n == nil || n.Kind != KindDir):
			mkDirs = append(mkDirs, p)
		case o.Kind == KindFile && (n == nil || n.Kind != KindFile || n.Hash != o.Hash):
			files = append(files, p)
		case o.Kind == KindLink:
			links = append(links, p)
		default:
			modes = append(modes, p)
		}
	}
	w.total, w.toWrite = len(delFiles)+len(files)+len(links), len(files)
	stop := w.report()
	defer stop()

	// Folders we must write in, but may not: open them, and close them after.
	open, final := map[string]uint32{}, map[string]uint32{}
	for d, m := range w.reopened {
		if n := w.c[d]; d == "." || n != nil && n.Kind == KindDir {
			final[d] = m
			if e := w.a[d]; w.sel[d] && e != nil && e.Kind == KindDir {
				final[d] = e.Mode
			}
		}
	}
	for _, l := range [][]string{delFiles, delDirs, mkDirs, files, links} {
		for _, p := range l {
			d := path.Dir(p)
			if n := w.c[d]; d != "." && n != nil && n.Kind == KindDir && n.Mode&0o300 != 0o300 {
				open[d] = n.Mode
			}
		}
	}
	for d, m := range open {
		final[d] = m
	}
	for _, p := range mkDirs {
		final[p] = w.a[p].Mode
	}
	for _, p := range modes {
		if w.a[p].Kind == KindDir {
			final[p] = w.a[p].Mode
		}
	}
	if w.check && w.curMode != 0 && w.curMode&0o300 != 0o300 && len(delFiles)+len(delDirs)+len(mkDirs)+len(files)+len(links) > 0 {
		open["."], final["."] = w.curMode, w.curMode
	}
	if err := w.opened(open); err != nil {
		return err
	}
	if w.sel["."] {
		final["."] = w.rootMode
	}
	opens := keys(open)
	sort.Strings(opens)
	for _, d := range opens {
		if d == "." {
			w.root.Chmod(".", 0o700)
			continue
		}
		if err := w.root.Chmod(filepath.FromSlash(d), 0o700); err != nil {
			w.res.failed(d, err)
		}
	}

	// A folder that is to be private again must be so before its files return.
	narrow := func(p string, now, then uint32) {
		if tight := now & then & 0o777; open[p] == 0 && tight != now&0o777 {
			if err := w.root.Chmod(filepath.FromSlash(p), fileMode(tight|0o700)); err != nil {
				w.res.failed(p, err)
			}
		}
	}
	for _, p := range modes {
		if w.a[p].Kind == KindDir {
			narrow(p, w.c[p].Mode, w.a[p].Mode)
		}
	}
	if w.check && w.sel["."] {
		narrow(".", w.curMode, w.rootMode)
	}

	parallel(delFiles, func(p string) {
		defer w.done.Add(1)
		if err := w.unchanged(p); err != nil {
			w.problem(p, err)
			return
		}
		if err := w.safe(p); err != nil {
			w.problem(p, err)
			return
		}
		w.writable(p)
		if err := w.root.Remove(filepath.FromSlash(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			w.res.failed(p, err)
			return
		}
		w.count(&w.res.Removed)
		crashPoint("undo-delete")
	})
	// Deepest first, and only when empty: a folder may hold things we keep.
	sort.Slice(delDirs, func(i, j int) bool { return delDirs[i] > delDirs[j] })
	for _, p := range delDirs {
		if w.holdsMore(p) {
			w.res.kept(p, "the folder still holds files that were left alone")
		} else if err := w.root.Remove(filepath.FromSlash(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			w.res.failed(p, err)
		} else {
			w.res.Folders++
		}
		delete(final, p)
		if w.a[p] != nil && w.a[p].Kind == KindDir {
			final[p] = w.a[p].Mode
		}
	}
	sort.Strings(mkDirs)
	for _, p := range mkDirs {
		if err := w.root.Mkdir(filepath.FromSlash(p), 0o700); err != nil {
			if fi, serr := w.root.Lstat(filepath.FromSlash(p)); serr != nil || !fi.IsDir() {
				w.res.failed(p, err)
				delete(final, p)
				continue
			}
		}
		w.res.Folders++
	}
	sort.Strings(files)
	// Files of one folder go together, so that folder is opened only once.
	parallel(batches(files, 64), func(ps []string) {
		dir, err := w.root.OpenRoot(filepath.FromSlash(path.Dir(ps[0])))
		if err != nil {
			for _, p := range ps {
				w.problem(p, err)
			}
			w.done.Add(int64(len(ps)))
			return
		}
		defer dir.Close()
		for _, p := range ps {
			if err := w.file(dir, p); err != nil {
				w.problem(p, err)
			} else {
				w.count(&w.res.Restored)
				crashPoint("undo-file")
			}
			w.done.Add(1)
		}
	})
	for _, p := range links {
		if err := w.link(p); err != nil {
			w.problem(p, err)
		} else {
			w.res.Restored++
		}
		w.done.Add(1)
	}
	for _, p := range modes {
		if e := w.a[p]; e.Kind == KindFile {
			if err := w.unchanged(p); err != nil {
				w.problem(p, err)
			} else if err := w.fileModeOnly(p, e); err != nil {
				w.problem(p, err)
			} else {
				w.res.Modes++
			}
		} else {
			w.res.Modes++
		}
	}
	if err := w.flush(); err != nil {
		return err
	}
	ds := keys(final)
	sort.Sort(sort.Reverse(sort.StringSlice(ds)))
	for _, d := range ds {
		if d == "." {
			continue
		}
		if err := w.root.Chmod(filepath.FromSlash(d), fileMode(final[d])); err != nil && !errors.Is(err, fs.ErrNotExist) {
			w.res.failed(d, err)
		}
	}
	if m, ok := final["."]; ok && m != 0 {
		if err := w.root.Chmod(".", fileMode(m)); err != nil {
			w.res.failed(".", err)
		}
	}
	sortProblems(w.res.Kept)
	sortProblems(w.res.Failed)
	return nil
}

// fileModeOnly gives a file its permissions back. If the file has a second name
// (a hard link), perhaps outside the folder, that one must not change with it.
func (w *writer) fileModeOnly(p string, e *Entry) error {
	fi, err := w.root.Lstat(filepath.FromSlash(p))
	if err != nil {
		return err
	}
	if hardLinks(fi) < 2 {
		return w.root.Chmod(filepath.FromSlash(p), fileMode(e.Mode))
	}
	dir, err := w.root.OpenRoot(filepath.FromSlash(path.Dir(p)))
	if err != nil {
		return err
	}
	defer dir.Close()
	return w.file(dir, p)
}

func sortProblems(p []Problem) { sort.Slice(p, func(i, j int) bool { return p[i].Path < p[j].Path }) }

func keys(m map[string]uint32) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// batches splits a sorted list into runs of up to most files in one folder.
func batches(files []string, most int) (out [][]string) {
	for len(files) > 0 {
		n := 1
		for n < len(files) && n < most && path.Dir(files[n]) == path.Dir(files[0]) {
			n++
		}
		out, files = append(out, files[:n]), files[n:]
	}
	return out
}

func (w *writer) count(n *int) {
	w.res.mu.Lock()
	*n++
	w.res.mu.Unlock()
}

func (w *writer) problem(p string, err error) {
	if errors.Is(err, errMoved) {
		w.res.kept(p, err.Error())
	} else {
		w.res.failed(p, err)
	}
}

func (w *writer) report() (stop func()) {
	if w.prog == nil || w.total == 0 {
		return func() {}
	}
	steps := w.total
	if flushLate {
		steps += w.toWrite // each is written, and later flushed
	}
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			w.prog(int(w.done.Load())*w.total/steps, w.total)
			select {
			case <-quit:
				w.prog(w.total, w.total)
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	})
	return func() { close(quit); wg.Wait() }
}

// unchanged makes sure the file is still the one we saved a moment ago.
func (w *writer) unchanged(p string) error {
	return w.unchangedIn(w.root, filepath.FromSlash(p), p)
}

func (w *writer) unchangedIn(dir *os.Root, name, p string) error {
	if !w.check {
		return nil
	}
	fi, err := dir.Lstat(name)
	have, known := w.f.stats[p]
	if errors.Is(err, fs.ErrNotExist) {
		if known && w.c[p] != nil && !w.replaced(p) {
			return errMoved
		}
		return nil
	}
	if err != nil {
		return err
	}
	now := statOf(fi)
	if known && have.ino != 0 && w.twins[have.ino] > 1 {
		now.ctime = have.ctime // it changed when this undo replaced the file's other name
	}
	if !known || now != have {
		return errMoved
	}
	return nil
}

// safe reads the saved copy of the file that is about to go. If that copy is
// damaged, the file may be the last good one, so it has to stay.
func (w *writer) safe(p string) error {
	n := w.c[p]
	if n == nil || n.Kind != KindFile {
		return nil
	}
	if err := w.f.st.verify(n.Hash); err != nil {
		return errors.New("left as it is, because its saved copy is damaged; run `undobox check`, then save again")
	}
	return nil
}

// replaced is true when this undo itself just removed what was at p.
func (w *writer) replaced(p string) bool {
	return w.a[p] != nil && w.c[p] != nil && w.a[p].Kind != w.c[p].Kind
}

func (w *writer) holdsMore(p string) bool {
	d, err := w.root.Open(filepath.FromSlash(p))
	if err != nil {
		return false
	}
	defer d.Close()
	names, _ := d.Readdirnames(1)
	return len(names) > 0
}

// writable clears the read-only mark, which on Windows blocks replacing a file.
func (w *writer) writable(p string) {
	if n := w.c[p]; runtime.GOOS == "windows" && n != nil && n.Kind == KindFile && n.Mode&0o200 == 0 {
		w.root.Chmod(filepath.FromSlash(p), 0o600)
	}
}

func (w *writer) tempName() string { return tempPrefix + w.tag + "-" + tmpName() }

func (w *writer) temp(p string) string {
	return filepath.FromSlash(path.Join(path.Dir(p), w.tempName()))
}

// file writes the old content beside the target and then swaps it in, so the
// target is always either the complete old file or the complete new one.
func (w *writer) file(dir *os.Root, p string) (err error) {
	e, name, tmp := w.a[p], path.Base(p), w.tempName()
	out, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			dir.Remove(tmp)
		}
	}()
	err = w.f.st.writeTo(e.Hash, e.Size, out)
	if err == nil && runtime.GOOS != "windows" {
		err = out.Chmod(fileMode(e.Mode))
	}
	if err == nil && flushLate && e.Mode&0o200 == 0 {
		err = out.Sync() // flush cannot open a read-only file
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	crashPoint("undo-temp")
	mt := time.Unix(0, e.MTime)
	if err := dir.Chtimes(tmp, mt, mt); err != nil {
		return err
	}
	if runtime.GOOS == "windows" { // a read-only file must be closed first there
		if err := dir.Chmod(tmp, fileMode(e.Mode)); err != nil {
			return err
		}
	}
	if err := w.safe(p); err != nil {
		return err
	}
	if err := w.unchangedIn(dir, name, p); err != nil {
		return err
	}
	w.writable(p)
	if err := dir.Rename(tmp, name); err != nil {
		return err
	}
	if flushLate && e.Mode&0o200 != 0 {
		w.mu.Lock()
		w.unflushed = append(w.unflushed, p)
		w.mu.Unlock()
	}
	return nil
}

// flush sends the content of all restored files to the disk, on systems that
// cannot do so for a whole disk at once. Doing it for each file as it is
// written takes about seven times as long. Until this is done the journal
// stays, so after a power cut `resume` finds and repairs what is missing.
func (w *writer) flush() error {
	if len(w.unflushed) == 0 {
		return nil
	}
	sort.Strings(w.unflushed)
	var first error
	one := func(p string, how func(*os.File) error) bool {
		out, err := w.root.OpenFile(filepath.FromSlash(p), os.O_RDWR, 0)
		if err != nil {
			return false // gone again, or in use by a program that shuts others out
		}
		defer out.Close()
		if err := how(out); err != nil {
			w.mu.Lock()
			if first == nil {
				first = fmt.Errorf("%s: %w", p, err)
			}
			w.mu.Unlock()
		}
		return true
	}
	parallel(w.unflushed, func(p string) {
		one(p, flushContent)
		w.done.Add(1)
	})
	// Names, dates and sizes go out in order, so one full flush takes them all.
	for i := len(w.unflushed) - 1; i >= 0 && !one(w.unflushed[i], (*os.File).Sync); i-- {
	}
	return first
}

func (w *writer) link(p string) error {
	if err := w.unchanged(p); err != nil {
		return err
	}
	tmp := w.temp(p)
	if err := w.root.Symlink(w.a[p].Link, tmp); err != nil {
		if runtime.GOOS == "windows" && strings.Contains(err.Error(), "privilege") {
			return errors.New("Windows only allows links when Developer Mode is on")
		}
		return err
	}
	if err := w.root.Rename(tmp, filepath.FromSlash(p)); err != nil {
		w.root.Remove(tmp)
		return err
	}
	return nil
}
