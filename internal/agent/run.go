package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/mevinuu08/undobox/internal/core"
)

var (
	ErrStart  = errors.New("the command could not start")
	ErrBefore = errors.New("the command was not run, because the folder could not be saved first")
)

// Run saves the folder, runs a command, and saves again. While the command
// runs, the folder is also saved every few seconds when something changed.
func Run(f *core.Folder, name string, argv []string, begun func(*core.Report), prog core.Progress) (exit int, rep *core.Report, err error) {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return 127, nil, fmt.Errorf("%w: %w", ErrStart, err)
	}
	if name == "" {
		name = strings.TrimSuffix(strings.TrimSuffix(filepath.Base(argv[0]), ".exe"), ".cmd")
	}
	act, first, err := f.Begin(core.Activity{Kind: "run", Agent: name, Cmd: strings.Join(argv, " "), PID: os.Getpid()}, prog)
	if err != nil {
		return 1, nil, fmt.Errorf("%w: %w", ErrBefore, err)
	}
	if begun != nil {
		begun(first)
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, forwarded...)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		f.End(act, nil)
		return 126, nil, fmt.Errorf("%w: %w", ErrStart, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(Pause(first, 0))
	defer timer.Stop()
	for running := true; running; {
		select {
		case err = <-done:
			running = false
		case s := <-sigs:
			// Ctrl-C reaches the command by itself; others are passed on.
			if s != os.Interrupt {
				cmd.Process.Signal(s)
			}
		case <-timer.C:
			s, r, err := f.Save(true, nil)
			if err == nil {
				f.Saw(act, s)
			}
			timer.Reset(Pause(r, 0))
		}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if exit = ee.ExitCode(); exit < 0 {
			exit = 130
		}
	} else if err != nil {
		exit = 1
	}
	act.Exit = &exit
	rep, err = f.End(act, prog)
	return exit, rep, err
}
