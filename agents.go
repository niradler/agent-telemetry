package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

func privateWrite(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gateway-*")
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func readOptional(path string) ([]byte, error) {
	data, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return nil, nil
	}
	return data, e
}
func token(dir string) (string, error) {
	path := filepath.Join(dir, "receiver.key")
	data, e := readOptional(path)
	if e != nil {
		return "", e
	}
	if data == nil {
		v := rand.Text()
		return v, privateWrite(path, []byte(v))
	}
	if len(data) < 24 || !identifier.MatchString("k"+string(data)) {
		return "", errors.New("invalid receiver key")
	}
	return string(data), nil
}

const begin = "# BEGIN agent-telemetry gateway"
const end = "# END agent-telemetry gateway"

func patchCodex(old []byte, endpoint, key string) ([]byte, error) {
	text := string(old)
	if pre, tail, found := strings.Cut(text, begin); found {
		_, post, ok := strings.Cut(tail, end)
		if !ok || strings.TrimSpace(post) != "" {
			return nil, errors.New("edited Codex managed block, inspect before applying")
		}
		text = pre
	}
	var settings map[string]any
	if toml.Unmarshal([]byte(text), &settings) != nil {
		return nil, errors.New("invalid Codex TOML")
	}
	if _, exists := settings["otel"]; exists {
		return nil, errors.New("existing Codex otel configuration, refusing to overwrite")
	}
	text = strings.TrimRight(text, "\r\n") + "\n\n" + begin + "\n[otel]\nlog_user_prompt = false\n"
	for i, signal := range []string{"logs", "traces", "metrics"} {
		field := []string{"exporter", "trace_exporter", "metrics_exporter"}[i]
		text += fmt.Sprintf("%s = { otlp-http = { endpoint = %q, protocol = \"binary\", headers = { \"x-gateway-key\" = %q } } }\n", field, endpoint+"/v1/"+signal, key)
	}
	text += end + "\n"
	if toml.Unmarshal([]byte(text), &settings) != nil {
		return nil, errors.New("invalid generated TOML")
	}
	return []byte(text), nil
}
func patchClaude(old []byte, endpoint, key string) ([]byte, error) {
	settings := map[string]json.RawMessage{}
	if len(old) > 0 && (json.Unmarshal(old, &settings) != nil || settings == nil) {
		return nil, errors.New("invalid Claude settings")
	}
	env := map[string]json.RawMessage{}
	if data, ok := settings["env"]; ok && (json.Unmarshal(data, &env) != nil || env == nil) {
		return nil, errors.New("invalid Claude env")
	}
	for k, v := range env {
		if strings.HasPrefix(k, "OTEL_EXPORTER_OTLP_") && strings.HasSuffix(k, "ENDPOINT") && string(v) != fmt.Sprintf("%q", endpoint) {
			return nil, errors.New("existing Claude endpoint, refusing to overwrite")
		}
		if strings.HasPrefix(k, "OTEL_EXPORTER_OTLP_") && strings.HasSuffix(k, "HEADERS") && string(v) != fmt.Sprintf("%q", "x-gateway-key="+key) {
			return nil, errors.New("existing Claude headers, refusing to overwrite")
		}
	}
	for k, v := range map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": endpoint, "OTEL_EXPORTER_OTLP_HEADERS": "x-gateway-key=" + key,
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf", "OTEL_LOGS_EXPORTER": "otlp", "OTEL_METRICS_EXPORTER": "otlp", "OTEL_TRACES_EXPORTER": "otlp",
		"CLAUDE_CODE_ENABLE_TELEMETRY": "1", "CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1", "OTEL_LOG_USER_PROMPTS": "0", "OTEL_LOG_TOOL_DETAILS": "0",
	} {
		env[k], _ = json.Marshal(v)
	}
	settings["env"], _ = json.Marshal(env)
	return json.MarshalIndent(settings, "", "  ")
}

type edit struct {
	path      string
	old, next []byte
}

func configure(c Config, dir string, dry, restore bool) error {
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	key := "dry-run"
	if !dry && !restore {
		key, e = token(dir)
		if e != nil {
			return e
		}
	} else if b, _ := readOptional(filepath.Join(dir, "receiver.key")); b != nil {
		key = string(b)
	}
	var edits []edit
	for _, agent := range c.Agents {
		if agent == "opencode" {
			fmt.Println("opencode uses the agent-telemetry opencode launcher, no shared service changes")
			continue
		}
		root, file := "CLAUDE_CONFIG_DIR", "settings.json"
		if agent == "codex" {
			root, file = "CODEX_HOME", "config.toml"
		}
		base := os.Getenv(root)
		if base == "" {
			base = filepath.Join(home, "."+agent)
		}
		path := filepath.Join(base, file)
		old, err := readOptional(path)
		if err != nil {
			return err
		}
		backup := path + ".gateway.bak"
		stamp := path + ".gateway.sha256"
		previous, err := readOptional(stamp)
		if err != nil {
			return err
		}
		if previous != nil && !bytes.Equal(previous, []byte(fmt.Sprintf("%x", sha256.Sum256(old)))) {
			return errors.New("agent settings changed since apply, review before replacing")
		}
		var next []byte
		if restore {
			if previous == nil {
				return errors.New("no managed backup")
			}
			next, err = os.ReadFile(backup)
		} else {
			endpoint := fmt.Sprintf("http://127.0.0.1:%d/%s", c.Port, agent)
			if agent == "claude" {
				next, err = patchClaude(old, endpoint, key)
			} else {
				next, err = patchCodex(old, endpoint, key)
			}
		}
		if err != nil {
			return err
		}
		if !bytes.Equal(next, old) {
			if previous == nil {
				if b, err := readOptional(backup); err != nil || b != nil {
					return errors.New("unexpected existing backup")
				}
				original := old
				if len(original) == 0 && agent == "claude" {
					original = []byte("{}")
				}
				edits = append(edits, edit{backup, nil, original})
			}
			edits = append(edits, edit{path, old, next}, edit{stamp, previous, []byte(fmt.Sprintf("%x", sha256.Sum256(next)))})
		}
		fmt.Println(agent, "checked")
	}
	if dry {
		return nil
	}
	for _, ed := range edits {
		current, err := readOptional(ed.path)
		if err != nil || !bytes.Equal(current, ed.old) {
			return errors.New("concurrent edit detected")
		}
		if err := privateWrite(ed.path, ed.next); err != nil {
			return err
		}
	}
	return nil
}
