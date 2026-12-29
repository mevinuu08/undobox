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
	q := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`).Replace(exe)
	return os.WriteFile(p, []byte(fmt.Sprintf("[Desktop Entry]\nType=Application\nName=UndoBox background check\nExec=\"%s\" %s\nNoDisplay=true\nX-GNOME-Autostart-enabled=true\n",
		q, strings.Join(args, " "))), 0o644)
}
