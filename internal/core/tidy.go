package core

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const safeAge = 24 * time.Hour // points newer than this are never removed to make room

// tidy forgets old points and frees their space. It must run with the folder
// lock held. Unless forced it works at most once an hour, or every ten minutes
// when space is short. refused holds the sizes of files that did not fit.
func (f *Folder) tidy(force bool, refused []int64) (freed bool, err error) {
	stamp := filepath.Join(f.dir, "tidy.stamp")
	limit, before := f.Conf0.CapGB<<30, f.st.used
	short := before > limit/10*9 || len(refused) > 0
	today := time.Now()
	now := today
	fi, stampErr := os.Stat(stamp)
	if stampErr == nil && !force {
		// A stamp from the future was made while the clock was wrong.
		if age := now.Sub(fi.ModTime()); age >= 0 && (age < 10*time.Minute || age < time.Hour && !short) {
			return false, nil
		}
		// Let history age by one day at most each time, so that a clock that
		// is wrong for a moment cannot throw all of it away.
		if day := fi.ModTime().Add(24 * time.Hour); day.Before(now) {
			now = day
		}
	}
	if f.pending() != nil {
		return false, nil // an interrupted undo still needs its points
	}
	t, err := readTimeline(f.tlPath())
	if err != nil || t.last() == nil || stampErr != nil && !force && !short && len(t.Snaps) < 50 {
		return false, err
	}
	defer func() {
		e := os.WriteFile(stamp, nil, 0o600)
		if e == nil {
			e = os.Chtimes(stamp, today, today)
		}
		if err == nil {
			err = e
		}
	}()
	// A command that was killed leaves its lock file behind.
	old, _ := filepath.Glob(filepath.Join(f.dir, "run-*.lock"))
	for _, p := range old {
		if fi, err := os.Stat(p); err != nil || today.Sub(fi.ModTime()) < time.Hour {
			continue
		}
		if l, err := os.OpenFile(p, os.O_RDWR, 0); err == nil {
			free, err := tryLock(l)
			l.Close()
			if err == nil && free {
				os.Remove(p)
			}
		}
	}
	safe := now.Add(-safeAge)
	n, goal := len(t.Snaps), limit/10*9
	t.thin(now, f.loses)
	t.drop(now.AddDate(0, 0, -f.Conf0.KeepDays))
	for round := 0; ; round++ {
		if len(t.Snaps) != n || round == 0 {
			if err := t.rewrite(f.tlPath()); err != nil {
				return false, err
			}
			live := map[Hash]bool{}
			for i := range t.Snaps {
				if err := f.st.mark(t.Snaps[i].root(), live); err != nil {
					return false, nil // something is damaged: delete nothing
				}
			}
			if err := f.st.sweep(live); err != nil {
				return false, err
			}
			if err := f.st.load(); err != nil {
				return false, err
			}
			n = len(t.Snaps)
		}
		if round == 0 && len(refused) > 0 {
			goal = min(goal, f.goalFor(t, safe, limit, refused))
		}
		if f.st.used <= goal || round >= 8 {
			break
		}
		// Over the limit: let the oldest quarter go, but never the last day.
		cut := t.Snaps[min(len(t.Snaps)/4+1, len(t.Snaps)-1)].Time.Add(1)
		if cut.After(safe) {
			cut = safe
		}
		if t.drop(cut); len(t.Snaps) == n {
			break
		}
	}
	return f.st.used < before, nil
}

// goalFor says how small the store must become for refused files to fit. Files
// that would not fit even without all old points are not worth losing those.
func (f *Folder) goalFor(t *timeline, safe time.Time, limit int64, refused []int64) int64 {
	if free, total, err := freeSpace(f.dir); err == nil {
		limit = min(limit, f.st.used+free-diskReserve(total))
	}
	live := map[Hash]bool{}
	for _, s := range t.Snaps[t.expired(safe):] {
		if f.st.mark(s.root(), live) != nil {
			return limit
		}
	}
	least, need := f.st.size(live), int64(0)
	slices.Sort(refused)
	for _, size := range refused {
		if least+need+size > limit {
			break
		}
		need += size
	}
	if need == 0 {
		return math.MaxInt64
	}
	return limit - need
}

// diskReserve is what UndoBox always leaves free: 2 GB, or a twentieth of a
// small disk.
func diskReserve(total int64) int64 { return min(2<<30, total/20) }

// loses reports whether going from a to b lost a file, or most of one. Then a
// is the last point that has it.
func (f *Folder) loses(a, b *Snap) bool {
	cs, err := f.st.changes(a, b)
	for _, c := range cs {
		if c.old != nil && c.old.Kind == KindFile && c.old.Size > 0 &&
			(c.new == nil || c.new.Kind != KindFile || c.new.Size < c.old.Size/2) {
			return true
		}
	}
	return err != nil
}

// expired counts the points that stopped being the current state before cut. A
// point made long ago, but true until a moment ago, is the one that is needed
// most. Points made while the clock was wrong say nothing about their age.
func (t *timeline) expired(cut time.Time) (n int) {
	now, high := time.Now(), time.Time{}
	for i := range t.Snaps {
		at := t.Snaps[i].Time
		if at.After(now) || at.Before(high) {
			continue
		}
		if i > 0 && !at.Before(cut) {
			break
		}
		n, high = i, at
	}
	return n
}

func (t *timeline) drop(cut time.Time) {
	t.Snaps = t.Snaps[t.expired(cut):]
	t.dropActs()
}

func (t *timeline) dropActs() {
	first := t.Snaps[0].ID
	keep := t.Acts[:0]
	for _, a := range t.Acts {
		if t.running(a) || a.Begin >= first && a.End != a.Begin || max(a.End, a.Seen) > first {
			keep = append(keep, a)
		}
	}
	t.Acts = keep
}

// thin keeps one background point per ten minutes once they are an hour old.
// Points at the start or end of an activity always stay, and so does the last
// one before something was lost.
func (t *timeline) thin(now time.Time, loses func(a, b *Snap) bool) {
	if len(t.Snaps) < 3 {
		return
	}
	need := map[int]bool{}
	for _, a := range t.Acts {
		need[a.Begin], need[a.End], need[a.Seen] = true, true, true
	}
	out := t.Snaps[:1:1]
	for i := 1; i < len(t.Snaps); i++ {
		s := t.Snaps[i]
		if i+1 < len(t.Snaps) && s.Auto && !need[s.ID] && now.Sub(s.Time) > time.Hour &&
			t.Snaps[i+1].Auto && s.Time.Unix()/600 == t.Snaps[i+1].Time.Unix()/600 && !loses(&s, &t.Snaps[i+1]) {
			continue
		}
		out = append(out, s)
	}
	t.Snaps = out
	t.dropActs()
}

// Clean tidies now.
func (f *Folder) Clean() (freed int64, err error) {
	l, err := f.lock()
	if err != nil {
		return 0, err
	}
	defer l.Close()
	t, err := readTimeline(f.tlPath())
	if err != nil || t.last() == nil {
		return 0, err
	}
	if err := f.st.load(); err != nil {
		return 0, err
	}
	used := f.st.used
	if err := f.st.begin(1 << 62); err != nil {
		return 0, err
	}
	defer f.st.guard(true)
	_, err = f.tidy(true, nil)
	return used - f.st.used, err
}

// Check reads every saved copy again and compares it with its hash. Damaged
// copies are set aside, so the next save stores those files again if it can.
// That save also reads every file in the folder again, even those that look
// unchanged: a program can alter a file without the system noting the time.
func (f *Folder) Check() (objects int, bad []string, err error) {
	l, err := f.lock()
	if err != nil {
		return 0, nil, err
	}
	defer l.Close()
	if err := f.st.load(); err != nil {
		return 0, nil, err
	}
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return 0, nil, err
	}
	f.st.trees, f.st.treeSize = map[Hash][]Entry{}, 0 // read the disk, not our memory
	names := map[Hash]string{}
	var damaged []Hash
	fine := map[Hash]bool{} // listings seen so far; most points share most of them
	var visit func(h Hash, prefix string) bool
	visit = func(h Hash, prefix string) bool {
		if ok, seen := fine[h]; seen {
			return ok
		}
		es, err := f.st.tree(h)
		if err != nil {
			damaged = append(damaged, h)
		}
		ok := err == nil
		for i := range es {
			switch e := &es[i]; e.Kind {
			case KindFile:
				if _, seen := names[e.Hash]; !seen {
					names[e.Hash] = prefix + e.Name
				}
			case KindDir:
				ok = visit(e.Hash, prefix+e.Name+"/") && ok
			}
		}
		fine[h] = ok
		return ok
	}
	for i := range t.Snaps {
		if !visit(t.Snaps[i].root(), "") {
			bad = append(bad, "the file list of saved point "+t.Snaps[i].Time.Format(time.DateTime))
		}
	}
	for h, p := range names {
		if err := f.st.verify(h); err != nil {
			bad = append(bad, Show(p))
			damaged = append(damaged, h)
		}
	}
	os.Remove(f.cachePath())
	f.cache, f.cacheSeen = nil, nil
	return len(names), bad, f.st.setAside(damaged)
}
