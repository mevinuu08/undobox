package core

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	AppName = "UndoBox"
	Version = "0.2.0"
	EnvHome = "UNDOBOX_HOME"
)

// FolderConf is one protected folder.
type FolderConf struct {
	ID         string    `json:"id"`
	Path       string    `json:"path"`
	Background bool      `json:"background"`
	Skip       []string  `json:"skip,omitempty"`
	Added      time.Time `json:"added"`
}

type Config struct {
	Folders   []FolderConf `json:"folders"`
	MaxFileMB int64        `json:"maxFileMB"`
	CapGB     int64        `json:"capGB"`
	KeepDays  int          `json:"keepDays"`
}

// Home is where all saved copies live. It is never inside a protected folder.
func Home() (string, error) {
	if h := os.Getenv(EnvHome); h != "" {
		return filepath.Abs(h)
	}
	if runtime.GOOS == "linux" {
		if d := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
			return filepath.Join(d, "undobox"), nil
		}
		h, err := os.UserHomeDir()
		return filepath.Join(h, ".local", "share", "undobox"), err
	}
	if runtime.GOOS == "windows" {
		d, err := os.UserCacheDir() // %LocalAppData%, private to the user by default
		return filepath.Join(d, AppName), err
	}
	d, err := os.UserConfigDir()
	return filepath.Join(d, AppName), err
}

func ensureHome() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(h, 0o700); err != nil {
		return "", err
	}
	return h, os.Chmod(h, 0o700)
}

func LoadConfig() (*Config, error) {
	c := &Config{MaxFileMB: 1024, CapGB: 20, KeepDays: 30}
	h, err := Home()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(h, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("the settings file %s cannot be read: %w", filepath.Join(h, "config.json"), err)
	}
	for _, f := range c.Folders {
		if !goodID.MatchString(f.ID) { // it becomes part of a path
			return nil, fmt.Errorf("the settings file %s is damaged: %q cannot be the id of a folder", filepath.Join(h, "config.json"), f.ID)
		}
	}
	c.MaxFileMB, c.CapGB = min(max(c.MaxFileMB, 0), 1<<30), min(max(c.CapGB, 0), 1<<20)
	c.KeepDays = min(max(c.KeepDays, 1), 36500)
	return c, nil
}

var goodID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// EditConfig changes the settings while holding a lock.
func EditConfig(edit func(*Config) error) error {
	h, err := ensureHome()
	if err != nil {
		return err
	}
	l, err := lockPath(filepath.Join(h, "config.lock"), 10*time.Second)
	if err != nil {
		return err
	}
	defer l.Close()
	c, err := LoadConfig()
	if err != nil {
		return err
	}
	if err := edit(c); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(h, "config.json"), append(b, '\n'), 0o600)
}

// writeAtomic replaces a file in one step, so readers see the old or new one.
func writeAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + "." + tmpName()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

var ErrBusy = errors.New("another save or undo is still running in this folder; try again in a moment")

// lockPath takes a lock that the system releases even if the program is killed.
func lockPath(path string, wait time.Duration) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for end := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		ok, err := tryLock(f)
		if ok {
			return f, nil
		}
		if err != nil || time.Now().After(end) {
			f.Close()
			if err == nil {
				err = ErrBusy
			}
			return nil, err
		}
	}
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// trueNames spells a path the way the disk does. Macs treat Proj and proj as
// the same folder, so without this one folder could be protected twice.
func trueNames(p string) string {
	d, name := filepath.Dir(p), filepath.Base(p)
	if d == p {
		return p
	}
	d = trueNames(d)
	des, err := os.ReadDir(d)
	if err != nil {
		return filepath.Join(d, name)
	}
	for _, de := range des {
		if de.Name() == name {
			return filepath.Join(d, name)
		}
	}
	if want, err := os.Lstat(filepath.Join(d, name)); err == nil {
		for _, de := range des {
			if fi, err := de.Info(); err == nil && os.SameFile(fi, want) {
				return filepath.Join(d, de.Name())
			}
		}
	}
	return filepath.Join(d, name)
}

// realPath resolves links. If the end of the path is gone, it resolves the
// part that is still there.
func realPath(p string) string {
	p, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		if runtime.GOOS == "darwin" {
			return trueNames(r)
		}
		return r // on Windows this already gives the names as they are on disk
	}
	if d := filepath.Dir(p); d != p {
		return filepath.Join(realPath(d), filepath.Base(p))
	}
	return p
}

func (c *Config) has(id string) bool {
	for i := range c.Folders {
		if c.Folders[i].ID == id {
			return true
		}
	}
	return false
}

// FolderFor finds the protected folder that holds path.
func (c *Config) FolderFor(path string) *FolderConf {
	p := realPath(path)
	var best *FolderConf
	for i := range c.Folders {
		if f := &c.Folders[i]; within(p, f.Path) && (best == nil || len(f.Path) > len(best.Path)) {
			best = f
		}
	}
	return best
}

var notSlug = regexp.MustCompile(`[^A-Za-z0-9]+`)

// Protect adds a folder. It refuses places that are too broad to be useful.
func Protect(path string, background bool, skip []string) (FolderConf, error) {
	var out FolderConf
	p, home, err := checkPlace(path)
	if err != nil {
		return out, err
	}
	for _, s := range skip {
		if _, err := filepath.Match(s, "x"); err != nil {
			return out, fmt.Errorf("the skip rule %q is not valid", s)
		}
	}
	err = EditConfig(func(c *Config) error {
		if f := c.FolderFor(p); f != nil {
			if f.Path != p {
				return fmt.Errorf("already protected as part of %s", f.Path)
			}
			f.Background = f.Background || background
			f.Skip = append(f.Skip, skip...)
			out = *f
			return os.MkdirAll(filepath.Join(home, "folders", out.ID), 0o700)
		}
		slug := strings.Trim(notSlug.ReplaceAllString(filepath.Base(p), "-"), "-")
		if len(slug) > 32 {
			slug = slug[:32]
		}
		sum := sha256.Sum256([]byte(p))
		out = FolderConf{ID: fmt.Sprintf("%s-%x", slug, sum[:5]), Path: p, Background: background, Skip: skip, Added: time.Now()}
		out.ID = strings.TrimPrefix(out.ID, "-")
		for n, id := 2, out.ID; c.has(out.ID); n++ { // held by a folder that was here before it moved
			out.ID = fmt.Sprintf("%s-%d", id, n)
		}
		c.Folders = append(c.Folders, out)
		return os.MkdirAll(filepath.Join(home, "folders", out.ID), 0o700)
	})
	return out, err
}

// checkPlace tells whether a folder can be protected, and spells its path in full.
func checkPlace(path string) (p, home string, err error) {
	p = realPath(path)
	fi, err := os.Stat(p)
	if err != nil {
		return "", "", fmt.Errorf("cannot open %s: %w", path, err)
	}
	if !fi.IsDir() {
		return "", "", fmt.Errorf("%s is a file; choose the folder that holds it", path)
	}
	if !utf8.ValidString(p) {
		return "", "", fmt.Errorf("the name of %s holds bytes that are not text, which UndoBox cannot keep in its settings; rename the folder first", Show(path))
	}
	if filepath.Dir(p) == p {
		return "", "", errors.New("the whole disk is too much to protect; choose the folder your agent works in")
	}
	if h, err := os.UserHomeDir(); err == nil && within(realPath(h), p) {
		return "", "", errors.New("your whole home folder is too much to protect; choose the folder your agent works in")
	}
	home, err = ensureHome()
	if err != nil {
		return "", "", err
	}
	if rh := realPath(home); within(rh, p) || within(p, rh) {
		return "", "", fmt.Errorf("%s keeps its saved copies in %s, so that place cannot be protected", AppName, home)
	}
	return p, home, nil
}

// Moved tells UndoBox that a protected folder was moved or renamed, so that
// its history goes on in the new place.
func Moved(id, path string) (FolderConf, error) {
	var out FolderConf
	p, _, err := checkPlace(path)
	if err != nil {
		return out, err
	}
	c, err := LoadConfig()
	if err != nil {
		return out, err
	}
	f, err := OpenFolder(c, id)
	if err != nil {
		return out, err
	}
	defer f.Close()
	f.Wait = 10 * time.Second
	l, err := f.lock()
	if err != nil {
		return out, err
	}
	defer l.Close()
	if f.pending() != nil {
		return out, errors.New("an undo was interrupted in this folder; finish or cancel it first")
	}
	if _, err := os.Lstat(f.Conf.Path); err == nil && p != f.Conf.Path {
		return out, fmt.Errorf("%s is still there; to protect %s as well, add it as a folder of its own", f.Conf.Path, p)
	}
	if err := f.looksLike(p); err != nil {
		return out, err
	}
	err = EditConfig(func(c *Config) error {
		if o := c.FolderFor(p); o != nil && o.ID != id {
			return fmt.Errorf("%s is already protected as part of %s", p, o.Path)
		}
		for i := range c.Folders {
			if c.Folders[i].ID == id {
				c.Folders[i].Path = p
				out = c.Folders[i]
				return nil
			}
		}
		return ErrForgotten
	})
	return out, err
}

// looksLike refuses a folder that holds nothing of what was saved: choosing
// the wrong one would record everything as deleted.
func (f *Folder) looksLike(dir string) error {
	t, err := readTimeline(f.tlPath())
	if err != nil {
		return err
	}
	if err := f.st.load(); err != nil {
		return err
	}
	for i := len(t.Snaps) - 1; i >= 0; i-- {
		if t.Snaps[i].Gone {
			continue
		}
		es, err := f.st.tree(t.Snaps[i].root())
		if err != nil {
			return err
		}
		for _, e := range es {
			if _, err := os.Lstat(filepath.Join(dir, e.Name)); err == nil {
				return nil
			}
		}
		if len(es) > 0 {
			return fmt.Errorf("%s holds nothing of what was saved, so it does not seem to be the moved folder", dir)
		}
		break
	}
	return nil
}

// Forget stops protecting a folder and deletes its saved copies. The folder
// itself is not touched.
func Forget(id string) error {
	h, err := ensureHome()
	if err != nil {
		return err
	}
	dir := filepath.Join(h, "folders", filepath.Base(id))
	var l *os.File
	if _, err := os.Stat(dir); err == nil {
		if l, err = lockPath(filepath.Join(dir, "lock"), 10*time.Second); err != nil {
			return err
		}
		defer l.Close()
	}
	// First out of the settings: a save that is waiting for the lock sees that
	// and stops, instead of filling the store again.
	err = EditConfig(func(c *Config) error {
		for i, f := range c.Folders {
			if f.ID == id {
				c.Folders = append(c.Folders[:i], c.Folders[i+1:]...)
				return nil
			}
		}
		return errors.New("that folder is not protected")
	})
	if err != nil || l == nil {
		return err
	}
	(&store{dir: dir}).guard(false)
	des, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, de := range des {
		if de.Name() != "lock" { // still open, so Windows would refuse
			if err := os.RemoveAll(filepath.Join(dir, de.Name())); err != nil {
				return err
			}
		}
	}
	l.Close()
	return os.RemoveAll(dir)
}
