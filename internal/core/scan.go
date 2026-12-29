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
}

var ErrAway = errors.New("the folder is not there right now (is its drive connected?)")

type scanner struct {
	f       *Folder
	root    string
	old     map[string]cached
	oldTime int64
	sem     chan struct{}
	wg      sync.WaitGroup
	mu      sync.Mutex
	todo    []*node
	temps   []string
	temp    string // how temporary files of an unfinished undo start
	err     error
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

func (s *scanner) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
}

func unsaved(n *node, was byte, note string) {
	n.e.Kind, n.e.Was, n.e.Note = KindUnsaved, was, note
	n.e.Size, n.e.MTime = n.st.size, n.st.mtime
	if was == 'd' {
		n.e.Size, n.e.MTime = 0, 0
	}
}

func (s *scanner) dir(n *node) {
	full := filepath.Join(s.root, filepath.FromSlash(n.rel))
	des, err := os.ReadDir(full)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			unsaved(n, 'd', noteLocked)
		} else if !errors.Is(err, fs.ErrNotExist) {
			unsaved(n, 'd', "could not be read: "+plainErr(err))
		}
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
		fi, err := de.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // deleted while we were looking
			}
			unsaved(k, 'o', noteLocked)
			n.kids = append(n.kids, k)
			continue
		}
		k.st, k.e.Mode = statOf(fi), modeBits(fi.Mode())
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
			s.wg.Add(1)
			select {
			case s.sem <- struct{}{}:
				go func() { defer s.wg.Done(); s.dir(k); <-s.sem }()
			default:
				s.dir(k)
				s.wg.Done()
			}
		case mode&fs.ModeSymlink != 0:
			k.e.Kind, k.e.Mode = KindLink, 0
			if k.e.Link, err = os.Readlink(filepath.Join(full, name)); err != nil {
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
	t, err := readTimeline(f.tlPath())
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
	if err := f.st.load(); err != nil {
		return nil, nil, err
	}

	room := f.Conf0.CapGB<<30 - f.st.used
	if free, total, err := freeSpace(f.dir); err == nil {
		// Never fill the disk: leave 2 GB, or a twentieth of a small disk.
		room = min(room, free-min(2<<30, total/20))
	}
	if err := f.st.begin(max(room, 0)); err != nil {
		return nil, nil, err
	}
	defer f.st.guard(true)

	s := &scanner{f: f, root: f.Conf.Path, sem: make(chan struct{}, workers())}
	s.old, s.oldTime = f.readCache()
	if j := f.pending(); j != nil {
		s.temp = tempPrefix + j.Temp + "-"
	}
	root := &node{e: Entry{Kind: KindDir}}
	if !gone {
		root.e.Mode = modeBits(fi.Mode())
		s.dir(root)
		s.wg.Wait()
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
	f.storeFiles(s, rep, prog)
	if s.err != nil {
		return nil, nil, s.err
	}

	snap := Snap{ID: t.Next, Time: time.Now(), Mode: root.e.Mode, Auto: auto, Gone: gone}
	f.stats = map[string]fstat{}
	f.temps = s.temps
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
	if rep.New && !f.keep {
		if err := f.tidy(t, false); err != nil {
			return nil, nil, err
		}
	}
	rep.Snap, rep.Took = snap, time.Since(t0)
	return &snap, rep, nil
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
	parallelN(4*workers(), s.todo, func(n *node) {
		defer done.Add(1)
		sf, err := f.st.saveFile(filepath.Join(s.root, filepath.FromSlash(n.rel)))
		switch {
		case err == nil:
			n.e.Hash, n.e.Size, n.e.MTime = sf.hash, sf.size, sf.mtime
			if sf.unstable {
				n.st = fstat{} // look again next time
				s.mu.Lock()
				rep.Unstable = append(rep.Unstable, n.rel)
				s.mu.Unlock()
			}
		case errors.Is(err, errNoRoom):
			unsaved(n, 'f', noteRoom)
		case errors.Is(err, fs.ErrNotExist):
			n.e.Kind = 0 // deleted before we could read it
		case errors.Is(err, fs.ErrPermission):
			unsaved(n, 'f', noteLocked)
		default:
			unsaved(n, 'f', "could not be read: "+plainErr(err))
		}
	})
	close(stop)
	tick.Wait()
}

func (f *Folder) buildTree(n *node, snap *Snap, rep *Report, cache map[string]cached) (Hash, error) {
	sort.Slice(n.kids, func(i, j int) bool { return n.kids[i].e.Name < n.kids[j].e.Name })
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
			rep.Unsaved = append(rep.Unsaved, Unsaved{Path: k.rel, Reason: k.e.Note, Size: k.e.Size, Dir: k.e.Was == 'd'})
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
