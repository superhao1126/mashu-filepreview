package libreoffice

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/windows"
)

func configureCancellation(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if system, err := windows.GetSystemDirectory(); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			kill := exec.CommandContext(ctx, filepath.Join(system, "taskkill.exe"),
				"/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
			if kill.Run() == nil {
				return nil
			}
		}
		return cmd.Process.Kill()
	}
}
