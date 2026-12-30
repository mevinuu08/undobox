package main

import "golang.org/x/sys/windows"

// letFront lets an UndoBox that is already open come to the front. Windows
// gives that right only to the program a person has just started, which is this
// one, and this one is about to hand over and close.
func letFront() {
	const anyProcess = 0xFFFFFFFF
	windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow").Call(anyProcess)
}
