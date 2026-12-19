package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// OpenCode's shared background server doesn't inherit shell variables. A
// private server keeps the receiver key out of argv and other projects.
func launchOpenCode(c Config, dir string, args []string) error {
	if !slices.Contains(c.Agents, "opencode") {
		return errors.New("enable opencode in agents first")
	}
	data, err := os.ReadFile(filepath.Join(dir, "receiver.key"))
	if err != nil {
		return errors.New("run apply and start the gateway first")
	}
	for _, arg := range args {
		if arg == "--server" || strings.HasPrefix(arg, "--server=") || strings.HasPrefix(arg, "--standalone") {
			return errors.New("the launcher manages standalone mode")
		}
	}
	cmd := exec.Command("opencode", append([]string{"--standalone"}, args...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	for _, s := range os.Environ() {
		name, _, _ := strings.Cut(s, "=")
		if strings.HasPrefix(strings.ToUpper(name), "OTEL_EXPORTER_OTLP_") {
			continue
		}
		credential := false
		for _, d := range c.Destinations {
			if strings.EqualFold(name, d.TokenEnv) || strings.EqualFold(name, d.PasswordEnv) {
				credential = true
			}
		}
		if !credential {
			cmd.Env = append(cmd.Env, s)
		}
	}
	cmd.Env = append(cmd.Env, fmt.Sprintf("OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:%d/opencode", c.Port), "OTEL_EXPORTER_OTLP_HEADERS=x-gateway-key="+string(data))
	return cmd.Run()
}
