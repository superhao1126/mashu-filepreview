//go:build !windows

package main

import "github.com/mattn/go-isatty"

func terminalSupportsColor(fd uintptr) bool {
	return isatty.IsTerminal(fd)
}
