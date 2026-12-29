package core

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Snap is one saved state of the folder.
type Snap struct {
	ID      int       `json:"id"`
	Time    time.Time `json:"time"`
	Root    string    `json:"root"`
	Mode    uint32    `json:"mode"`
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`
	Unsaved int       `json:"unsaved,omitempty"`
	Auto    bool      `json:"auto,omitempty"` // taken by the background check
	Gone    bool      `json:"gone,omitempty"` // the folder itself did not exist
}

// root never returns the empty hash, which means "no folder": a damaged entry
// must end in an error, not look like a folder without files.
func (s *Snap) root() Hash {
	h, err := parseHash(s.Root)
	if err != nil || h == (Hash{}) {
		return sha256.Sum256([]byte("damaged"))
	}
	return h
}

// short keeps what other programs tell us within bounds. Names that are too
// long are replaced by a fingerprint, always the same one for the same name.
func short(s string) string {
	if len(s) <= 200 {
		return s
	}
	return fmt.Sprintf("long-%x", sha256.Sum256([]byte(s)))
}

func (a *Activity) shorten() {
	a.ID, a.Group, a.Agent = short(a.ID), short(a.Group), short(a.Agent)
	if len(a.Cmd) > 4000 {
		a.Cmd = strings.ToValidUTF8(a.Cmd[:4000], "") + "…"
	}
}

// Activity is something known to have been working in the folder between two
// snapshots: a command run through UndoBox, an agent's tool call, or an undo.
type Activity struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"` // run, tool or undo
	Agent string    `json:"agent,omitempty"`
	Cmd   string    `json:"cmd,omitempty"`
	Group string    `json:"group,omitempty"`
	PID   int       `json:"pid,omitempty"`
	Begin int       `json:"begin"`
	End   int       `json:"end,omitempty"`  // 0 while it is not known to have ended
	Seen  int       `json:"seen,omitempty"` // the latest snapshot while a command was surely still at work
	Time  time.Time `json:"time"`
	Exit  *int      `json:"exit,omitempty"`
}

func (a *Activity) lockFile() string { return "run-" + a.ID + ".lock" }

// running reports whether an activity is still at work. The program running it
// holds a lock for as long as it lives; a process number alone could belong to
// something else by now.
func (t *timeline) running(a *Activity) bool {
	if a.End != 0 || a.PID == 0 {
		return false
	}
	live, known := t.live[a.ID]
	if known {
		return live
	}
	if pidAlive(a.PID) {
		if l, err := os.OpenFile(filepath.Join(t.dir, filepath.Base(a.lockFile())), os.O_RDWR, 0); err == nil {
			free, err := tryLock(l)
			live = err == nil && !free
			l.Close()
		}
	}
	t.live[a.ID] = live
	return live
}

// timeline is an append-only log. A torn last line, left by a crash, is skipped.
type timeline struct {
	Snaps []Snap
	Acts  []*Activity
	Next  int
	dir   string
	live  map[string]bool
}

type tlRec struct {
	Snap *Snap     `json:"snap,omitempty"`
	Act  *Activity `json:"act,omitempty"` // a later record with the same id replaces the earlier one
	Next int       `json:"next,omitempty"`
}

func readTimeline(path string) (*timeline, error) {
	t := &timeline{Next: 1, dir: filepath.Dir(path), live: map[string]bool{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	t.read(b)
	return t, nil
}

// readEnd reads only the end of the log. That is enough to know the latest
// snapshot, and stays quick when there are weeks of history.
func readEnd(path string) (*timeline, error) {
	const size = 64 << 10
	f, err := os.Open(path)
	if err != nil {
		return readTimeline(path)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() <= size {
		return readTimeline(path)
	}
	b := make([]byte, size)
	if _, err := f.ReadAt(b, fi.Size()-size); err != nil {
		return readTimeline(path)
	}
	_, b, _ = bytes.Cut(b, []byte("\n"))
	t := &timeline{Next: 1, dir: filepath.Dir(path), live: map[string]bool{}}
	if t.read(b); len(t.Snaps) == 0 {
		return readTimeline(path)
	}
	return t, nil
}

func (t *timeline) read(b []byte) {
	acts := map[string]*Activity{}
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		var r tlRec
		if len(line) > 1<<20 || json.Unmarshal(line, &r) != nil {
			continue
		}
		if r.Snap != nil {
			t.Snaps = append(t.Snaps, *r.Snap)
			t.Next = max(t.Next, r.Snap.ID+1)
		}
		t.Next = max(t.Next, r.Next)
		if r.Act != nil {
			if old := acts[r.Act.ID]; old != nil {
				*old = *r.Act
			} else {
				acts[r.Act.ID] = r.Act
				t.Acts = append(t.Acts, r.Act)
			}
		}
	}
}

func appendTimeline(path string, r tlRec) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// The leading newline ends a line that a crash may have left unfinished.
	if _, err = f.Write(append(append([]byte{'\n'}, b...), '\n')); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (t *timeline) rewrite(path string) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.Encode(tlRec{Next: t.Next})
	for _, a := range t.Acts {
		enc.Encode(tlRec{Act: a})
	}
	for i := range t.Snaps { // last, because readEnd looks for them there
		enc.Encode(tlRec{Snap: &t.Snaps[i]})
	}
	return writeAtomic(path, b.Bytes(), 0o600)
}

func (t *timeline) last() *Snap {
	if len(t.Snaps) == 0 {
		return nil
	}
	return &t.Snaps[len(t.Snaps)-1]
}

func (t *timeline) index(id int) int {
	i := sort.Search(len(t.Snaps), func(i int) bool { return t.Snaps[i].ID >= id })
	if i < len(t.Snaps) && t.Snaps[i].ID == id {
		return i
	}
	return -1
}

// Folder is an opened protected folder.
type Folder struct {
	Conf     FolderConf
	Conf0    *Config
	dir      string
	st       *store
	alive    *os.File      // held while an activity of ours runs
	rootInfo os.FileInfo   // the folder itself, as it was at the last save
	Wait     time.Duration // for another save or undo to finish; 0 means ten minutes

	cache     map[string]cached // the scan cache as last read, for programs that check often
	cacheTime int64
	cacheSeen os.FileInfo

	stats map[string]fstat // from the latest scan
	again bool             // this save repeats one that lacked room
	keep  bool             // do not clean up: an undo is being prepared or carried out
	temps []string         // leftovers of an interrupted undo, seen by the latest scan
}

func OpenFolder(c *Config, id string) (*Folder, error) {
	h, err := ensureHome()
	if err != nil {
		return nil, err
	}
	for _, f := range c.Folders {
		if f.ID != id {
			continue
		}
		dir := filepath.Join(h, "folders", id)
		if _, err := os.Stat(dir); err != nil {
			return nil, fmt.Errorf("the saved copies of %s are gone (%s); protect the folder again to start over", f.Path, dir)
		}
		st, err := openStore(dir)
		if err != nil {
			return nil, err
		}
		return &Folder{Conf: f, Conf0: c, dir: dir, st: st}, nil
	}
	return nil, errors.New("that folder is not protected")
}

// Close lets go of open files. The Folder stays usable; what it remembers
// makes the next Save faster.
func (f *Folder) Close()         { f.st.close() }
func (f *Folder) tlPath() string { return filepath.Join(f.dir, "timeline.jsonl") }
func (f *Folder) lock() (*os.File, error) {
	return lockPath(filepath.Join(f.dir, "lock"), cmp.Or(f.Wait, 10*time.Minute))
}

// Begin notes that something is about to work in the folder, after saving it.
func (f *Folder) Begin(a Activity, prog Progress) (*Activity, *Report, error) {
	snap, rep, err := f.Save(false, prog)
	if err != nil {
		return nil, rep, err
	}
	a.Begin, a.Time = snap.ID, time.Now()
	if a.ID == "" {
		a.ID = tmpName()
	}
	a.shorten()
	if a.PID != 0 {
		if f.alive, err = lockPath(filepath.Join(f.dir, a.lockFile()), time.Second); err != nil {
			return nil, rep, err
		}
	}
	return &a, rep, f.logAct(&a)
}

// End saves the folder again and closes the activity.
func (f *Folder) End(a *Activity, prog Progress) (*Report, error) {
	defer func() {
		if f.alive != nil {
			f.alive.Close()
			os.Remove(filepath.Join(f.dir, a.lockFile()))
			f.alive = nil
		}
	}()
	snap, rep, err := f.Save(false, prog)
	if err != nil {
		return rep, err
	}
	a.End = snap.ID
	return rep, f.logAct(a)
}

// EndByID closes an activity that another process began.
func (f *Folder) EndByID(id string) (*Report, error) {
	t, err := readEnd(f.tlPath())
	if err != nil {
		return nil, err
	}
	a := t.act(id)
	if a == nil {
		if t, err = readTimeline(f.tlPath()); err != nil {
			return nil, err
		}
		a = t.act(id)
	}
	if a == nil || a.End != 0 {
		return nil, nil
	}
	return f.End(a, nil)
}

func (t *timeline) act(id string) *Activity {
	for _, a := range t.Acts {
		if a.ID == short(id) {
			return a
		}
	}
	return nil
}

// HasOpen reports whether a recent activity in a folder has not ended yet.
func HasOpen(folder, id string) bool {
	h, err := Home()
	if err != nil {
		return false
	}
	t, err := readEnd(filepath.Join(h, "folders", folder, "timeline.jsonl"))
	if err != nil {
		return false
	}
	a := t.act(id)
	return a != nil && a.End == 0
}

// Saw notes that a command was still at work when a snapshot was taken. If the
// computer then loses power, what came before is known to be its work.
func (f *Folder) Saw(a *Activity, s *Snap) error {
	if s.ID <= max(a.Begin, a.Seen) {
		return nil
	}
	a.Seen = s.ID
	return f.logAct(a)
}

func (f *Folder) logAct(a *Activity) error {
	l, err := f.lock()
	if err != nil {
		return err
	}
	defer l.Close()
	return appendTimeline(f.tlPath(), tlRec{Act: a})
}

func (f *Folder) String() string { return fmt.Sprintf("%s (%s)", f.Conf.Path, f.Conf.ID) }

// Glance is a quick look at a folder's state that does not open its store.
type Glance struct {
	Last    *Snap `json:"last"`
	Used    int64 `json:"used"`
	Pending bool  `json:"pending"`
	Missing bool  `json:"missing"` // the folder is not on the disk now
	Silent  bool  `json:"silent"`  // its drive does not answer
}

func Look(id, path string) Glance {
	var g Glance
	h, err := Home()
	if err != nil {
		return g
	}
	dir := filepath.Join(h, "folders", id)
	if t, err := readEnd(filepath.Join(dir, "timeline.jsonl")); err == nil {
		g.Last = t.last()
	}
	for _, d := range []string{"packs", "objects"} {
		des, _ := os.ReadDir(filepath.Join(dir, d))
		for _, de := range des {
			if fi, err := de.Info(); err == nil && filepath.Ext(de.Name()) != cloneExt && filepath.Ext(de.Name()) != ".idx" {
				g.Used += fi.Size()
			}
		}
	}
	_, err = os.Stat(filepath.Join(dir, "undo.journal"))
	g.Pending = err == nil
	g.Missing, g.Silent = missing(path, os.Stat)
	return g
}

type looking struct {
	done chan struct{}
	gone bool
}

var looks sync.Map // path to *looking, while it goes on

// missing looks whether a folder is there. A network drive that is cut off can
// block for ever, so it gives up after a second, and does not ask again until
// the first question is answered.
func missing(path string, stat func(string) (os.FileInfo, error)) (gone, silent bool) {
	l := &looking{done: make(chan struct{})}
	if old, busy := looks.LoadOrStore(path, l); busy {
		l = old.(*looking)
	} else {
		go func() {
			_, err := stat(path)
			l.gone = errors.Is(err, os.ErrNotExist)
			looks.Delete(path)
			close(l.done)
		}()
	}
	select {
	case <-l.done:
		return l.gone, false
	case <-time.After(time.Second):
		return false, true
	}
}
