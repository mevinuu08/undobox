package agent

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
)

func loginFile() (string, error) {
	h, err := os.UserHomeDir()
	return filepath.Join(h, "Library", "LaunchAgents", "io.undobox.guard.plist"), err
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
	var b bytes.Buffer
	b.WriteString(xml.Header + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>io.undobox.guard</string>
<key>RunAtLoad</key><true/>
<key>ProcessType</key><string>Background</string>
<key>ProgramArguments</key><array>`)
	for _, a := range append([]string{exe}, args...) {
		b.WriteString("<string>")
		xml.EscapeText(&b, []byte(a))
		b.WriteString("</string>")
	}
	b.WriteString("</array>\n</dict></plist>\n")
	return os.WriteFile(p, b.Bytes(), 0o644)
}
