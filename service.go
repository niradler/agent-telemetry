package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func service(action, path string) error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	if strings.ContainsAny(path+exe, "\r\n\"%$") {
		return errors.New("unsupported service path")
	}
	call := func(command string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, command, args...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
	const name = "agent-telemetry-gateway"
	switch runtime.GOOS {
	case "windows":
		task := name + "-" + os.Getenv("USERNAME")
		if action == "uninstall" {
			return call("schtasks", "/Change", "/TN", task, "/DISABLE")
		}
		cmd := fmt.Sprintf("\"%s\" serve --config \"%s\"", exe, path)
		if e = call("schtasks", "/Create", "/SC", "ONLOGON", "/TN", task, "/TR", cmd, "/IT", "/F"); e != nil {
			return e
		}
		return call("schtasks", "/Run", "/TN", task)
	case "linux":
		unit := name + ".service"
		if action == "uninstall" {
			return call("systemctl", "--user", "disable", "--now", unit)
		}
		body := "[Unit]\nDescription=Agent telemetry gateway\n[Service]\nUMask=0077\nExecStart=" + strconv.Quote(exe) + " serve --config " + strconv.Quote(path) + "\nRestart=on-failure\nRestartSec=5\n[Install]\nWantedBy=default.target\n"
		if e = privateWrite(filepath.Join(home, ".config/systemd/user", unit), []byte(body)); e != nil {
			return e
		}
		if e = call("systemctl", "--user", "daemon-reload"); e != nil {
			return e
		}
		return call("systemctl", "--user", "enable", "--now", unit)
	case "darwin":
		domain := "gui/" + strconv.Itoa(os.Getuid())
		if action == "uninstall" {
			if e = call("launchctl", "disable", domain+"/"+name); e != nil {
				return e
			}
			return call("launchctl", "bootout", domain+"/"+name)
		}
		escape := func(s string) string { var b strings.Builder; xml.EscapeText(&b, []byte(s)); return b.String() }
		file := filepath.Join(home, "Library/LaunchAgents", name+".plist")
		data := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>serve</string><string>--config</string><string>%s</string></array><key>KeepAlive</key><true/><key>Umask</key><integer>63</integer></dict></plist>`, name, escape(exe), escape(path))
		if e = privateWrite(file, []byte(data)); e != nil {
			return e
		}
		if e = call("launchctl", "enable", domain+"/"+name); e != nil {
			return e
		}
		return call("launchctl", "bootstrap", domain, file)
	}
	return errors.New("unsupported system")
}
