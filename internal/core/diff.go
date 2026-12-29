package core

import (
	"path"
	"sort"
	"time"
)

type change struct {
	path     string
	old, new *Entry // nil means it did not exist
}

// diff lists everything that differs between two folder listings. Unchanged
// subfolders have equal hashes and are skipped without being read.
func (s *store) diff(a, b Hash, prefix string, out *[]change) error {
	if len(*out) > maxEntries {
		return errCorrupt
	}
	if a == b {
		return nil
	}
	var x, y []Entry
	var err error
	if a != (Hash{}) {
		if x, err = s.tree(a); err != nil {
			return err
		}
	}
	if b != (Hash{}) {
		if y, err = s.tree(b); err != nil {
			return err
		}
	}
	for len(x) > 0 || len(y) > 0 {
		var o, n *Entry
		if len(y) == 0 || len(x) > 0 && x[0].Name <= y[0].Name {
			o = &x[0]
		}
		if len(x) == 0 || len(y) > 0 && y[0].Name <= x[0].Name {
			n = &y[0]
		}
		if o != nil {
			x = x[1:]
		}
		if n != nil {
			y = y[1:]
		}
		p := prefix
		if o != nil {
			p += o.Name
		} else {
			p += n.Name
		}
		if o == nil || n == nil || !sameThing(o, n) {
			*out = append(*out, change{p, o, n})
		}
		var ho, hn Hash
		if o != nil && o.Kind == KindDir {
			ho = o.Hash
		}
		if n != nil && n.Kind == KindDir {
			hn = n.Hash
		}
		// What is inside an unreadable folder is unknown, not deleted.
		if o != nil && o.Kind == KindUnsaved && o.Was == 'd' || n != nil && n.Kind == KindUnsaved && n.Was == 'd' {
			continue
		}
		if err := s.diff(ho, hn, p+"/", out); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) changes(a, b *Snap) ([]change, error) {
	var out []change
	err := s.diff(a.root(), b.root(), "", &out)
	return out, err
}

// maxEntries stops a damaged list that would unfold without end.
const maxEntries = 20_000_000

func (s *store) flatten(h Hash, prefix string, m map[string]*Entry) error {
	return s.walk(h, prefix, func(p string, e *Entry) { m[p] = e })
}

// walk visits everything in a saved folder.
func (s *store) walk(h Hash, prefix string, fn func(p string, e *Entry)) error {
	left := maxEntries
	var dir func(h Hash, prefix string) error
	dir = func(h Hash, prefix string) error {
		es, err := s.tree(h)
		if err != nil {
			return err
		}
		if left -= len(es); left < 0 {
			return errCorrupt
		}
		for i := range es {
			e := &es[i]
			fn(prefix+e.Name, e)
			if e.Kind == KindDir {
				if err := dir(e.Hash, prefix+e.Name+"/"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return dir(h, prefix)
}

// renames pairs a file that vanished with a new one that has the same content.
// It returns new path by old path.
func renames(cs []change) map[string]string {
	gone, made := map[Hash][]string{}, map[Hash][]string{}
	for _, c := range cs {
		if c.new == nil && c.old.Kind == KindFile && c.old.Size > 0 {
			gone[c.old.Hash] = append(gone[c.old.Hash], c.path)
		}
		if c.old == nil && c.new.Kind == KindFile && c.new.Size > 0 {
			made[c.new.Hash] = append(made[c.new.Hash], c.path)
		}
	}
	out := map[string]string{}
	for h, from := range gone {
		to := made[h]
		used := make([]bool, len(to))
		pair := func(match func(a, b string) bool) {
			for _, f := range from {
				if _, ok := out[f]; ok {
					continue
				}
				for i, t := range to {
					if !used[i] && match(f, t) {
						used[i], out[f] = true, t
						break
					}
				}
			}
		}
		pair(func(a, b string) bool { return path.Base(a) == path.Base(b) })
		pair(func(a, b string) bool { return path.Dir(a) == path.Dir(b) })
		pair(func(a, b string) bool { return true })
	}
	return out
}

type Counts struct {
	Added   int `json:"added"`
	Changed int `json:"changed"`
	Deleted int `json:"deleted"`
	Renamed int `json:"renamed"`
	Folders int `json:"folders"` // folders added, deleted or with new permissions
	Unsaved int `json:"unsaved"` // changes with no saved copy
}

func (c Counts) None() bool { return c == Counts{} }

func count(cs []change) (n Counts) {
	ren := renames(cs)
	n.Renamed = len(ren)
	n.Added, n.Deleted = -len(ren), -len(ren)
	for _, c := range cs {
		switch {
		case c.old != nil && c.old.Kind == KindUnsaved || c.new != nil && c.new.Kind == KindUnsaved:
			n.Unsaved++
		case c.new != nil && c.new.Kind == KindDir && (c.old == nil || c.old.Kind == KindDir), c.new == nil && c.old.Kind == KindDir:
			n.Folders++
		case c.old == nil:
			n.Added++
		case c.new == nil:
			n.Deleted++
		default:
			n.Changed++
		}
	}
	return n
}

// Row is one line of the timeline: a stretch of time with changes that all
// came from the same place, as far as UndoBox can tell.
type Row struct {
	From    int       `json:"from"` // the snapshot from just before; going back means going here
	To      int       `json:"to"`
	Time    time.Time `json:"time"`
	Until   time.Time `json:"until"`
	Kind    string    `json:"kind"` // run, tool, undo or unknown
	Agent   string    `json:"agent"`
	Cmds    []string  `json:"cmds"`
	Running bool      `json:"running"`
	Unsure  bool      `json:"unsure"` // the end of the activity was not seen
	Counts  Counts    `json:"counts"`
	Self    string    `json:"self,omitempty"` // what happened to the protected folder itself
	group   string
}

// owner says which activity was at work between two neighbouring snapshots.
func (t *timeline) owner(i int) (act *Activity, unsure bool) {
	a, b := t.Snaps[i].ID, t.Snaps[i+1].ID
	for _, x := range t.Acts {
		if x.Begin > a {
			continue
		}
		ok, un := x.End >= b, false
		if x.End == 0 {
			ok = t.running(x)
			if !ok && x.Begin == a {
				ok, un = true, true
			}
		}
		// A tool call says more than the command it ran under.
		if ok && (act == nil || act.Kind == "run" && x.Kind != "run") {
			act, unsure = x, un
		}
	}
	return act, unsure
}

const burst = 60 * time.Second

func (t *timeline) rows() []Row {
	var rows []Row
	for i := 0; i+1 < len(t.Snaps); i++ {
		a, b := &t.Snaps[i], &t.Snaps[i+1]
		if a.Root == b.Root && a.Mode == b.Mode {
			continue
		}
		r := Row{From: a.ID, To: b.ID, Time: b.Time, Until: b.Time, Kind: "unknown", group: "?"}
		act, unsure := t.owner(i)
		if act != nil {
			r.Kind, r.Agent, r.Unsure, r.group = act.Kind, act.Agent, unsure, act.ID
			r.Running = t.running(act)
			if act.Group != "" {
				r.group = act.Group
			}
			if act.Cmd != "" {
				r.Cmds = []string{act.Cmd}
			}
			if act.Time.After(a.Time) && act.Time.Before(b.Time) {
				r.Time = act.Time
			}
		}
		if n := len(rows); n > 0 {
			p := &rows[n-1]
			if p.group == r.group && (p.To == r.From || t.quiet(p.To, r.From)) && (r.Kind == "tool" || r.Time.Sub(p.Until) <= burst) {
				p.To, p.Until, p.Unsure, p.Running = r.To, r.Until, p.Unsure || r.Unsure, r.Running
				if len(r.Cmds) > 0 && (len(p.Cmds) == 0 || p.Cmds[len(p.Cmds)-1] != r.Cmds[0]) {
					p.Cmds = append(p.Cmds, r.Cmds[0])
				}
				continue
			}
		}
		rows = append(rows, r)
	}
	return rows
}

// quiet reports whether nothing changed between two snapshots.
func (t *timeline) quiet(from, to int) bool {
	a, b := t.index(from), t.index(to)
	for i := a; i < b; i++ {
		if t.Snaps[i].Root != t.Snaps[i+1].Root {
			return false
		}
	}
	return a >= 0
}

// History is what the timeline shows, newest first.
type History struct {
	Rows     []Row     `json:"rows"`
	More     bool      `json:"more"`
	First    *Snap     `json:"first"`
	Last     *Snap     `json:"last"`
	Used     int64     `json:"used"`
	Pending  bool      `json:"pending"` // an undo was interrupted
	Checked  time.Time `json:"checked"`
	Problems int       `json:"problems"`
}

func (f *Folder) History(limit int) (*History, error) {
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return nil, err
	}
	h := &History{Rows: []Row{}, Last: t.last(), Used: f.st.used, Pending: f.pending() != nil}
	if h.Last != nil {
		h.First, h.Problems = &t.Snaps[0], h.Last.Unsaved
	}
	rows := t.rows()
	for i := len(rows) - 1; i >= 0; i-- {
		if len(h.Rows) == limit {
			h.More = true
			break
		}
		r := rows[i]
		a, b := &t.Snaps[t.index(r.From)], &t.Snaps[t.index(r.To)]
		cs, err := f.st.changes(a, b)
		if err != nil {
			r.Self = "the saved list of files is damaged"
			h.Rows = append(h.Rows, r)
			continue
		}
		switch {
		case b.Gone && !a.Gone:
			r.Self = "the whole folder was deleted"
		case a.Gone && !b.Gone:
			r.Self = "the folder is back"
		case a.Mode != b.Mode:
			r.Self = "the folder's own permissions changed"
		}
		if r.Counts = count(cs); r.Counts.None() && r.Self == "" {
			continue
		}
		h.Rows = append(h.Rows, r)
	}
	return h, nil
}

// UnsavedNow lists what the latest snapshot could not save, with the reasons.
func (f *Folder) UnsavedNow() ([]Unsaved, error) {
	t, err := readTimeline(f.tlPath())
	if err != nil || t.last() == nil {
		return nil, err
	}
	out := []Unsaved{}
	if t.last().Unsaved == 0 {
		return out, nil
	}
	err = f.st.walk(t.last().root(), "", func(p string, e *Entry) {
		if e.Kind == KindUnsaved {
			out = append(out, Unsaved{Path: Show(p), Reason: e.Note, Size: e.Size, Dir: e.Was == 'd'})
		}
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
