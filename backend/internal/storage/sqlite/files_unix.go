//go:build !windows

package sqlite

import (
	"os"
	"syscall"
)

func lockDataFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func moveStoredFile(source, target string) error {
	return os.Rename(source, target)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
