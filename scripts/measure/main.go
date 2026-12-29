// Command measure times UndoBox on a large generated folder: save, find
// changes, lose everything to `rm -rf`, and restore. Everything happens in a
// new temporary folder, which is deleted at the end.
//
//	go run ./scripts/measure [-n 48000] [-rounds 3]
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	n := flag.Int("n", 48000, "number of files")
	rounds := flag.Int("rounds", 3, "repeat and report the middle value")
	flag.Parse()
	base, err := os.MkdirTemp("", "undobox-measure-")
	check(err)
	defer func() {
		filepath.WalkDir(base, func(p string, d fs.DirEntry, _ error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
		os.RemoveAll(base)
	}()
	bin := filepath.Join(base, "undobox")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.Command("go", "build", "-o", bin, "./cmd/undobox").CombinedOutput()
	if err != nil {
		panic(string(out))
	}
	dir := filepath.Join(base, "project")
	total := generate(dir, *n)
	want := hashes(dir)
	fmt.Printf("%d files, %.0f MB, %d CPUs, %s/%s\n", *n, mb(total), runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)

	times := map[string][]float64{}
	var used int64
	for r := range *rounds {
		home := filepath.Join(base, fmt.Sprint("home", r))
		run := func(what string, args ...string) {
			c := exec.Command(bin, args...)
			c.Dir, c.Env = base, append(os.Environ(), "UNDOBOX_HOME="+home)
			t := time.Now()
			out, err := c.CombinedOutput()
			times[what] = append(times[what], time.Since(t).Seconds())
			fmt.Fprintf(os.Stderr, "  %s: %.2f s\n", what, time.Since(t).Seconds())
			if err != nil {
				panic(string(out))
			}
		}
		for _, mode := range []string{"files not in memory", "files in memory"} {
			if mode == "files not in memory" && !evict(dir) {
				continue
			}
			if r > 0 || mode == "files in memory" {
				os.Setenv("UNDOBOX_HOME", home)
				exec.Command(bin, "forget", "--yes", dir).Run()
			}
			run("first save, "+mode, "protect", "--no-background", dir)
		}
		used = size(home)
		time.Sleep(2500 * time.Millisecond) // files younger than two seconds are read twice
		run("save with nothing changed (settling)", "save", dir)
		run("save with nothing changed", "save", dir)
		check(os.WriteFile(filepath.Join(dir, "one.txt"), []byte(fmt.Sprint(r)), 0o644))
		run("save after one new file", "save", dir)
		check(os.Remove(filepath.Join(dir, "one.txt")))
		check(os.RemoveAll(dir))
		run("undo after everything was deleted", "undo", "1", "--all", "--yes", "--folder", dir)
		if got := hashes(dir); !same(got, want) {
			panic("the restored folder differs")
		}
		if r == 0 {
			t := time.Now()
			check(exec.Command("cp", "-a", dir, dir+"-cp").Run())
			times["for comparison: cp -a"] = []float64{time.Since(t).Seconds()}
			os.RemoveAll(dir + "-cp")
		}
	}
	for _, k := range []string{"first save, files not in memory", "first save, files in memory", "save with nothing changed", "save after one new file", "undo after everything was deleted", "for comparison: cp -a"} {
		if v := times[k]; len(v) > 0 {
			slices.Sort(v)
			fmt.Printf("%-36s %6.2f s   (%.2f to %.2f)\n", k, v[len(v)/2], v[0], v[len(v)-1])
		}
	}
	fmt.Printf("%-36s %6.0f MB  (%.0f%% of the folder)\n", "space for the saved copy", mb(used), 100*float64(used)/float64(total))
	fmt.Println("restored files, permissions and contents matched every time")
}

func mb(n int64) float64 { return float64(n) / (1 << 20) }

// generate makes files like those in a real project: mostly small, a few big,
// some text that compresses, some data that does not, and some duplicates.
func generate(dir string, n int) (total int64) {
	rnd := rand.New(rand.NewSource(48000))
	words := strings.Fields("func return import const value table index error string while below garden photo river the of and to in is for that { } ( ) = ; 0 1")
	for i := range n {
		d := filepath.Join(dir, fmt.Sprintf("part%02d", i%40), fmt.Sprintf("sub%02d", i/40%30))
		if i < 1200 {
			check(os.MkdirAll(d, 0o755))
		}
		size := min(int(math.Exp(8.0+1.3*rnd.NormFloat64())), 20<<20)
		b := make([]byte, 0, size+16)
		if i%10 == 9 {
			rnd = rand.New(rand.NewSource(int64(i / 100))) // a duplicate now and then
		}
		if i%5 < 3 {
			for len(b) < size {
				b = append(append(b, words[rnd.Intn(len(words))]...), ' ')
			}
		} else {
			b = b[:size]
			rnd.Read(b)
		}
		mode := os.FileMode(0o644)
		if i%50 == 0 {
			mode = 0o755
		}
		check(os.WriteFile(filepath.Join(d, fmt.Sprintf("file-%05d.dat", i)), b, mode))
		total += int64(len(b))
	}
	return total
}

func hashes(dir string) map[string]string {
	var paths []string
	check(filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		paths = append(paths, p)
		return err
	}))
	m := make(map[string]string, len(paths))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for i := w; i < len(paths); i += 4 {
				fi, err := os.Lstat(paths[i])
				check(err)
				s := fi.Mode().String()
				if fi.Mode().IsRegular() {
					b, err := os.ReadFile(paths[i])
					check(err)
					s += fmt.Sprintf(" %d %x", fi.ModTime().UnixNano(), sha256.Sum256(b))
				}
				mu.Lock()
				m[paths[i]] = s
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return m
}

func same(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range b {
		if a[k] != v {
			fmt.Printf("%s: %s, want %s\n", k, a[k], v)
			return false
		}
	}
	return true
}

func size(dir string) (n int64) {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
		if fi, err := d.Info(); err == nil && !d.IsDir() {
			n += fi.Size()
		}
		return nil
	})
	return n
}
