package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/niradler/agent-telemetry/internal/state"
)

const (
	DefaultPort          = 14320
	DefaultBufferMiB     = 256
	DefaultRetentionDays = 30
	DefaultProxyPort     = 3128
	maxDestinations      = 16
)

type Agent string

const (
	Claude   Agent = "claude"
	Codex    Agent = "codex"
	OpenCode Agent = "opencode"
)

var Agents = []Agent{Claude, Codex, OpenCode}

func (a Agent) ServiceName() string {
	if a == Claude {
		return "claude-code"
	}
	return string(a)
}

type Signal string

const (
	Logs    Signal = "logs"
	Metrics Signal = "metrics"
	Traces  Signal = "traces"
)

var Signals = []Signal{Logs, Metrics, Traces}

type DestinationType string

const (
	SQLite     DestinationType = "sqlite"
	DuckDB     DestinationType = "duckdb"
	OTLP       DestinationType = "otlp"
	ClickHouse DestinationType = "clickhouse"
)

func (t DestinationType) Local() bool { return t == SQLite || t == DuckDB }

type Config struct {
	Version      int               `json:"version"`
	Port         int               `json:"port,omitempty"`
	Agents       []Agent           `json:"agents"`
	Device       string            `json:"device,omitempty"`
	Events       []string          `json:"events,omitempty"`
	Attributes   map[string]string `json:"attributes,omitempty"`
	Keep         []string          `json:"keep,omitempty"`
	Redact       []string          `json:"redact,omitempty"`
	Rules        []Rule            `json:"rules,omitempty"`
	PII          PII               `json:"pii,omitzero"`
	BufferMiB    int               `json:"bufferMiB,omitempty"`
	Proxy        Proxy             `json:"proxy,omitzero"`
	Destinations []Destination     `json:"destinations"`
}

type Proxy struct {
	Port  int      `json:"port,omitempty"`
	Hosts []string `json:"hosts,omitempty"`
}

func (t Proxy) Enabled() bool { return len(t.Hosts) > 0 }

type Rule struct {
	Agent Agent             `json:"agent,omitempty"`
	Event string            `json:"event,omitempty"`
	Add   map[string]string `json:"add,omitempty"`
}

type Destination struct {
	Name          string            `json:"name"`
	Type          DestinationType   `json:"type"`
	Path          string            `json:"path,omitempty"`
	Endpoint      string            `json:"endpoint,omitempty"`
	TokenEnv      string            `json:"tokenEnv,omitempty"`
	User          string            `json:"user,omitempty"`
	PasswordEnv   string            `json:"passwordEnv,omitempty"`
	Signals       []Signal          `json:"signals,omitempty"`
	Agents        []Agent           `json:"agents,omitempty"`
	Events        []string          `json:"events,omitempty"`
	Redact        []string          `json:"redact,omitempty"`
	Attributes    map[string]string `json:"attributes,omitempty"`
	RetentionDays int               `json:"retentionDays,omitempty"`
}

var (
	identifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,95}$`)
	hostname   = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	secretKey  = regexp.MustCompile(`(?i)password|secret|authorization|cookie|api.?key|access.?token|(^|[_.-])token$|bearer|private.?key`)
)

func IsSecretKey(key string) bool { return secretKey.MatchString(key) }

type PII struct {
	Off      []string          `json:"off,omitempty"`
	Patterns map[string]string `json:"patterns,omitempty"`
}

var BuiltinPII = map[string]string{
	"email": `[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`,
	"ip":    `\b(?:\d{1,3}\.){3}\d{1,3}\b|\b(?:[0-9a-fA-F]{1,4}:){7}[0-9a-fA-F]{1,4}\b|\b[0-9a-fA-F]{1,4}(?::[0-9a-fA-F]{1,4})*::[0-9a-fA-F]{1,4}(?::[0-9a-fA-F]{1,4})*\b`,
	"home":  `(?:/Users|/home)/[^/\s"']+|[A-Za-z]:\\Users\\[^\\\s"']+`,
	"token": `\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|github_pat_\w{20,}|sk_(?:live|test)_\w{16,}|glpat-[\w-]{20,}|AIza[\w-]{35}|npm_\w{36}|Bearer\s+\S{16,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})|-----BEGIN [A-Z ]*PRIVATE KEY-----`,
}

type Scrubber struct {
	Name string
	Re   *regexp.Regexp
}

var scrubbers sync.Map

func (p PII) Scrubbers() ([]Scrubber, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	key := string(raw)
	if v, ok := scrubbers.Load(key); ok {
		if s, ok := v.([]Scrubber); ok {
			return s, nil
		}
	}
	all := map[string]string{}
	for name, re := range BuiltinPII {
		if !slices.Contains(p.Off, name) {
			all[name] = re
		}
	}
	maps.Copy(all, p.Patterns)
	out := []Scrubber{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		re, err := regexp.Compile(all[name])
		if err != nil {
			return nil, fmt.Errorf("pii pattern %q: %w", name, err)
		}
		if re.MatchString("") {
			return nil, fmt.Errorf("pii pattern %q matches empty text", name)
		}
		out = append(out, Scrubber{Name: name, Re: re})
	}
	scrubbers.Store(key, out)
	return out, nil
}

func (p PII) validate() error {
	for _, name := range p.Off {
		if _, ok := BuiltinPII[name]; !ok {
			return fmt.Errorf("pii.off: unknown built-in %q", name)
		}
	}
	if len(p.Patterns) > 64 {
		return errors.New("pii.patterns must hold at most 64 patterns")
	}
	for name := range p.Patterns {
		if !identifier.MatchString(name) {
			return fmt.Errorf("pii.patterns: invalid name %q", name)
		}
	}
	_, err := p.Scrubbers()
	return err
}

func Matches[T comparable](list []T, value T) bool {
	return list == nil || slices.Contains(list, value)
}

func validList[T comparable](items, allowed []T) bool {
	if items != nil && len(items) == 0 {
		return false
	}
	for _, item := range items {
		if !slices.Contains(allowed, item) {
			return false
		}
	}
	return true
}

func (d Destination) Key() string {
	sum := sha256.Sum256([]byte(strings.Join([]string{string(d.Type), d.Path, d.Endpoint, d.User, d.TokenEnv, d.PasswordEnv}, "\x00")))
	return fmt.Sprintf("%s-%x", d.Name, sum)
}

func (d Destination) Credential() string {
	if d.TokenEnv != "" {
		return os.Getenv(d.TokenEnv)
	}
	return os.Getenv(d.PasswordEnv)
}

func (c Config) IsCredentialEnv(name string) bool {
	for _, d := range c.Destinations {
		if strings.EqualFold(name, d.TokenEnv) || strings.EqualFold(name, d.PasswordEnv) {
			return true
		}
	}
	return false
}

func (c Config) resolveAttributes(attrs map[string]string) error {
	for key, value := range attrs {
		if !identifier.MatchString(key) || IsSecretKey(key) || len(value) > 256 || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("invalid attribute %q", key)
		}
		name, isEnv := strings.CutPrefix(value, "${env:")
		if !isEnv {
			continue
		}
		name, closed := strings.CutSuffix(name, "}")
		resolved := os.Getenv(name)
		if !closed || !identifier.MatchString(name) || IsSecretKey(name) || c.IsCredentialEnv(name) || resolved == "" || len(resolved) > 256 {
			return fmt.Errorf("attribute %q must reference a set, non-credential environment variable", key)
		}
		attrs[key] = resolved
	}
	return nil
}

func Load(path string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("read config: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("parse config: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return c, errors.New("parse config: trailing data after the JSON object")
	}
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	if c.BufferMiB == 0 {
		c.BufferMiB = DefaultBufferMiB
	}
	if c.Proxy.Enabled() && c.Proxy.Port == 0 {
		c.Proxy.Port = DefaultProxyPort
	}
	if err := c.validate(path); err != nil {
		return c, err
	}
	return c, nil
}

func (c *Config) validate(path string) error {
	for i, a := range c.Agents {
		if slices.Contains(c.Agents[:i], a) {
			return fmt.Errorf("duplicate agent %q", a)
		}
	}
	switch {
	case c.Version != 1:
		return errors.New("version must be 1")
	case c.Port < 1024 || c.Port > 65535:
		return errors.New("port must be between 1024 and 65535")
	case c.BufferMiB < 1 || c.BufferMiB > 65536:
		return errors.New("bufferMiB must be between 1 and 65536")
	case len(c.Agents) == 0 || !validList(c.Agents, Agents):
		return errors.New("agents must list one or more of claude, codex, opencode")
	case len(c.Destinations) == 0 || len(c.Destinations) > maxDestinations:
		return fmt.Errorf("destinations must hold 1 to %d routes", maxDestinations)
	case len(c.Device) > 128:
		return errors.New("device must be at most 128 characters")
	case c.Events != nil && len(c.Events) == 0:
		return errors.New("events must not be empty when set")
	case len(c.Rules) > 64 || len(c.Attributes) > 64 || len(c.Keep) > 256:
		return errors.New("too many enrichment rules or fields")
	}
	if err := errors.Join(c.resolveAttributes(c.Attributes), c.PII.validate(), c.validateProxy()); err != nil {
		return err
	}
	for _, r := range c.Rules {
		if r.Agent != "" && !slices.Contains(c.Agents, r.Agent) {
			return fmt.Errorf("rule agent %q is not enabled", r.Agent)
		}
		if err := c.resolveAttributes(r.Add); err != nil {
			return fmt.Errorf("rule: %w", err)
		}
	}
	seen := map[string]bool{}
	queue := state.QueuePath(state.Dir(path))
	for i := range c.Destinations {
		if err := c.validateDestination(&c.Destinations[i], path, queue, seen); err != nil {
			return fmt.Errorf("destination %d: %w", i+1, err)
		}
	}
	return nil
}

func (c Config) validateProxy() error {
	t := c.Proxy
	switch {
	case !t.Enabled() && t.Port == 0:
		return nil
	case !t.Enabled():
		return errors.New("proxy.port needs proxy.hosts")
	case !slices.Contains(c.Agents, Claude):
		return errors.New("proxy needs the claude agent")
	case t.Port < 1024 || t.Port > 65535 || t.Port == c.Port:
		return errors.New("proxy.port must be between 1024 and 65535 and differ from port")
	case len(t.Hosts) > 32:
		return errors.New("proxy.hosts must hold at most 32 hosts")
	}
	for i, h := range t.Hosts {
		if !hostname.MatchString(h) || slices.Contains(t.Hosts[:i], h) {
			return fmt.Errorf("proxy.hosts: invalid or duplicate host %q", h)
		}
	}
	return nil
}

func (c *Config) validateDestination(d *Destination, path, queue string, seen map[string]bool) error {
	if !identifier.MatchString(d.Name) || seen[d.Name] {
		return fmt.Errorf("name %q is missing, invalid or duplicated", d.Name)
	}
	seen[d.Name] = true
	if !validList(d.Signals, Signals) || !validList(d.Agents, c.Agents) || d.Events != nil && len(d.Events) == 0 {
		return errors.New("signals, agents and events must be nonempty lists of known values")
	}
	if err := c.resolveAttributes(d.Attributes); err != nil {
		return err
	}
	switch d.Type {
	case SQLite, DuckDB:
		return validateLocal(d, path, queue, seen)
	case OTLP, ClickHouse:
		return validateRemote(d)
	}
	return fmt.Errorf("unknown destination type %q", d.Type)
}

func validateLocal(d *Destination, path, queue string, seen map[string]bool) error {
	if d.Path == "" || strings.ContainsAny(d.Path, "?#\x00") || strings.HasPrefix(d.Path, ":") || d.Endpoint != "" || d.RetentionDays < 0 || d.RetentionDays > 36500 {
		return errors.New("local databases need a plain file path and retentionDays from 0 to 36500")
	}
	if d.RetentionDays == 0 {
		d.RetentionDays = DefaultRetentionDays
	}
	if !filepath.IsAbs(d.Path) {
		d.Path = filepath.Join(filepath.Dir(path), d.Path)
	}
	abs, err := filepath.Abs(d.Path)
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}
	d.Path = abs
	key := strings.ToLower(abs)
	if seen[key] || strings.EqualFold(abs, queue) {
		return errors.New("database path is used twice or collides with the queue")
	}
	seen[key] = true
	return nil
}

func validateRemote(d *Destination) error {
	u, err := url.Parse(d.Endpoint)
	loopback := u != nil && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && !loopback {
		return errors.New("use HTTPS or loopback HTTP without credentials, query or fragment")
	}
	if d.Type == ClickHouse && (!identifier.MatchString(d.User) || d.PasswordEnv == "") {
		return errors.New("ClickHouse needs user and passwordEnv")
	}
	if d.Type == OTLP && (d.PasswordEnv != "" || d.User != "") || d.Type == ClickHouse && d.TokenEnv != "" {
		return errors.New("incompatible destination authentication")
	}
	for _, name := range []string{d.TokenEnv, d.PasswordEnv} {
		if name != "" && (!identifier.MatchString(name) || os.Getenv(name) == "") {
			return fmt.Errorf("credential environment variable %s is not set", name)
		}
	}
	return nil
}
