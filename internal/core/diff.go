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
// It returns new path by old path. A file that changed later, perhaps by the
// person's own hand, is never paired with one that did not: the agent may have
// deleted one copy, and the person made another.
func renames(cs []change, later map[string]bool) map[string]string {
	type key struct {
		hash  Hash
		later bool
	}
	gone, made := map[key][]string{}, map[key][]string{}
	for _, c := range cs {
		if c.new == nil && c.old.Kind == KindFile && c.old.Size > 0 {
			k := key{c.old.Hash, later[c.path]}
			gone[k] = append(gone[k], c.path)
		}
		if c.old == nil && c.new.Kind == KindFile && c.new.Size > 0 {
			k := key{c.new.Hash, later[c.path]}
			made[k] = append(made[k], c.path)
		}
	}
	out := map[string]string{}
	for k, from := range gone {
		to := made[k]
		if len(to) == 0 {
			continue
		}
		used := make([]bool, len(to))
		// The same name in another folder fits best, then the same folder.
		for _, part := range []func(string) string{path.Base, path.Dir, func(string) string { return "" }} {
			free := map[string][]int{}
			for i, t := range to {
				if !used[i] {
					free[part(t)] = append(free[part(t)], i)
				}
			}
			for _, f := range from {
				if _, ok := out[f]; ok {
					continue
				}
				if l := free[part(f)]; len(l) > 0 {
					out[f], used[l[0]], free[part(f)] = to[l[0]], true, l[1:]
				}
			}
		}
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
	ren := renames(cs, nil)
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

// claim is an activity that was at work between two neighbouring snapshots. It
// is unsure if its end was never seen.
type claim struct {
	act    *Activity
	unsure bool
}

// known is true if this was not the person's own work.
func (c claim) known() bool { return c.act != nil && !c.unsure }

// lost is how long after its start a tool call whose end was never seen may
// still be blamed for a change. Such a call was mostly refused by the person,
// and what comes hours later is not its work.
const lost = 15 * time.Minute

// owners says who was at work after each snapshot, up to the next one.
func (t *timeline) owners() []claim {
	out := make([]claim, len(t.Snaps))
	at := func(id int) int { return sort.Search(len(t.Snaps), func(i int) bool { return t.Snaps[i].ID >= id }) }
	last := len(t.Snaps) - 1
	take := func(from, to int, x *Activity, unsure bool) {
		for i := from; i < to; i++ {
			// Who was seen to finish counts more than who was not, and a tool
			// call says more than the command it ran under.
			c := &out[i]
			if c.act == nil || c.unsure && !unsure || c.unsure == unsure && c.act.Kind == "run" && x.Kind != "run" {
				*c = claim{x, unsure}
			}
		}
	}
	for _, x := range t.Acts {
		from := at(x.Begin)
		switch {
		case x.End != 0:
			take(from, at(x.End+1)-1, x, false)
		case t.running(x):
			take(from, last, x, false)
		default:
			if x.Seen > x.Begin {
				seen := at(x.Seen+1) - 1
				take(from, seen, x, false)
				from = seen
			} else if from <= last && t.Snaps[from].ID != x.Begin {
				continue
			}
			if from < last && (x.Kind == "run" || t.Snaps[from+1].Time.Sub(x.Time) < lost) {
				take(from, from+1, x, true)
			}
		}
	}
	return out
}

const burst = 60 * time.Second

func (t *timeline) rows() []Row {
	var rows []Row
	own := t.owners()
	for i := 0; i+1 < len(t.Snaps); i++ {
		a, b := &t.Snaps[i], &t.Snaps[i+1]
		if a.Root == b.Root && a.Mode == b.Mode {
			continue
		}
		r := Row{From: a.ID, To: b.ID, Time: b.Time, Until: b.Time, Kind: "unknown", group: "?"}
		if act, unsure := own[i].act, own[i].unsure; act != nil {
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
