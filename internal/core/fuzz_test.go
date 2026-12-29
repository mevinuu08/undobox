package core

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"testing"
)

// Whatever is in a damaged store file, reading it must end in an error, never
// in a crash.

func FuzzDecodeTree(f *testing.F) {
	f.Add(encodeTree([]Entry{{Name: "a", Kind: KindFile, Mode: 0o644, Size: 3}, {Name: "d", Kind: KindDir},
		{Name: "l", Kind: KindLink, Link: "../x"}, {Name: "x", Kind: KindUnsaved, Was: 'f', Note: noteBig}}))
	f.Add([]byte{1, 'f', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		es, err := decodeTree(b)
		if err != nil {
			return
		}
		again, err := decodeTree(encodeTree(es))
		if err != nil || !reflect.DeepEqual(es, again) {
			t.Errorf("%+v became %+v, %v", es, again, err)
		}
	})
}

func FuzzPack(f *testing.F) {
	s := fuzzStore(f)
	s.begin(1 << 30)
	s.put([]byte("hello"), true)
	s.put(make([]byte, 5000), true)
	if err := s.commit(); err != nil {
		f.Fatal(err)
	}
	good, err := os.ReadFile(s.packPath(s.packs[0]))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	f.Add(good[:len(good)-3])
	f.Fuzz(func(t *testing.T, b []byte) {
		s := fuzzStore(t)
		defer s.close()
		if err := os.WriteFile(s.packPath("x"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.load(); err != nil {
			t.Fatal(err)
		}
		for h := range s.idx {
			s.verify(h)
			s.tree(h)
		}
	})
}

func fuzzStore(t testing.TB) *store {
	s, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func FuzzTimeline(f *testing.F) {
	f.Add([]byte(`{"snap":{"id":1,"root":"00"}}` + "\n" + `{"act":{"id":"a","kind":"run","begin":1,"end":2}}` + "\n" + `{"snap":{"id":2}}`))
	f.Add([]byte(`{"snap":{"id":-5}}` + "\n" + `{"act":{"id":"../../x","pid":1,"begin":9}}` + "\n" + `{"next":-1}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		p := filepath.Join(t.TempDir(), "timeline.jsonl")
		os.WriteFile(p, b, 0o600)
		tl, err := readTimeline(p)
		if err != nil || len(tl.Snaps) == 0 {
			return
		}
		tl.rows()
		tl.thin(tl.Snaps[len(tl.Snaps)-1].Time, func(a, b *Snap) bool { return a.ID%2 == 0 })
		tl.drop(tl.Snaps[len(tl.Snaps)-1].Time)
	})
}

// scramble makes one random change, of any kind.
func scramble(t *testing.T, r *rand.Rand, dir string) {
	name := func() string {
		p := dir
		for range 1 + r.Intn(3) {
			p = filepath.Join(p, string(rune('a'+r.Intn(4))))
		}
		return p
	}
	p := name()
	switch r.Intn(9) {
	case 0, 1, 2:
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(fmt.Sprint(r.Intn(50))), 0o644)
	case 3:
		os.RemoveAll(p)
	case 4:
		os.Rename(p, name())
	case 5:
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && runtime.GOOS != "windows" {
			os.Chmod(p, []os.FileMode{0o600, 0o644, 0o755, 0o444}[r.Intn(4)])
		}
	case 6:
		os.MkdirAll(p, 0o755)
	case 7:
		if runtime.GOOS != "windows" {
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Symlink([]string{"a", "../b", "/nowhere", "."}[r.Intn(4)], p)
		}
	case 8: // a file becomes a folder, or the other way round
		if fi, err := os.Lstat(p); err == nil {
			os.RemoveAll(p)
			if fi.IsDir() {
				os.WriteFile(p, []byte("was a folder"), 0o644)
			} else {
				os.MkdirAll(filepath.Join(p, "inside"), 0o755)
			}
		}
	}
}

func look(t *testing.T, dir string) map[string]string {
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		v := fi.Mode().String()
		if d.Type()&os.ModeSymlink != 0 {
			l, _ := os.Readlink(p)
			v = "link " + l
		} else if !d.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			v += " " + string(b)
		}
		m[p] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Any saved point must come back exactly, from any later state.
// UNDOBOX_ROUNDS=n plays n histories instead of a few.
func TestRandomHistories(t *testing.T) {
	rounds, _ := strconv.Atoi(os.Getenv("UNDOBOX_ROUNDS"))
	for seed := range max(rounds, 25) {
		if !t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewSource(int64(seed)))
			f, dir := testFolder(t)
			want := map[int]map[string]string{}
			var ids []int
			for range 6 {
				for range 1 + r.Intn(12) {
					scramble(t, r, dir)
				}
				s, _, err := f.Save(false, nil)
				if err != nil {
					t.Fatal(err)
				}
				if want[s.ID] == nil {
					ids = append(ids, s.ID)
				}
				want[s.ID] = look(t, dir)
			}
			for range 4 {
				for range r.Intn(5) {
					scramble(t, r, dir)
				}
				id := ids[r.Intn(len(ids))]
				p, err := f.Preview(id, nil)
				if err != nil {
					t.Fatal(err)
				}
				all := make([]int, len(p.Items))
				for i := range all {
					all[i] = i
				}
				res, err := f.Undo(p, all, nil)
				if err != nil || len(res.Failed)+len(res.Kept) > 0 {
					t.Fatalf("%+v %v", res, err)
				}
				if got := look(t, dir); !reflect.DeepEqual(got, want[id]) {
					t.Fatalf("point %d came back as\n%v\nwant\n%v", id, got, want[id])
				}
			}
			if _, bad, err := f.Check(); err != nil || len(bad) > 0 {
				t.Fatal(bad, err)
			}
		}) {
			return
		}
	}
}
