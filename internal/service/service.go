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

type unit struct {
	name, command, description string
}

var (
	gatewayUnit = unit{"agent-telemetry-gateway", "serve", "Agent telemetry gateway"}
	proxyUnit   = unit{"agent-telemetry-proxy", "proxy", "Agent telemetry proxy"}
)

func Run(action Action, configPath string, proxy bool) error {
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
	var apply func(Action, unit) error
	switch runtime.GOOS {
	case "windows":
		apply = func(a Action, u unit) error { return windows(a, u, exe, configPath) }
	case "linux":
		apply = func(a Action, u unit) error { return linux(a, u, exe, configPath, home) }
	case "darwin":
		apply = func(a Action, u unit) error { return darwin(a, u, exe, configPath, home) }
	default:
		return fmt.Errorf("unsupported system %s", runtime.GOOS)
	}
	if err := apply(action, gatewayUnit); err != nil {
		return err
	}
	if action == Install && proxy {
		return apply(Install, proxyUnit)
	}
	if installed(proxyUnit, home) {
		return apply(Uninstall, proxyUnit)
	}
	return nil
}

func installed(u unit, home string) bool {
	var path string
	switch runtime.GOOS {
	case "linux":
		path = filepath.Join(home, ".config/systemd/user", u.name+".service")
	case "darwin":
		path = filepath.Join(home, "Library/LaunchAgents", u.name+".plist")
	default:
		return call("schtasks", "/Query", "/TN", u.name+"-"+os.Getenv("USERNAME")) == nil
	}
	_, err := os.Stat(path)
	return err == nil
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

func windows(action Action, u unit, exe, configPath string) error {
	task := u.name + "-" + os.Getenv("USERNAME")
	if action == Uninstall {
		return call("schtasks", "/Change", "/TN", task, "/DISABLE")
	}
	command := `"` + exe + `" ` + u.command + ` --config "` + configPath + `"`
	if err := call("schtasks", "/Create", "/SC", "ONLOGON", "/TN", task, "/TR", command, "/IT", "/F"); err != nil {
		return err
	}
	return call("schtasks", "/Run", "/TN", task)
}

func linux(action Action, u unit, exe, configPath, home string) error {
	file := u.name + ".service"
	if action == Uninstall {
		if err := call("systemctl", "--user", "disable", "--now", file); err != nil {
			return err
		}
		return os.Remove(filepath.Join(home, ".config/systemd/user", file))
	}
	body := "[Unit]\nDescription=" + u.description + "\n[Service]\nUMask=0077\nExecStart=" + strconv.Quote(exe) + " " + u.command + " --config " + strconv.Quote(configPath) + "\nRestart=on-failure\nRestartSec=5\n[Install]\nWantedBy=default.target\n"
	if err := state.WriteFile(filepath.Join(home, ".config/systemd/user", file), []byte(body)); err != nil {
		return err
	}
	if err := call("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := call("systemctl", "--user", "enable", file); err != nil {
		return err
	}
	return call("systemctl", "--user", "restart", file)
}

func darwin(action Action, u unit, exe, configPath, home string) error {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	file := filepath.Join(home, "Library/LaunchAgents", u.name+".plist")
	if action == Uninstall {
		if err := call("launchctl", "disable", domain+"/"+u.name); err != nil {
			return err
		}
		if err := call("launchctl", "bootout", domain+"/"+u.name); err != nil {
			return err
		}
		return os.Remove(file)
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>%s</string><string>--config</string><string>%s</string></array><key>KeepAlive</key><true/><key>Umask</key><integer>63</integer></dict></plist>`, u.name, html.EscapeString(exe), u.command, html.EscapeString(configPath))
	if err := state.WriteFile(file, []byte(plist)); err != nil {
		return err
	}
	if err := call("launchctl", "enable", domain+"/"+u.name); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "launchctl", "bootout", domain+"/"+u.name).Run()
	var err error
	for range 5 {
		if err = exec.CommandContext(ctx, "launchctl", "bootstrap", domain, file).Run(); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("launchctl bootstrap %s: %w", u.name, err)
}
