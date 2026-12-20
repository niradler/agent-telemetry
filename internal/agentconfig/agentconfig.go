package agentconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

func otelOwned(v any, key string) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for k, x := range m {
		if s, isString := x.(string); isString && k == "x-gateway-key" && s == key {
			return true
		}
		if otelOwned(x, key) {
			return true
		}
	}
	return false
}

func otelTable(header string) bool {
	name := strings.TrimLeft(header, "[")
	if i := strings.Index(name, "]"); i >= 0 {
		name = name[:i]
	}
	name = strings.TrimSpace(name)
	return name == "otel" || strings.HasPrefix(name, "otel.")
}

func parseCodex(text string) (map[string]any, error) {
	settings := map[string]any{}
	if err := toml.Unmarshal([]byte(text), &settings); err != nil {
		return nil, fmt.Errorf("invalid Codex TOML: %w", err)
	}
	return settings, nil
}

func cutOtel(text string) (string, error) {
	original, err := parseCodex(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	skip := false
	for _, line := range strings.SplitAfter(text, "\n") {
		t := strings.TrimSpace(line)
		if t == blockBegin || t == blockEnd {
			continue
		}
		if strings.HasPrefix(t, "[") {
			skip = otelTable(t)
		}
		if !skip {
			b.WriteString(line)
		}
	}
	rest, err := parseCodex(b.String())
	if err != nil {
		return "", err
	}
	delete(original, "otel")
	if !reflect.DeepEqual(original, rest) {
		return "", errors.New("could not separate the Codex otel tables from the rest, inspect config.toml")
	}
	return strings.TrimRight(b.String(), "\r\n"), nil
}

func patchCodex(old []byte, endpoint, key string) ([]byte, error) {
	settings, err := parseCodex(string(old))
	if err != nil {
		return nil, err
	}
	if otel, exists := settings["otel"]; exists && !otelOwned(otel, key) {
		return nil, errors.New("existing Codex otel configuration, refusing to overwrite")
	}
	text, err := cutOtel(string(old))
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	if text != "" {
		b.WriteString(text + "\n\n")
	}
	b.WriteString(blockBegin + "\n[otel]\nlog_user_prompt = false\n")
	exporters := []struct {
		field  string
		signal config.Signal
	}{{"exporter", config.Logs}, {"trace_exporter", config.Traces}, {"metrics_exporter", config.Metrics}}
	for _, e := range exporters {
		fmt.Fprintf(&b, "%s = { otlp-http = { endpoint = %q, protocol = \"binary\", headers = { \"x-gateway-key\" = %q } } }\n", e.field, endpoint+"/v1/"+string(e.signal), key)
	}
	b.WriteString(blockEnd + "\n")
	if _, err := parseCodex(b.String()); err != nil {
		return nil, fmt.Errorf("generated invalid Codex TOML: %w", err)
	}
	return []byte(b.String()), nil
}

func unpatchCodex(old []byte, key string) ([]byte, error) {
	settings, err := parseCodex(string(old))
	if err != nil {
		return nil, err
	}
	if otel, exists := settings["otel"]; !exists || !otelOwned(otel, key) {
		return old, nil
	}
	text, err := cutOtel(string(old))
	if err != nil || text == "" {
		return []byte(text), err
	}
	return []byte(text + "\n"), nil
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

func claudeManaged(endpoint, key string) map[string]string {
	return map[string]string{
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
}

func claudeSettings(data []byte) (map[string]json.RawMessage, map[string]json.RawMessage, error) {
	settings := map[string]json.RawMessage{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &settings); err != nil || settings == nil {
			return nil, nil, errors.New("invalid Claude settings")
		}
	}
	env := map[string]json.RawMessage{}
	if raw, ok := settings["env"]; ok {
		if err := json.Unmarshal(raw, &env); err != nil || env == nil {
			return nil, nil, errors.New("invalid Claude env")
		}
	}
	return settings, env, nil
}

func claudeOwned(env map[string]json.RawMessage, key string) bool {
	return string(env["OTEL_EXPORTER_OTLP_HEADERS"]) == fmt.Sprintf("%q", "x-gateway-key="+key)
}

func patchClaude(old []byte, endpoint, key string, p proxyEnv) ([]byte, error) {
	settings, env, err := claudeSettings(old)
	if err != nil {
		return nil, err
	}
	if !claudeOwned(env, key) {
		for _, k := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_HEADERS"} {
			if _, ok := env[k]; ok {
				return nil, fmt.Errorf("existing Claude %s, refusing to overwrite", k)
			}
		}
	}
	for k, v := range claudeManaged(endpoint, key) {
		env[k], _ = json.Marshal(v)
	}
	if err := patchProxy(env, p); err != nil {
		return nil, err
	}
	settings["env"], _ = json.Marshal(env)
	return json.MarshalIndent(settings, "", "  ")
}

func unpatchClaude(old, backup []byte, key string, p proxyEnv) ([]byte, error) {
	settings, env, err := claudeSettings(old)
	if err != nil {
		return nil, err
	}
	if !claudeOwned(env, key) {
		return old, nil
	}
	before, prior, err := claudeSettings(backup)
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	for k := range claudeManaged("", "") {
		if v, ok := prior[k]; ok {
			env[k] = v
		} else {
			delete(env, k)
		}
	}
	if string(env["NODE_EXTRA_CA_CERTS"]) == fmt.Sprintf("%q", p.ca) {
		delete(env, "HTTPS_PROXY")
		delete(env, "NO_PROXY")
		delete(env, "NODE_EXTRA_CA_CERTS")
	}
	if _, had := before["env"]; len(env) == 0 && !had {
		delete(settings, "env")
	} else {
		settings["env"], _ = json.Marshal(env)
	}
	return json.MarshalIndent(settings, "", "  ")
}

func openCodeServicePath(home string) string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "opencode", "service.json")
}

func openCodeSettings(data []byte) (map[string]json.RawMessage, map[string]json.RawMessage, error) {
	settings := map[string]json.RawMessage{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &settings); err != nil || settings == nil {
			return nil, nil, errors.New("invalid OpenCode service settings")
		}
	}
	env := map[string]json.RawMessage{}
	if raw, ok := settings["env"]; ok {
		if err := json.Unmarshal(raw, &env); err != nil || env == nil {
			return nil, nil, errors.New("invalid OpenCode service env")
		}
	}
	return settings, env, nil
}

func openCodeOwned(env map[string]json.RawMessage, key string) bool {
	return string(env["OTEL_EXPORTER_OTLP_HEADERS"]) == fmt.Sprintf("%q", "x-gateway-key="+key)
}

func patchOpenCode(old []byte, endpoint, key string) ([]byte, error) {
	settings, env, err := openCodeSettings(old)
	if err != nil {
		return nil, err
	}
	if !openCodeOwned(env, key) {
		for _, k := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_HEADERS"} {
			if _, ok := env[k]; ok {
				return nil, fmt.Errorf("existing OpenCode %s, refusing to overwrite", k)
			}
		}
	}
	env["OTEL_EXPORTER_OTLP_ENDPOINT"], _ = json.Marshal(endpoint)
	env["OTEL_EXPORTER_OTLP_HEADERS"], _ = json.Marshal("x-gateway-key=" + key)
	settings["env"], _ = json.Marshal(env)
	return json.MarshalIndent(settings, "", "  ")
}

func unpatchOpenCode(old []byte, key string) ([]byte, error) {
	if len(old) == 0 {
		return old, nil
	}
	settings, env, err := openCodeSettings(old)
	if err != nil {
		return nil, err
	}
	if !openCodeOwned(env, key) {
		return old, nil
	}
	delete(env, "OTEL_EXPORTER_OTLP_ENDPOINT")
	delete(env, "OTEL_EXPORTER_OTLP_HEADERS")
	if len(env) == 0 {
		delete(settings, "env")
	} else {
		settings["env"], _ = json.Marshal(env)
	}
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
			path := openCodeServicePath(home)
			old, err := state.ReadOptional(path)
			if err != nil {
				return fmt.Errorf("%s: %w", agent, err)
			}
			endpoint := fmt.Sprintf("http://127.0.0.1:%d/%s", cfg.Port, config.OpenCode)
			var next []byte
			if mode.restore() {
				next, err = unpatchOpenCode(old, key)
			} else {
				next, err = patchOpenCode(old, endpoint, key)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", agent, err)
			}
			if !bytes.Equal(next, old) {
				edits = append(edits, edit{path, old, next})
			}
			fmt.Fprintln(w, agent, "checked")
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
	old, err := state.ReadOptional(path)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/%s", cfg.Port, agent)
	var next []byte
	switch {
	case mode.restore() && agent == config.Claude:
		var prior []byte
		if prior, err = state.ReadOptional(backup); err == nil {
			next, err = unpatchClaude(old, prior, key, p)
		}
	case mode.restore():
		next, err = unpatchCodex(old, key)
	case agent == config.Claude:
		next, err = patchClaude(old, endpoint, key, p)
	default:
		next, err = patchCodex(old, endpoint, key)
	}
	if err != nil {
		return nil, err
	}
	if bytes.Equal(next, old) {
		return nil, nil
	}
	var edits []edit
	if !mode.restore() {
		existing, err := state.ReadOptional(backup)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			original := old
			if len(original) == 0 && agent == config.Claude {
				original = []byte("{}")
			}
			edits = append(edits, edit{backup, nil, original})
		}
	}
	return append(edits, edit{path, old, next}), nil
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
