package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const tempPrefix = ".undobox-tmp-"

var ErrForgotten = errors.New("this folder is no longer protected")

type fstat struct {
	size, mtime, ctime int64
	ino                uint64
	mode               uint32
}

func statOf(fi fs.FileInfo) fstat {
	ct, ino := sysStat(fi)
	return fstat{size: fi.Size(), mtime: fi.ModTime().UnixNano(), ctime: ct, ino: ino, mode: modeBits(fi.Mode())}
}

type cached struct {
	fstat
	hash Hash
}

type node struct {
	e    Entry
	st   fstat
	rel  string // with forward slashes
	kids []*node
	full Hash // its content, if there was no room to save it
}

// Progress is told how many files are done, and how many need saving.
type Progress func(done, total int)

// Unsaved is something that is in the folder but has no saved copy.
type Unsaved struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Size   int64  `json:"size"`
	Dir    bool   `json:"dir"`
}

type Report struct {
	Snap       Snap
	New        bool // a new snapshot was needed
	First      bool // the very first snapshot of this folder
	WasUnsaved int  // unsaved items in the snapshot before this one
	NewBytes   int64
	Unsaved    []Unsaved
	Unstable   []string // saved while something was still writing to them
	Took       time.Duration
	Trouble    string // the save worked, but cleaning up old copies did not

	refused []int64 // sizes of the files there was no room for
}

var ErrAway = errors.New("the folder is not there right now (is its drive connected?)")

type scanner struct {
	f       *Folder
	root    *os.Root // everything is read through this handle, so no link leads outside
	old     map[string]cached
	oldTime int64
	sem     chan struct{}
	wg      sync.WaitGroup
	mu      sync.Mutex
	todo    []*node
	temps   []string
	temp    string // how temporary files of an unfinished undo start
}

func (s *scanner) skip(rel, name string) bool {
	for _, p := range s.f.Conf.Skip {
		p = strings.TrimSuffix(filepath.ToSlash(p), "/")
		if ok, _ := path.Match(p, name); ok {
			return true
		}
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
	}
	return false
}

func unsaved(n *node, was byte, note string) {
	n.e.Kind, n.e.Was, n.e.Note = KindUnsaved, was, note
	n.e.Size, n.e.MTime = n.st.size, n.st.mtime
	if was == 'd' {
		n.e.Size, n.e.MTime = 0, 0
	}
}

var errReplaced = errors.New("it was replaced by something else at the same moment")

// openSame opens a folder and makes sure it is the one that was looked at
// before, not something that took its place, such as a link to elsewhere.
func openSame(path string, want fs.FileInfo) (*os.Root, error) {
	r, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	have, err := r.Stat(".")
	if err == nil && !os.SameFile(have, want) {
		err = errReplaced
	}
	if err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// openKid opens a folder inside another one, with the same promise.
func openKid(r *os.Root, name string, want fs.FileInfo) (*os.Root, error) {
	k, err := r.OpenRoot(name)
	if err != nil || runtime.GOOS == "windows" { // there, the handle alone keeps us inside
		return k, err
	}
	have, err := k.Stat(".")
	if err == nil && !os.SameFile(have, want) {
		err = errReplaced
	}
	if err != nil {
		k.Close()
		return nil, err
	}
	return k, nil
}

func (s *scanner) start(n *node) {
	r, err := s.root.OpenRoot(".")
	if err != nil {
		unsaved(n, 'd', cannotRead(err))
		return
	}
	s.dir(n, r)
}

func cannotRead(err error) string {
	if errors.Is(err, fs.ErrPermission) {
		return noteLocked
	}
	return "could not be read: " + plainErr(err)
}

// dir lists one folder, given as an open handle, which it closes.
func (s *scanner) dir(n *node, r *os.Root) {
	defer r.Close()
	var des []fs.DirEntry
	d, err := r.Open(".")
	if err == nil {
		des, err = d.ReadDir(-1)
		d.Close()
	}
	if err != nil {
		unsaved(n, 'd', cannotRead(err))
		return
	}
	n.kids = make([]*node, 0, len(des))
	for _, de := range des {
		name := de.Name()
		k := &node{e: Entry{Name: name}, rel: name}
		if n.rel != "" {
			k.rel = n.rel + "/" + name
		}
		if s.temp != "" && strings.HasPrefix(name, s.temp) {
			s.mu.Lock()
			s.temps = append(s.temps, k.rel)
			s.mu.Unlock()
			continue
		}
		fi, err := de.Info() // came with the listing, through the same handle
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // deleted while we were looking
			}
			unsaved(k, 'o', noteLocked)
			n.kids = append(n.kids, k)
			continue
		}
		k.st, k.e.Mode = statOf(fi), entryMode(fi)
		n.kids = append(n.kids, k)
		switch mode := fi.Mode(); {
		case s.skip(k.rel, name):
			was := byte('f')
			if mode.IsDir() {
				was = 'd'
			}
			unsaved(k, was, noteSkip)
			k.e.Size, k.e.MTime = 0, 0
		case mode.IsDir():
			k.e.Kind = KindDir
			kid, err := openKid(r, name, fi)
			if errors.Is(err, fs.ErrNotExist) {
				k.e.Kind = 0
				continue
			} else if err != nil {
				unsaved(k, 'd', cannotRead(err))
				continue
			}
			s.wg.Add(1)
			select {
			case s.sem <- struct{}{}:
				go func() { defer s.wg.Done(); s.dir(k, kid); <-s.sem }()
			default:
				s.dir(k, kid)
				s.wg.Done()
			}
		case mode&fs.ModeSymlink != 0:
			k.e.Kind, k.e.Mode = KindLink, 0
			if k.e.Link, err = r.Readlink(name); err != nil {
				unsaved(k, 'o', "the link could not be read")
			}
		case mode.IsRegular():
			s.file(k, fi)
		default:
			unsaved(k, 'o', noteOdd)
		}
	}
}

func (s *scanner) file(n *node, fi fs.FileInfo) {
	n.e.Kind, n.e.Size, n.e.MTime = KindFile, n.st.size, n.st.mtime
	if cloudOnly(fi) {
		unsaved(n, 'f', noteCloud)
		return
	}
	if n.st.size > s.f.Conf0.MaxFileMB<<20 {
		unsaved(n, 'f', noteBig)
		return
	}
	// Trust an earlier hash only if nothing about the file moved, and it was
	// not touched around the time of that scan (clocks are coarse).
	if c, ok := s.old[n.rel]; ok && c.fstat == n.st && max(n.st.ctime, 0) < s.oldTime &&
		(n.st.ctime != 0 || n.st.mtime < s.oldTime) && s.f.st.has(c.hash) {
		n.e.Hash = c.hash
		return
	} else if ok && c.fstat == n.st && max(n.st.ctime, 0) < s.oldTime && (n.st.ctime != 0 || n.st.mtime < s.oldTime) &&
		n.st.size > s.f.st.room.Load() {
		n.full = c.hash // it did not fit last time, and does not now: no need to read it all again
		unsaved(n, 'f', noteRoom)
		return
	}
	s.mu.Lock()
	s.todo = append(s.todo, n)
	s.mu.Unlock()
}

func plainErr(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		err = le.Err
	}
	return err.Error()
}

func workers() int { return min(max(runtime.NumCPU(), 2), 8) }

func parallel[T any](items []T, fn func(T)) { parallelN(workers(), items, fn) }

func parallelN[T any](n int, items []T, fn func(T)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, len(items)) {
		wg.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(items)); i = next.Add(1) - 1 {
				fn(items[i])
			}
		})
	}
	wg.Wait()
}

// Save takes a snapshot. If nothing changed since the last one, that one is
// returned and nothing is written.
func (f *Folder) Save(auto bool, prog Progress) (*Snap, *Report, error) {
	l, err := f.lock()
	if err != nil {
		return nil, nil, err
	}
	defer l.Close()
	return f.save(auto, prog)
}

func (f *Folder) save(auto bool, prog Progress) (*Snap, *Report, error) {
	t0 := time.Now()
	if c, err := LoadConfig(); err != nil {
		return nil, nil, err
	} else if !c.has(f.Conf.ID) {
		return nil, nil, ErrForgotten // meanwhile, by another program
	}
	t, err := readEnd(f.tlPath())
	if err != nil {
		return nil, nil, err
	}
	fi, err := os.Lstat(f.Conf.Path)
	gone := errors.Is(err, fs.ErrNotExist)
	if gone {
		if _, perr := os.Stat(filepath.Dir(f.Conf.Path)); perr != nil {
			return nil, nil, ErrAway
		}
		if t.last() == nil {
			return nil, nil, ErrAway
		}
	} else if err != nil {
		return nil, nil, err
	} else if !fi.IsDir() {
		return nil, nil, fmt.Errorf("%s has been replaced by something that is not a folder; move that aside first", f.Conf.Path)
	}
	if err := f.st.loadIfNew(); err != nil {
		return nil, nil, err
	}

	room := f.Conf0.CapGB<<30 - f.st.used
	if free, total, err := freeSpace(f.dir); err == nil {
		room = min(room, free-diskReserve(total)) // never fill the disk
	}
	if err := f.st.begin(max(room, 0)); err != nil {
		return nil, nil, err
	}
	defer f.st.guard(true)

	s := &scanner{f: f, sem: make(chan struct{}, workers())}
	s.old, s.oldTime = f.readCache()
	if j := f.pending(); j != nil {
		s.temp = tempPrefix + j.Temp + "-"
	}
	root := &node{e: Entry{Kind: KindDir}}
	f.rootInfo = nil
	if !gone {
		root.e.Mode = modeBits(fi.Mode())
		if s.root, err = openSame(f.Conf.Path, fi); err == nil {
			defer s.root.Close()
			f.rootInfo = fi
			s.start(root)
			s.wg.Wait()
		} else if errors.Is(err, fs.ErrPermission) {
			unsaved(root, 'd', noteLocked)
		} else {
			return nil, nil, fmt.Errorf("cannot read %s: %w", f.Conf.Path, err)
		}
		if root.e.Kind == KindUnsaved {
			if root.e.Note == noteLocked {
				return nil, nil, fmt.Errorf("%s has been locked: its permissions were taken away. `undobox undo` opens it again", f.Conf.Path)
			}
			return nil, nil, fmt.Errorf("cannot read %s: %s", f.Conf.Path, root.e.Note)
		}
	}
	rep := &Report{First: t.last() == nil}
	if !rep.First {
		rep.WasUnsaved = t.last().Unsaved
	}
	f.stats, f.temps = map[string]fstat{}, s.temps
	if last := t.last(); last != nil && !gone && !last.Gone && last.Mode == root.e.Mode && len(s.todo) == 0 {
		files := 0
		if f.unchanged(root, last.root(), rep, &files) && files == len(s.old) {
			snap := *last
			return f.finish(&snap, rep, t0, auto, prog)
		}
		rep.Unsaved, rep.refused = nil, nil
	}
	f.storeFiles(s, rep, prog)

	snap := Snap{ID: t.Next, Time: time.Now(), Mode: root.e.Mode, Auto: auto, Gone: gone}
	cache := map[string]cached{}
	rh, err := f.buildTree(root, &snap, rep, cache)
	if err != nil {
		return nil, nil, err
	}
	snap.Root = rh.String()
	if err := f.st.commit(); err != nil {
		return nil, nil, err
	}
	crashPoint("before-timeline")
	rep.NewBytes = f.st.written.Load()
	if last := t.last(); last != nil && last.Root == snap.Root && last.Gone == snap.Gone && last.Mode == snap.Mode {
		snap = *last
	} else {
		if err := appendTimeline(f.tlPath(), tlRec{Snap: &snap}); err != nil {
			return nil, nil, err
		}
		t.Snaps = append(t.Snaps, snap)
		t.Next++
		rep.New = true
	}
	if len(s.todo) > 0 || len(s.old) != len(cache) {
		f.writeCache(cache, t0)
	}
	return f.finish(&snap, rep, t0, auto, prog)
}

// finish cleans up after a save. If that made room for files that did not fit,
// they are saved after all.
func (f *Folder) finish(snap *Snap, rep *Report, t0 time.Time, auto bool, prog Progress) (*Snap, *Report, error) {
	if (rep.New || len(rep.refused) > 0) && !f.keep {
		freed, err := f.tidy(false, rep.refused)
		if err != nil { // this save is safe all the same
			rep.Trouble = "old saved copies could not be cleaned up: " + err.Error()
		} else if freed && len(rep.refused) > 0 && !f.again {
			f.again = true
			s2, r2, err := f.save(auto, prog)
			f.again = false
			if err == nil {
				r2.New, r2.First, r2.WasUnsaved = r2.New || rep.New, rep.First, rep.WasUnsaved
				r2.NewBytes += rep.NewBytes
				r2.Took = time.Since(t0)
				return s2, r2, nil
			}
		}
	}
	rep.Snap, rep.Took = *snap, time.Since(t0)
	return snap, rep, nil
}

func (r *Report) unsaved(n *node) {
	r.Unsaved = append(r.Unsaved, Unsaved{Path: n.rel, Reason: n.e.Note, Size: n.e.Size, Dir: n.e.Was == 'd'})
	if n.e.Note == noteRoom {
		r.refused = append(r.refused, n.e.Size)
	}
}

// storeFiles reads and stores every file that is new or may have changed.
func (f *Folder) storeFiles(s *scanner, rep *Report, prog Progress) {
	sort.Slice(s.todo, func(i, j int) bool { return s.todo[i].rel < s.todo[j].rel })
	var done atomic.Int64
	stop := make(chan struct{})
	var tick sync.WaitGroup
	if prog != nil && len(s.todo) > 0 {
		tick.Go(func() {
			for {
				prog(int(done.Load()), len(s.todo))
				select {
				case <-stop:
					prog(len(s.todo), len(s.todo))
					return
				case <-time.After(200 * time.Millisecond):
				}
			}
		})
	}
	// Many reads at once: files that are not in memory mostly wait for the disk.
	// Files of one folder share its handle.
	save := func(dir *os.Root, err error, n *node) {
		defer done.Add(1)
		var sf savedFile
		if err == nil {
			sf, err = f.st.saveFile(dir, path.Base(n.rel))
		}
		switch {
		case err == nil:
			// Permissions belong to the content they were read with: a secret
			// may have been locked away just before it was written.
			n.e.Hash, n.e.Size, n.e.MTime, n.e.Mode = sf.hash, sf.size, sf.mtime, sf.mode
			if sf.unstable {
				n.st = fstat{} // look again next time
				s.mu.Lock()
				rep.Unstable = append(rep.Unstable, n.rel)
				s.mu.Unlock()
			}
		case errors.Is(err, errNoRoom):
			n.full = sf.hash
			unsaved(n, 'f', noteRoom)
		case errors.Is(err, fs.ErrNotExist):
			n.e.Kind = 0 // deleted before we could read it
		case errors.Is(err, fs.ErrPermission):
			unsaved(n, 'f', noteLocked)
		default:
			unsaved(n, 'f', "could not be read: "+plainErr(err))
		}
	}
	var groups [][]*node
	for rest := s.todo; len(rest) > 0; {
		n := 1
		for n < len(rest) && n < 16 && path.Dir(rest[n].rel) == path.Dir(rest[0].rel) {
			n++
		}
		groups, rest = append(groups, rest[:n]), rest[n:]
	}
	parallelN(4*workers(), groups, func(ns []*node) {
		dir, err := s.root.OpenRoot(filepath.FromSlash(path.Dir(ns[0].rel)))
		if err == nil {
			defer dir.Close()
		}
		for _, n := range ns {
			save(dir, err, n)
		}
	})
	close(stop)
	tick.Wait()
}

// unchanged compares what is on the disk with a saved listing. Most background
// checks end here, without writing anything.
func (f *Folder) unchanged(n *node, h Hash, rep *Report, files *int) bool {
	es, err := f.st.tree(h)
	if err != nil || len(es) != len(n.kids) {
		return false
	}
	sortKids(n)
	for i, k := range n.kids {
		if k.e.Kind == KindDir {
			if es[i].Kind != KindDir || es[i].Name != k.e.Name || es[i].Mode != k.e.Mode || !f.unchanged(k, es[i].Hash, rep, files) {
				return false
			}
		} else if k.e != es[i] {
			return false
		}
		switch k.e.Kind {
		case KindFile:
			*files++
		case KindUnsaved:
			if k.full != (Hash{}) {
				*files++
			}
			rep.unsaved(k)
		}
		if f.keep {
			f.stats[k.rel] = k.st
		}
	}
	return true
}

func sortKids(n *node) {
	byName := func(a, b *node) int { return strings.Compare(a.e.Name, b.e.Name) }
	if !slices.IsSortedFunc(n.kids, byName) {
		slices.SortFunc(n.kids, byName)
	}
}

func (f *Folder) buildTree(n *node, snap *Snap, rep *Report, cache map[string]cached) (Hash, error) {
	sortKids(n)
	es := make([]Entry, 0, len(n.kids))
	for _, k := range n.kids {
		switch k.e.Kind {
		case 0:
			continue
		case KindDir:
			h, err := f.buildTree(k, snap, rep, cache)
			if err != nil {
				return h, err
			}
			k.e.Hash = h
		case KindFile:
			snap.Files++
			snap.Bytes += k.e.Size
			if k.st != (fstat{}) {
				cache[k.rel] = cached{k.st, k.e.Hash}
			}
		case KindUnsaved:
			snap.Unsaved++
			if k.full != (Hash{}) && k.st != (fstat{}) {
				cache[k.rel] = cached{k.st, k.full}
			}
			rep.unsaved(k)
		}
		f.stats[k.rel] = k.st
		es = append(es, k.e)
	}
	return f.st.put(encodeTree(es), true)
}

// The cache remembers what each file looked like, so unchanged files are not
// read again. Losing it only costs time, and a damaged one is ignored.
func (f *Folder) cachePath() string { return filepath.Join(f.dir, "scan.cache") }

func (f *Folder) readCache() (map[string]cached, int64) {
	fi, err := os.Stat(f.cachePath())
	if err != nil {
		return nil, 0
	}
	if f.cacheSeen != nil && os.SameFile(fi, f.cacheSeen) && fi.ModTime().Equal(f.cacheSeen.ModTime()) && fi.Size() == f.cacheSeen.Size() {
		return f.cache, f.cacheTime // still the file we read last time
	}
	b, err := os.ReadFile(f.cachePath())
	if err != nil || len(b) < sha256.Size {
		return nil, 0
	}
	body := b[:len(b)-sha256.Size]
	if sum := sha256.Sum256(body); !bytes.Equal(sum[:], b[len(body):]) {
		return nil, 0
	}
	r := reader{b: body}
	when, n := r.int(), r.uint()
	m := make(map[string]cached, min(n, uint64(len(body)/40)))
	for len(r.b) > 0 {
		p := r.str()
		m[p] = cached{fstat{size: r.int(), mtime: r.int(), ctime: r.int(), ino: r.uint(), mode: uint32(r.uint())}, r.hash()}
	}
	if r.bad {
		return nil, 0
	}
	f.cache, f.cacheTime, f.cacheSeen = m, when, fi
	return m, when
}

func (f *Folder) writeCache(m map[string]cached, began time.Time) {
	b := make([]byte, 0, 128*len(m)+64)
	b = binary.AppendVarint(b, began.Add(-2*time.Second).UnixNano())
	b = binary.AppendUvarint(b, uint64(len(m)))
	for p, c := range m {
		b = putStr(b, p)
		b = binary.AppendVarint(b, c.size)
		b = binary.AppendVarint(b, c.mtime)
		b = binary.AppendVarint(b, c.ctime)
		b = binary.AppendUvarint(b, c.ino)
		b = binary.AppendUvarint(b, uint64(c.mode))
		b = append(b, c.hash[:]...)
	}
	sum := sha256.Sum256(b)
	tmp := f.cachePath() + ".tmp"
	if os.WriteFile(tmp, append(b, sum[:]...), 0o600) == nil {
		os.Rename(tmp, f.cachePath())
	}
}
