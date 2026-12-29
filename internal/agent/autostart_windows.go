package agent

import (
	"errors"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey, runName = `Software\Microsoft\Windows\CurrentVersion\Run`, "UndoBox"

func AutostartOn() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runName)
	return err == nil
}

// LoginProgram is the program that starts at login, or empty if none does.
func LoginProgram() string {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	s, _, err := k.GetStringValue(runName)
	if err != nil {
		return ""
	}
	args, err := windows.DecomposeCommandLine(s)
	if err != nil || len(args) == 0 {
		return ""
	}
	return args[0]
}

// SetAutostart makes the background check start when the person logs in.
func SetAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue(runName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, args, err := guardCommand()
	if err != nil {
		return err
	}
	return k.SetStringValue(runName, syscall.EscapeArg(exe)+" "+strings.Join(args, " "))
}
