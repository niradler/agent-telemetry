package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/niradler/agent-telemetry/internal/state"
)

type Action int

const (
	Install Action = iota
	Uninstall
)

const name = "agent-telemetry-gateway"

func Run(action Action, configPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find home folder: %w", err)
	}
	if strings.ContainsAny(configPath+exe, "\r\n\"%$") {
		return errors.New("unsupported characters in the service path")
	}
	switch runtime.GOOS {
	case "windows":
		return windows(action, exe, configPath)
	case "linux":
		return linux(action, exe, configPath, home)
	case "darwin":
		return darwin(action, exe, configPath, home)
	}
	return fmt.Errorf("unsupported system %s", runtime.GOOS)
}

func call(command string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", command, strings.Join(args, " "), err)
	}
	return nil
}

func windows(action Action, exe, configPath string) error {
	task := name + "-" + os.Getenv("USERNAME")
	if action == Uninstall {
		return call("schtasks", "/Change", "/TN", task, "/DISABLE")
	}
	command := `"` + exe + `" serve --config "` + configPath + `"`
	if err := call("schtasks", "/Create", "/SC", "ONLOGON", "/TN", task, "/TR", command, "/IT", "/F"); err != nil {
		return err
	}
	return call("schtasks", "/Run", "/TN", task)
}

func linux(action Action, exe, configPath, home string) error {
	unit := name + ".service"
	if action == Uninstall {
		return call("systemctl", "--user", "disable", "--now", unit)
	}
	body := "[Unit]\nDescription=Agent telemetry gateway\n[Service]\nUMask=0077\nExecStart=" + strconv.Quote(exe) + " serve --config " + strconv.Quote(configPath) + "\nRestart=on-failure\nRestartSec=5\n[Install]\nWantedBy=default.target\n"
	if err := state.WriteFile(filepath.Join(home, ".config/systemd/user", unit), []byte(body)); err != nil {
		return err
	}
	if err := call("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	return call("systemctl", "--user", "enable", "--now", unit)
}

func darwin(action Action, exe, configPath, home string) error {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	if action == Uninstall {
		if err := call("launchctl", "disable", domain+"/"+name); err != nil {
			return err
		}
		return call("launchctl", "bootout", domain+"/"+name)
	}
	file := filepath.Join(home, "Library/LaunchAgents", name+".plist")
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>serve</string><string>--config</string><string>%s</string></array><key>KeepAlive</key><true/><key>Umask</key><integer>63</integer></dict></plist>`, name, html.EscapeString(exe), html.EscapeString(configPath))
	if err := state.WriteFile(file, []byte(plist)); err != nil {
		return err
	}
	if err := call("launchctl", "enable", domain+"/"+name); err != nil {
		return err
	}
	return call("launchctl", "bootstrap", domain, file)
}
