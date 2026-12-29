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
)

const (
	AppName = "UndoBox"
	Version = "0.1.0"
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
	return c, nil
}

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

// realPath resolves links. If the end of the path is gone, it resolves the
// part that is still there.
func realPath(p string) string {
	p, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if d := filepath.Dir(p); d != p {
		return filepath.Join(realPath(d), filepath.Base(p))
	}
	return p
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
	p := realPath(path)
	fi, err := os.Stat(p)
	if err != nil {
		return out, fmt.Errorf("cannot open %s: %w", path, err)
	}
	if !fi.IsDir() {
		return out, fmt.Errorf("%s is a file; choose the folder that holds it", path)
	}
	if filepath.Dir(p) == p {
		return out, errors.New("the whole disk is too much to protect; choose the folder your agent works in")
	}
	if h, err := os.UserHomeDir(); err == nil && within(realPath(h), p) {
		return out, errors.New("your whole home folder is too much to protect; choose the folder your agent works in")
	}
	home, err := ensureHome()
	if err != nil {
		return out, err
	}
	if rh := realPath(home); within(rh, p) || within(p, rh) {
		return out, fmt.Errorf("%s keeps its saved copies in %s, so that place cannot be protected", AppName, home)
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
			return nil
		}
		slug := strings.Trim(notSlug.ReplaceAllString(filepath.Base(p), "-"), "-")
		if len(slug) > 32 {
			slug = slug[:32]
		}
		sum := sha256.Sum256([]byte(p))
		out = FolderConf{ID: fmt.Sprintf("%s-%x", slug, sum[:5]), Path: p, Background: background, Skip: skip, Added: time.Now()}
		out.ID = strings.TrimPrefix(out.ID, "-")
		c.Folders = append(c.Folders, out)
		return nil
	})
	return out, err
}

// Forget stops protecting a folder and deletes its saved copies. The folder
// itself is not touched.
func Forget(id string) error {
	h, err := ensureHome()
	if err != nil {
		return err
	}
	return EditConfig(func(c *Config) error {
		for i, f := range c.Folders {
			if f.ID != id {
				continue
			}
			dir := filepath.Join(h, "folders", f.ID)
			if _, err := os.Stat(dir); err == nil {
				l, err := lockPath(filepath.Join(dir, "lock"), 10*time.Second)
				if err != nil {
					return err
				}
				(&store{dir: dir}).guard(false)
				l.Close()
				if err := os.RemoveAll(dir); err != nil {
					return err
				}
			}
			c.Folders = append(c.Folders[:i], c.Folders[i+1:]...)
			return nil
		}
		return errors.New("that folder is not protected")
	})
}
