package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Config struct {
	Version      int
	Port         int
	Agents       []string
	Device       string
	Events       []string
	Attributes   map[string]string
	Keep         []string
	Redact       []string
	Rules        []Rule
	BufferMiB    int
	Destinations []Destination
}
type Rule struct {
	Agent, Event string
	Add          map[string]string
}
type Destination struct {
	Name, Type, Path, Endpoint, TokenEnv, User, PasswordEnv string
	Signals, Agents, Events, Redact                         []string
	Attributes                                              map[string]string
	RetentionDays                                           int
}

var identifier = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_.-]{0,95}$")
var secretKey = regexp.MustCompile("(?i)password|secret|authorization|cookie|api.?key|access.?token|(^|[_.-])token$|bearer|private.?key")

func validList(items, allowed []string) bool {
	if items != nil && len(items) == 0 {
		return false
	}
	for _, s := range items {
		if !slices.Contains(allowed, s) {
			return false
		}
	}
	return true
}
func matches(list []string, value string) bool { return list == nil || slices.Contains(list, value) }
func (c Config) validAttributes(attrs map[string]string) bool {
	for key, v := range attrs {
		if !identifier.MatchString(key) || secretKey.MatchString(key) || len(v) > 256 || strings.ContainsAny(v, "\r\n") {
			return false
		}
		if strings.HasPrefix(v, "${env:") {
			name := strings.TrimSuffix(strings.TrimPrefix(v, "${env:"), "}")
			if !identifier.MatchString(name) || secretKey.MatchString(name) || !strings.HasSuffix(v, "}") || os.Getenv(name) == "" || len(os.Getenv(name)) > 256 {
				return false
			}
			for _, destination := range c.Destinations {
				if strings.EqualFold(name, destination.TokenEnv) || strings.EqualFold(name, destination.PasswordEnv) {
					return false
				}
			}
			attrs[key] = os.Getenv(name)
		}
	}
	return true
}
func load(path string) (Config, error) {
	var c Config
	b, e := os.ReadFile(path)
	if e != nil {
		return c, e
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return c, errors.New("invalid JSON or unknown configuration field")
	}
	if c.Port == 0 {
		c.Port = 14320
	}
	if c.BufferMiB == 0 {
		c.BufferMiB = 256
	}
	agents := []string{"claude", "codex", "opencode"}
	for i, a := range c.Agents {
		if slices.Contains(c.Agents[:i], a) {
			return c, errors.New("duplicate agent")
		}
	}
	if len(c.Rules) > 64 || len(c.Attributes) > 64 || len(c.Keep) > 256 {
		return c, errors.New("too many enrichment rules or fields")
	}
	if c.Version != 1 || c.Port < 1024 || c.Port > 65535 || c.BufferMiB < 1 || c.BufferMiB > 65536 || len(c.Agents) == 0 || !validList(c.Agents, agents) || len(c.Destinations) == 0 || len(c.Destinations) > 16 || !c.validAttributes(c.Attributes) || len(c.Device) > 128 || c.Events != nil && len(c.Events) == 0 {
		return c, errors.New("invalid version, agents, port, attributes, events, buffer or destination count")
	}
	for _, r := range c.Rules {
		if r.Agent != "" && !slices.Contains(c.Agents, r.Agent) || !c.validAttributes(r.Add) {
			return c, errors.New("invalid enrichment rule")
		}
	}
	seen := map[string]bool{}
	for i := range c.Destinations {
		d := &c.Destinations[i]
		if !identifier.MatchString(d.Name) || seen[d.Name] || !validList(d.Signals, []string{"logs", "metrics", "traces"}) || !validList(d.Agents, c.Agents) || !c.validAttributes(d.Attributes) || d.Events != nil && len(d.Events) == 0 {
			return c, fmt.Errorf("invalid route %d", i+1)
		}
		seen[d.Name] = true
		switch d.Type {
		case "sqlite", "duckdb":
			if d.Path == "" || strings.ContainsAny(d.Path, "?#\x00") || strings.HasPrefix(d.Path, ":") || d.Endpoint != "" || d.RetentionDays < 0 || d.RetentionDays > 36500 {
				return c, errors.New("invalid local destination")
			}
			if d.RetentionDays == 0 {
				d.RetentionDays = 30
			}
			if !filepath.IsAbs(d.Path) {
				d.Path = filepath.Join(filepath.Dir(path), d.Path)
			}
			d.Path, e = filepath.Abs(d.Path)
			if e != nil {
				return c, e
			}
			key := strings.ToLower(d.Path)
			if seen[key] || strings.EqualFold(d.Path, filepath.Join(filepath.Dir(path), ".gateway", "queue.sqlite")) {
				return c, errors.New("duplicate database path")
			}
			seen[key] = true
		case "otlp", "clickhouse":
			u, err := url.Parse(d.Endpoint)
			if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
				return c, errors.New("use HTTPS or loopback HTTP without credentials, query or fragment")
			}
			if d.Type == "clickhouse" && (!identifier.MatchString(d.User) || d.PasswordEnv == "") {
				return c, errors.New("ClickHouse needs user and passwordEnv")
			}
			if d.Type == "otlp" && (d.PasswordEnv != "" || d.User != "") || d.Type == "clickhouse" && d.TokenEnv != "" {
				return c, errors.New("incompatible destination authentication")
			}
			for _, k := range []string{d.TokenEnv, d.PasswordEnv} {
				if k != "" && (!identifier.MatchString(k) || os.Getenv(k) == "") {
					return c, errors.New("missing destination credential environment variable")
				}
			}
		default:
			return c, errors.New("unknown destination type")
		}
	}
	return c, nil
}

// Keep pending deliveries bound to their original target across config changes.
func (d Destination) key() string {
	return fmt.Sprintf("%s-%x", d.Name, sha256.Sum256([]byte(strings.Join([]string{d.Type, d.Path, d.Endpoint, d.User, d.TokenEnv, d.PasswordEnv}, "\x00"))))
}
