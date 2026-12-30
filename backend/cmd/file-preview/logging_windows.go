package main

import (
	"github.com/mattn/go-isatty"
	"golang.org/x/sys/windows"
)

func terminalSupportsColor(fd uintptr) bool {
	handle := windows.Handle(fd)
	var mode uint32
	if windows.GetConsoleMode(handle, &mode) != nil {
		return isatty.IsCygwinTerminal(fd)
	}
	return windows.SetConsoleMode(handle, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}
