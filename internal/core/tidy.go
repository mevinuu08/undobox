package core

import (
	"os"
	"path/filepath"
	"time"
)

const safeAge = 24 * time.Hour // points newer than this are never removed to make room

// tidy forgets old points and frees their space. It must run with the folder
// lock held. Unless forced it works at most once an hour, or when space is short.
func (f *Folder) tidy(t *timeline, force bool) error {
	stamp := filepath.Join(f.dir, "tidy.stamp")
	limit := f.Conf0.CapGB << 30
	short := f.st.used > limit/10*9
	if fi, err := os.Stat(stamp); err == nil && !force {
		if age := time.Since(fi.ModTime()); age < 10*time.Minute || age < time.Hour && !short {
			return nil
		}
	} else if err != nil && !force && !short && len(t.Snaps) < 50 {
		return nil
	}
	if f.pending() != nil {
		return nil // an interrupted undo still needs its points
	}
	now := time.Now()
	// A command that was killed leaves its lock file behind.
	old, _ := filepath.Glob(filepath.Join(f.dir, "run-*.lock"))
	for _, p := range old {
		if fi, err := os.Stat(p); err != nil || now.Sub(fi.ModTime()) < time.Hour {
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
	n := len(t.Snaps)
	t.thin(now)
	t.drop(now.AddDate(0, 0, -f.Conf0.KeepDays))
	for round := 0; ; round++ {
		if len(t.Snaps) != n || round == 0 {
			if err := t.rewrite(f.tlPath()); err != nil {
				return err
			}
			live := map[Hash]bool{}
			for i := range t.Snaps {
				if err := f.st.mark(t.Snaps[i].root(), live); err != nil {
					return nil // something is damaged: delete nothing
				}
			}
			if err := f.st.sweep(live); err != nil {
				return err
			}
			if err := f.st.load(); err != nil {
				return err
			}
			n = len(t.Snaps)
		}
		if f.st.used <= limit/10*9 || round >= 8 {
			break
		}
		// Over the limit: let the oldest quarter go, but never the last day.
		cut := t.Snaps[len(t.Snaps)/4].Time
		if safe := now.Add(-safeAge); cut.After(safe) {
			cut = safe
		}
		if t.drop(cut); len(t.Snaps) == n {
			break
		}
	}
	return os.WriteFile(stamp, nil, 0o600)
}

// drop forgets points that stopped being the current state before cut. A point
// made long ago, but true until a moment ago, is the one that is needed most.
func (t *timeline) drop(cut time.Time) {
	i := 0
	for i < len(t.Snaps)-1 && t.Snaps[i+1].Time.Before(cut) {
		i++
	}
	t.Snaps = t.Snaps[i:]
	t.dropActs()
}

func (t *timeline) dropActs() {
	first := t.Snaps[0].ID
	keep := t.Acts[:0]
	for _, a := range t.Acts {
		if t.running(a) || a.Begin >= first && a.End != a.Begin || a.End > first {
			keep = append(keep, a)
		}
	}
	t.Acts = keep
}

// thin keeps one background point per ten minutes once they are an hour old.
// Points at the start or end of an activity always stay.
func (t *timeline) thin(now time.Time) {
	if len(t.Snaps) < 3 {
		return
	}
	need := map[int]bool{}
	for _, a := range t.Acts {
		need[a.Begin], need[a.End] = true, true
	}
	out := t.Snaps[:1:1]
	for i := 1; i < len(t.Snaps); i++ {
		s := t.Snaps[i]
		if i+1 < len(t.Snaps) && s.Auto && !need[s.ID] && now.Sub(s.Time) > time.Hour &&
			t.Snaps[i+1].Auto && s.Time.Unix()/600 == t.Snaps[i+1].Time.Unix()/600 {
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
	err = f.tidy(t, true)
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
	f.st.trees = map[Hash][]Entry{} // read the disk, not our memory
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
