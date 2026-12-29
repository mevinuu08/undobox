package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func loginFile() (string, error) {
	d, err := os.UserConfigDir()
	return filepath.Join(d, "autostart", "undobox-guard.desktop"), err
}

func AutostartOn() bool { p, err := loginFile(); return err == nil && exists(p) }

// What a path needs in the Exec line of a desktop file, and the way back.
var (
	quoteExec   = strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`)
	unquoteExec = strings.NewReplacer(`\\\\`, `\`, `\\"`, `"`, "\\\\`", "`", `\\$`, `$`, `%%`, `%`)
)

// LoginProgram is the program that starts at login, or empty if none does.
func LoginProgram() string {
	p, err := loginFile()
	if err != nil {
		return ""
	}
	b, _ := os.ReadFile(p)
	_, s, _ := strings.Cut(string(b), "\nExec=\"")
	s, _, _ = strings.Cut(s, "\n")
	if i := strings.LastIndex(s, "\" "); i >= 0 {
		return unquoteExec.Replace(s[:i])
	}
	return ""
}

// SetAutostart makes the background check start when the person logs in.
func SetAutostart(on bool) error {
	p, err := loginFile()
	if err != nil {
		return err
	}
	if !on {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	exe, args, err := guardCommand()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	q := quoteExec.Replace(exe)
	return os.WriteFile(p, []byte(fmt.Sprintf("[Desktop Entry]\nType=Application\nName=UndoBox background check\nExec=\"%s\" %s\nNoDisplay=true\nX-GNOME-Autostart-enabled=true\n",
		q, strings.Join(args, " "))), 0o644)
}
