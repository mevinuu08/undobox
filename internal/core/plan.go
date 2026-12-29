package core

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What undo would do to one item.
const (
	DoRestore = "restore" // it was deleted: bring it back
	DoRevert  = "revert"  // it was changed: put the old version back
	DoRemove  = "remove"  // it is new: take it away
	DoRename  = "rename"  // it was renamed or moved: give it its old name
	DoMode    = "mode"    // only its permissions changed
	DoUnlock  = "unlock"  // it was made unreadable: make it readable, then look inside
)

type Item struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`           // safe to show
	From    string `json:"from,omitempty"` // for a rename: its name now
	Do      string `json:"do"`
	Dir     bool   `json:"dir,omitempty"`
	Size    int64  `json:"size,omitempty"`
	On      bool   `json:"on"`                // chosen unless the person says otherwise
	Later   bool   `json:"later,omitempty"`   // changed again by something UndoBox did not see
	Blocked string `json:"blocked,omitempty"` // why it cannot be undone

	path, from string
}

type Plan struct {
	Target  Snap   `json:"target"`
	Now     Snap   `json:"now"`
	Items   []Item `json:"items"`
	Running string `json:"running,omitempty"` // an agent that is still at work
	Unsure  bool   `json:"unsure,omitempty"`
}

// Show makes any file name safe to print: no control characters, no
// characters that reorder text, no broken encoding.
func Show(p string) string {
	if utf8.ValidString(p) && strings.IndexFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
		return p
	}
	return strconv.QuoteToGraphic(p)
}

var ErrPending = errors.New("an earlier undo was interrupted; finish it or cancel it first")

// Preview saves the folder as it is now and works out what going back to
// snapshot `target` would do. Nothing in the folder changes.
func (f *Folder) Preview(target int, prog Progress) (*Plan, error) {
	l, err := f.lock()
	if err != nil {
		return nil, err
	}
	defer l.Close()
	if f.pending() != nil {
		return nil, ErrPending
	}
	f.openRoot()
	f.keep = true
	defer func() { f.keep = false }()
	now, _, err := f.save(false, prog)
	if err != nil {
		return nil, err
	}
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return nil, err
	}
	ti := t.index(target)
	if ti < 0 {
		return nil, fmt.Errorf("there is no saved point %d; it may have been cleaned up", target)
	}
	p := &Plan{Target: t.Snaps[ti], Now: *now, Items: []Item{}}

	// The row that starts here is what the person asked to undo. After it,
	// anything not done by a known activity may be the person's own work.
	rowEnd := ti
	for _, r := range t.rows() {
		if r.From == target {
			rowEnd = t.index(r.To)
			p.Unsure = r.Unsure
		}
	}
	later, unknown := map[string]bool{}, false
	for i := rowEnd; i+1 < len(t.Snaps); i++ {
		if act, unsure := t.owner(i); act != nil && !unsure {
			continue
		}
		cs, err := f.st.changes(&t.Snaps[i], &t.Snaps[i+1])
		if err != nil {
			unknown = true // a damaged list: anything may have changed here
			continue
		}
		for _, c := range cs {
			later[c.path] = true
		}
	}
	for _, a := range t.Acts {
		if a.Kind == "run" && t.running(a) {
			p.Running = a.Agent
		}
	}
	cs, err := f.st.changes(&p.Target, now)
	if err != nil {
		return nil, err
	}
	if p.Target.Mode != now.Mode && !p.Target.Gone && !now.Gone {
		p.Items = append(p.Items, Item{Name: "(the folder itself)", Do: DoMode, Dir: true, On: true, path: "."})
	}
	p.Items = append(p.Items, items(cs, later)...)
	for i := range p.Items {
		it := &p.Items[i]
		it.ID = i
		if unknown {
			it.Later, it.On = true, false
		}
	}
	return p, nil
}

func items(cs []change, later map[string]bool) []Item {
	ren := renames(cs)
	moved := map[string]bool{}
	for _, to := range ren {
		moved[to] = true
	}
	var out []Item
	for _, c := range cs {
		if moved[c.path] {
			continue // shown under its old name
		}
		it := Item{Name: Show(c.path), path: c.path, Later: later[c.path]}
		it.Dir = isDirLike(c.old) || c.old == nil && isDirLike(c.new)
		if c.old != nil {
			it.Size = c.old.Size
		} else {
			it.Size = c.new.Size
		}
		to, isRen := ren[c.path]
		switch {
		case c.old != nil && c.old.Kind == KindUnsaved:
			it.Do, it.Blocked = DoRestore, "no saved copy: "+c.old.Note
			if c.new != nil {
				it.Do = DoRevert
			}
		case c.new != nil && c.new.locked() && c.old != nil:
			it.Do = DoUnlock
		case c.new != nil && c.new.Kind == KindUnsaved:
			it.Do, it.Blocked = DoRevert, "left alone, because it could not be saved first: "+c.new.Note
			if c.old == nil {
				it.Do = DoRemove
			}
		case isRen:
			it.Do, it.From, it.from = DoRename, Show(to), to
			it.Later = it.Later || later[to]
		case c.new == nil:
			it.Do = DoRestore
		case c.old == nil:
			it.Do = DoRemove
		case c.old.Kind == c.new.Kind && (c.old.Kind == KindDir || c.old.Kind == KindFile && c.old.Hash == c.new.Hash):
			it.Do = DoMode
		default:
			it.Do = DoRevert
		}
		it.On = !it.Later && it.Blocked == ""
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// Pick returns the ids of the items at or under the given paths.
func (p *Plan) Pick(paths []string) (ids []int, missing []string) {
	seen := map[int]bool{}
	for _, want := range paths {
		found := false
		for _, it := range p.Items {
			for _, have := range []string{it.path, it.from} {
				if have != "" && (have == want || strings.HasPrefix(have, want+"/") || want == ".") {
					found = true
					if !seen[it.ID] {
						seen[it.ID] = true
						ids = append(ids, it.ID)
					}
				}
			}
		}
		if !found {
			missing = append(missing, want)
		}
	}
	// A file can only come back if its folder can. Include what an agent put in
	// the folder's place, but never something that may be the person's own.
	for _, it := range p.Items {
		if seen[it.ID] || it.Later || it.Blocked != "" {
			continue
		}
		for _, id := range ids {
			if p.Items[id].Do != DoRemove && strings.HasPrefix(p.Items[id].path, it.path+"/") {
				seen[it.ID] = true
				ids = append(ids, it.ID)
				break
			}
		}
	}
	return ids, missing
}

// openRoot lets the owner back into a folder whose own permissions were
// removed. Without that, nothing inside could even be looked at.
func (f *Folder) openRoot() {
	fi, err := os.Lstat(f.Conf.Path)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o500 == 0o500 {
		return
	}
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return
	}
	for i := len(t.Snaps) - 1; i >= 0; i-- {
		if m := t.Snaps[i].Mode; m&0o500 == 0o500 {
			chmodFolder(f.Conf.Path, fileMode(m))
			return
		}
	}
}

// Look saves the folder as it is now, before the person decides what to undo.
func (f *Folder) Look(prog Progress) (*Snap, *Report, error) {
	l, err := f.lock()
	if err != nil {
		return nil, nil, err
	}
	defer l.Close()
	f.openRoot()
	f.keep = true
	defer func() { f.keep = false }()
	return f.save(false, prog)
}

// Details lists what happened between two saved points.
func (f *Folder) Details(from, to int) ([]Item, error) {
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return nil, err
	}
	a, b := t.index(from), t.index(to)
	if a < 0 || b < 0 {
		return nil, errors.New("those saved points are gone")
	}
	cs, err := f.st.changes(&t.Snaps[a], &t.Snaps[b])
	if err != nil {
		return nil, err
	}
	its := items(cs, nil)
	for i := range its {
		its[i].ID = i
	}
	return its, nil
}
