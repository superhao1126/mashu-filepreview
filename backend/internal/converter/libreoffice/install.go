package libreoffice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
)

func installOnLinux(ctx context.Context) error {
	var manager string
	for _, path := range []string{"/usr/bin/apt-get", "/usr/bin/dnf", "/usr/bin/yum"} {
		if found, err := exec.LookPath(path); err == nil {
			manager = found
			break
		}
	}
	if manager == "" {
		return errors.New("LibreOffice not found; automatic installation requires apt-get, dnf or yum. Use the offline bundle, install LibreOffice manually, or set PREVIEW_SOFFICE_PATH")
	}

	run := func(args ...string) error {
		program := manager
		if os.Geteuid() != 0 {
			const sudo = "/usr/bin/sudo"
			if _, err := exec.LookPath(sudo); err != nil {
				return errors.New("installing LibreOffice requires root or sudo; ask an administrator to install it or use the offline bundle")
			}
			program = sudo
			args = append([]string{manager}, args...)
		}
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("LibreOffice setup failed (%s): %w", manager, errors.Join(err, ctx.Err()))
		}
		return nil
	}

	slog.Info("未检测到随包或本机 LibreOffice，正在通过系统包管理器安装", "manager", manager)
	args := []string{"install", "-y"}
	if manager == "/usr/bin/apt-get" {
		if err := run("update"); err != nil {
			return err
		}
		args = append(args, "--no-install-recommends")
	}
	if err := run(append(args, "libreoffice-writer", "libreoffice-calc", "libreoffice-impress")...); err != nil {
		return err
	}

	// Best-effort CJK font installation so Chinese Office documents render cleanly on minimal Linux servers.
	fontPkg := "google-noto-sans-cjk-fonts"
	if manager == "/usr/bin/apt-get" {
		fontPkg = "fonts-noto-cjk"
	}
	if err := run(append(args, fontPkg)...); err != nil {
		slog.Warn("自动安装中文字体包失败，如中文 Office 预览显示方块请手动安装中文字体或放置到 fonts/ 目录", "package", fontPkg, "error", err)
	}
	return nil
}
