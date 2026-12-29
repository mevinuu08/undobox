//go:build crashtest

package core

import (
	"fmt"
	"os"
	"sync/atomic"
)

// The crash tests build with this file. UNDOBOX_CRASH="point:N" kills the
// program the hard way the Nth time it reaches that point.
var crashCount atomic.Int64

func crashPoint(name string) {
	var want string
	var n int64
	if i, _ := fmt.Sscanf(os.Getenv("UNDOBOX_CRASH"), "%s %d", &want, &n); i != 2 || want != name {
		return
	}
	if crashCount.Add(1) == n {
		p, _ := os.FindProcess(os.Getpid())
		p.Kill()
		select {}
	}
}
