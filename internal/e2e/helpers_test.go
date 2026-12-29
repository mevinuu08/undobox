// Package e2e runs the real undobox program against real shell commands, in
// temporary folders only.
package e2e

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "undobox-e2e-")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "undobox")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	// The crashtest tag adds points where the program can kill itself.
	out, err := exec.Command("go", "build", "-tags", "crashtest", "-o", bin, "../../cmd/undobox").CombinedOutput()
	if err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type box struct {
	t         *testing.T
	home, dir string
	env       []string
}

func newBox(t *testing.T) *box {
	t.Helper()
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	b := &box{t: t, home: filepath.Join(base, "store"), dir: filepath.Join(base, "project")}
	must(t, os.Mkdir(b.dir, 0o755))
	t.Cleanup(func() { // read-only folders would stop the clean-up
		filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	return b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (b *box) cmd(args ...string) *exec.Cmd {
	c := exec.Command(bin, args...)
	c.Dir = b.dir
	if _, err := os.ReadDir(b.dir); err != nil { // deleted or locked by the test
		c.Dir = filepath.Dir(b.dir)
	}
	c.Env = append(append(os.Environ(), "UNDOBOX_HOME="+b.home), b.env...)
	return c
}

// undo runs undobox and expects it to work.
func (b *box) undobox(args ...string) string {
	b.t.Helper()
	out, err := b.cmd(args...).CombinedOutput()
	if err != nil {
		b.t.Fatalf("undobox %q: %v\n%s", args, err, out)
	}
	return string(out)
}

func (b *box) fails(args ...string) string {
	b.t.Helper()
	out, err := b.cmd(args...).CombinedOutput()
	if err == nil {
		b.t.Fatalf("undobox %q should have failed:\n%s", args, out)
	}
	return string(out)
}

// killed runs undobox so that it dies the hard way at a chosen point.
func (b *box) killed(point string, args ...string) bool {
	b.t.Helper()
	c := b.cmd(args...)
	c.Env = append(c.Env, "UNDOBOX_CRASH="+point)
	out, err := c.CombinedOutput()
	if err == nil {
		b.t.Logf("%s was not reached: %s", point, out)
		return false
	}
	if c.ProcessState.ExitCode() > 0 && runtime.GOOS != "windows" {
		b.t.Fatalf("not a kill: %v\n%s", err, out)
	}
	return true
}

func (b *box) write(name, content string) {
	b.t.Helper()
	p := filepath.Join(b.dir, filepath.FromSlash(name))
	must(b.t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(b.t, os.WriteFile(p, []byte(content), 0o644))
}

func (b *box) read(name string) string {
	c, err := os.ReadFile(filepath.Join(b.dir, filepath.FromSlash(name)))
	if errors.Is(err, fs.ErrNotExist) {
		return "<no such file or directory>" // each system words it differently
	} else if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(c)
}

func (b *box) want(name, content string) {
	b.t.Helper()
	if got := b.read(name); got != content {
		b.t.Errorf("%s holds %q, want %q", name, got, content)
	}
}

func (b *box) sh(script string) {
	b.t.Helper()
	c := exec.Command("sh", "-c", script)
	c.Dir = b.dir
	if out, err := c.CombinedOutput(); err != nil {
		b.t.Fatalf("shell: %v\n%s", err, out)
	}
}

// fingerprint describes a folder without using any UndoBox code: the type,
// permissions, link target, modification time and SHA-256 of everything in it.
func fingerprint(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			m[rel] = "link " + l
			return err
		case fi.IsDir():
			m[rel] = fmt.Sprint("folder ", fi.Mode())
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			m[rel] = fmt.Sprintf("file %v %d %x", fi.Mode(), fi.ModTime().UnixNano(), sha256.Sum256(b))
		}
		return nil
	})
	must(t, err)
	return m
}

func same(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	var diff []string
	for p, w := range want {
		if g, ok := got[p]; !ok {
			diff = append(diff, fmt.Sprintf("missing %q (%s)", p, w))
		} else if g != w {
			diff = append(diff, fmt.Sprintf("%q is %s\n\twant %s", p, g, w))
		}
	}
	for p, g := range got {
		if _, ok := want[p]; !ok {
			diff = append(diff, fmt.Sprintf("extra %q (%s)", p, g))
		}
	}
	sort.Strings(diff)
	if len(diff) > 0 {
		if len(diff) > 12 {
			diff = append(diff[:12], fmt.Sprintf("and %d more", len(diff)-12))
		}
		t.Errorf("%s differs:\n%s", what, strings.Join(diff, "\n"))
	}
}

func blob(n int, seed byte) string {
	b := make([]byte, n)
	x := uint32(seed) + 1
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return string(b)
}

func unixOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses unix permissions or links")
	}
	if os.Getuid() == 0 {
		t.Skip("root ignores permissions")
	}
}

// project fills the folder with everything that is easy to get wrong.
func (b *box) project() {
	b.t.Helper()
	b.write("README.md", "# project\n")
	b.write("src/main.go", strings.Repeat("package main\n", 200))
	b.write("src/util/deep/er/x.txt", "deep")
	b.write("empty.txt", "")
	b.write("photo.jpg", blob(3<<20, 1))
	b.write("small.bin", blob(4000, 2))
	b.write("copy of small.bin", blob(4000, 2))
	b.write(".gitignore", ".env\n*.db\n")
	b.write(".env", "PASSWORD=hunter2\n")
	b.write("data.db", blob(700<<10, 3))
	b.write("a file with spaces & 'quotes'.txt", "q")
	b.write("-rf", "dash")
	b.write("ünïcödé 日本語 🎈.txt", "u")
	must(b.t, os.MkdirAll(filepath.Join(b.dir, "empty folder", "inner"), 0o755))
	if _, err := exec.LookPath("git"); err == nil {
		b.sh("git init -q . && git config maintenance.auto false && git config gc.auto 0 && git -c user.name=t -c user.email=t@example.invalid -c core.autocrlf=false add -A -- README.md src .gitignore && git -c user.name=t -c user.email=t@example.invalid commit -qm one")
	}
	if runtime.GOOS == "windows" {
		return
	}
	b.write("line\nbreak\t.txt", "n")
	if runtime.GOOS == "linux" {
		b.write("not utf8 \xff\xfe.txt", "bytes")
	}
	b.write("run.sh", "#!/bin/sh\n")
	b.write("secret.key", "k")
	b.write("locked folder/inside.txt", "ro")
	for name, mode := range map[string]os.FileMode{"run.sh": 0o755, "secret.key": 0o600, "small.bin": 0o444,
		"empty folder": 0o700, "locked folder": 0o555} {
		must(b.t, os.Chmod(filepath.Join(b.dir, name), mode))
	}
	must(b.t, os.Symlink("README.md", filepath.Join(b.dir, "link to file")))
	must(b.t, os.Symlink("src/util", filepath.Join(b.dir, "link to folder")))
	must(b.t, os.Symlink("nowhere/at all", filepath.Join(b.dir, "broken link")))
}
