package agentconfig

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/proxy"
	"github.com/niradler/agent-telemetry/internal/state"
)

const (
	blockBegin = "# BEGIN agent-telemetry gateway"
	blockEnd   = "# END agent-telemetry gateway"
	dryRunKey  = "dry-run"
)

type Mode int

const (
	Apply Mode = iota
	DryRun
	Restore
	RestoreDryRun
)

func (m Mode) Preview() Mode {
	if m.restore() {
		return RestoreDryRun
	}
	return DryRun
}

func (m Mode) dry() bool     { return m == DryRun || m == RestoreDryRun }
func (m Mode) restore() bool { return m == Restore || m == RestoreDryRun }

func patchCodex(old []byte, endpoint, key string) ([]byte, error) {
	text := string(old)
	if pre, tail, found := strings.Cut(text, blockBegin); found {
		_, post, ok := strings.Cut(tail, blockEnd)
		if !ok || strings.TrimSpace(post) != "" {
			return nil, errors.New("edited Codex managed block, inspect before applying")
		}
		text = pre
	}
	var settings map[string]any
	if err := toml.Unmarshal([]byte(text), &settings); err != nil {
		return nil, fmt.Errorf("invalid Codex TOML: %w", err)
	}
	if _, exists := settings["otel"]; exists {
		return nil, errors.New("existing Codex otel configuration, refusing to overwrite")
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(text, "\r\n"))
	b.WriteString("\n\n" + blockBegin + "\n[otel]\nlog_user_prompt = false\n")
	exporters := []struct {
		field  string
		signal config.Signal
	}{{"exporter", config.Logs}, {"trace_exporter", config.Traces}, {"metrics_exporter", config.Metrics}}
	for _, e := range exporters {
		fmt.Fprintf(&b, "%s = { otlp-http = { endpoint = %q, protocol = \"binary\", headers = { \"x-gateway-key\" = %q } } }\n", e.field, endpoint+"/v1/"+string(e.signal), key)
	}
	b.WriteString(blockEnd + "\n")
	if err := toml.Unmarshal([]byte(b.String()), &settings); err != nil {
		return nil, fmt.Errorf("generated invalid Codex TOML: %w", err)
	}
	return []byte(b.String()), nil
}

type proxyEnv struct {
	url, ca string
}

const noProxy = "localhost,127.0.0.1,::1,anthropic.com,.anthropic.com,claude.ai,.claude.ai,claude.com,.claude.com"

func loopbackProxy(raw json.RawMessage) bool {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	u, err := url.Parse(v)
	return err == nil && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")
}

func patchProxy(env map[string]json.RawMessage, p proxyEnv) error {
	var ca string
	if raw, ok := env["NODE_EXTRA_CA_CERTS"]; ok && json.Unmarshal(raw, &ca) != nil {
		return errors.New("invalid NODE_EXTRA_CA_CERTS")
	}
	ours := ca == p.ca
	if p.url == "" {
		if ours {
			delete(env, "HTTPS_PROXY")
			delete(env, "NO_PROXY")
			delete(env, "NODE_EXTRA_CA_CERTS")
		}
		return nil
	}
	if raw, ok := env["HTTPS_PROXY"]; ok && !loopbackProxy(raw) {
		return errors.New("existing HTTPS_PROXY is not a loopback proxy, refusing to overwrite")
	}
	if ca != "" && !ours && filepath.Base(ca) != "mitmproxy-ca-cert.pem" {
		return errors.New("existing NODE_EXTRA_CA_CERTS, refusing to overwrite")
	}
	for k, v := range map[string]string{"HTTPS_PROXY": p.url, "NO_PROXY": noProxy, "NODE_EXTRA_CA_CERTS": p.ca} {
		env[k], _ = json.Marshal(v)
	}
	return nil
}

func patchClaude(old []byte, endpoint, key string, p proxyEnv) ([]byte, error) {
	settings := map[string]json.RawMessage{}
	if len(old) > 0 {
		if err := json.Unmarshal(old, &settings); err != nil || settings == nil {
			return nil, errors.New("invalid Claude settings")
		}
	}
	env := map[string]json.RawMessage{}
	if data, ok := settings["env"]; ok {
		if err := json.Unmarshal(data, &env); err != nil || env == nil {
			return nil, errors.New("invalid Claude env")
		}
	}
	quoted := func(s string) string { return fmt.Sprintf("%q", s) }
	for k, v := range env {
		if !strings.HasPrefix(k, "OTEL_EXPORTER_OTLP_") {
			continue
		}
		if strings.HasSuffix(k, "ENDPOINT") && string(v) != quoted(endpoint) {
			return nil, errors.New("existing Claude endpoint, refusing to overwrite")
		}
		if strings.HasSuffix(k, "HEADERS") && string(v) != quoted("x-gateway-key="+key) {
			return nil, errors.New("existing Claude headers, refusing to overwrite")
		}
	}
	managed := map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT":         endpoint,
		"OTEL_EXPORTER_OTLP_HEADERS":          "x-gateway-key=" + key,
		"OTEL_EXPORTER_OTLP_PROTOCOL":         "http/protobuf",
		"OTEL_LOGS_EXPORTER":                  "otlp",
		"OTEL_METRICS_EXPORTER":               "otlp",
		"OTEL_TRACES_EXPORTER":                "otlp",
		"CLAUDE_CODE_ENABLE_TELEMETRY":        "1",
		"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1",
		"OTEL_LOG_USER_PROMPTS":               "0",
		"OTEL_LOG_TOOL_DETAILS":               "0",
	}
	for k, v := range managed {
		env[k], _ = json.Marshal(v)
	}
	if err := patchProxy(env, p); err != nil {
		return nil, err
	}
	settings["env"], _ = json.Marshal(env)
	return json.MarshalIndent(settings, "", "  ")
}

type edit struct {
	path      string
	old, next []byte
}

func settingsPath(agent config.Agent, home string) string {
	root, file := "CLAUDE_CONFIG_DIR", "settings.json"
	if agent == config.Codex {
		root, file = "CODEX_HOME", "config.toml"
	}
	base := os.Getenv(root)
	if base == "" {
		base = filepath.Join(home, "."+string(agent))
	}
	return filepath.Join(base, file)
}

func digest(b []byte) []byte { return fmt.Appendf(nil, "%x", sha256.Sum256(b)) }

func receiverKey(dir string, mode Mode) (string, error) {
	if mode == Apply {
		return state.ReceiverKey(dir)
	}
	key, err := state.ExistingKey(dir)
	if errors.Is(err, state.ErrNoReceiverKey) {
		return dryRunKey, nil
	}
	return key, err
}

func Configure(cfg config.Config, dir string, mode Mode, w io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find home folder: %w", err)
	}
	key, err := receiverKey(dir, mode)
	if err != nil {
		return err
	}
	p := proxyEnv{ca: proxy.CAPath(dir)}
	if cfg.Proxy.Enabled() {
		p.url = "http://" + proxy.Address(cfg)
		if mode == Apply {
			if _, err := proxy.LoadAuthority(dir, cfg.Proxy.Hosts); err != nil {
				return err
			}
		}
	}
	var edits []edit
	for _, agent := range cfg.Agents {
		if agent == config.OpenCode {
			fmt.Fprintln(w, "opencode uses the agent-telemetry opencode launcher, no shared service changes")
			continue
		}
		planned, err := plan(cfg, agent, home, key, mode, p)
		if err != nil {
			return fmt.Errorf("%s: %w", agent, err)
		}
		edits = append(edits, planned...)
		fmt.Fprintln(w, agent, "checked")
	}
	if mode.dry() {
		return nil
	}
	for _, ed := range edits {
		current, err := state.ReadOptional(ed.path)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, ed.old) {
			return fmt.Errorf("%s changed while applying, nothing further written", ed.path)
		}
		if err := state.WriteFile(ed.path, ed.next); err != nil {
			return err
		}
	}
	return nil
}

func plan(cfg config.Config, agent config.Agent, home, key string, mode Mode, p proxyEnv) ([]edit, error) {
	path := settingsPath(agent, home)
	backup := path + ".gateway.bak"
	stamp := path + ".gateway.sha256"
	old, err := state.ReadOptional(path)
	if err != nil {
		return nil, err
	}
	previous, err := state.ReadOptional(stamp)
	if err != nil {
		return nil, err
	}
	if previous != nil && !bytes.Equal(previous, digest(old)) {
		return nil, fmt.Errorf("%s changed since the last apply, review it and %s before replacing", path, backup)
	}
	var next []byte
	switch {
	case mode.restore() && previous == nil:
		return nil, errors.New("no managed backup to restore")
	case mode.restore():
		next, err = os.ReadFile(backup)
		if err != nil {
			return nil, fmt.Errorf("read backup: %w", err)
		}
	case agent == config.Claude:
		next, err = patchClaude(old, fmt.Sprintf("http://127.0.0.1:%d/%s", cfg.Port, agent), key, p)
	default:
		next, err = patchCodex(old, fmt.Sprintf("http://127.0.0.1:%d/%s", cfg.Port, agent), key)
	}
	if err != nil {
		return nil, err
	}
	if bytes.Equal(next, old) {
		return nil, nil
	}
	var edits []edit
	if previous == nil {
		existing, err := state.ReadOptional(backup)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return nil, fmt.Errorf("unexpected existing backup %s", backup)
		}
		original := old
		if len(original) == 0 && agent == config.Claude {
			original = []byte("{}")
		}
		edits = append(edits, edit{backup, nil, original})
	}
	return append(edits, edit{path, old, next}, edit{stamp, previous, digest(next)}), nil
}

func LaunchOpenCode(ctx context.Context, cfg config.Config, dir string, args []string) error {
	if !slices.Contains(cfg.Agents, config.OpenCode) {
		return errors.New("enable opencode in agents first")
	}
	key, err := state.ExistingKey(dir)
	if err != nil {
		return err
	}
	for _, arg := range args {
		if arg == "--server" || strings.HasPrefix(arg, "--server=") || strings.HasPrefix(arg, "--standalone") {
			return errors.New("the launcher manages standalone mode")
		}
	}
	cmd := exec.CommandContext(ctx, "opencode", append([]string{"--standalone"}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(name), "OTEL_EXPORTER_OTLP_") || cfg.IsCredentialEnv(name) {
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env,
		fmt.Sprintf("OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:%d/%s", cfg.Port, config.OpenCode),
		"OTEL_EXPORTER_OTLP_HEADERS=x-gateway-key="+key)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("run opencode: %w", err)
	}
	return nil
}
