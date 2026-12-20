package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/gateway"
	"github.com/niradler/agent-telemetry/internal/state"
)

const record = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1700000000000000000","body":{"stringValue":"private body"},"attributes":[{"key":"event.name","value":{"stringValue":"tool_result"}},{"key":"user.email","value":{"stringValue":"alex@example.org"}},{"key":"prompt","value":{"stringValue":"secret plan"}},{"key":"tool_name","value":{"stringValue":"Bash"}}]}]}]}]}`

type upstream struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.bodies = append(u.bodies, r.Method+" "+r.Host+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
		u.mu.Unlock()
		w.Write([]byte("org-ok"))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) seen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies...)
}

type rig struct {
	proxyURL *url.URL
	caPool   *x509.CertPool
	org      *upstream
	events   string
	ca       *Authority
}

func setup(t *testing.T, hosts []string) rig {
	t.Helper()
	dir := t.TempDir()
	events := filepath.Join(dir, "events.sqlite")
	cfg := config.Config{
		Version: 1, Port: config.DefaultPort, BufferMiB: 8, Agents: []config.Agent{config.Claude},
		Proxy:        config.Proxy{Port: config.DefaultProxyPort, Hosts: hosts},
		Destinations: []config.Destination{{Name: "local", Type: config.SQLite, Path: events, RetentionDays: 30}},
	}
	stateDir := filepath.Join(dir, ".gateway")
	key, err := state.ReceiverKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	g, err := gateway.Start(ctx, cfg, state.QueuePath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); g.Close() })
	receiver := httptest.NewServer(g.Handler(key))
	t.Cleanup(receiver.Close)

	ca, err := LoadAuthority(stateDir, hosts)
	if err != nil {
		t.Fatal(err)
	}
	org := newUpstream(t)
	orgPool := x509.NewCertPool()
	orgPool.AddCert(org.Certificate())
	toOrg := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, org.Listener.Addr().String())
	}
	p := New(cfg, ca, key)
	p.target = receiver.URL + "/claude"
	p.upstream = &http.Transport{DialContext: toOrg, TLSClientConfig: &tls.Config{RootCAs: orgPool}, DisableCompression: true}
	p.dial = toOrg
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	proxyURL, _ := url.Parse(srv.URL)

	pem, err := os.ReadFile(CAPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("CA file is not PEM")
	}
	return rig{proxyURL: proxyURL, caPool: pool, org: org, events: events, ca: ca}
}

func (r rig) client(roots *x509.CertPool) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(r.proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}}
}

func send(t *testing.T, c *http.Client, target string) (int, string, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(record))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer org-token")
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), nil
}

func storedEvents(t *testing.T, path string) []string {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT name, details FROM gateway_events")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, details string
		if err := rows.Scan(&name, &details); err != nil {
			t.Fatal(err)
		}
		out = append(out, name+" "+details)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPinnedHostIsForwardedUnchangedAndCopiedThroughTheFilter(t *testing.T) {
	r := setup(t, []string{"example.com"})
	status, body, err := send(t, r.client(r.caPool), "https://example.com/v1/logs")
	if err != nil || status != http.StatusOK || body != "org-ok" {
		t.Fatalf("org response = %d %q %v", status, body, err)
	}
	seen := r.org.seen()
	if len(seen) != 1 || seen[0] != "POST example.com/v1/logs Bearer org-token "+record {
		t.Fatalf("org did not get the original request: %q", seen)
	}
	var stored []string
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && len(stored) == 0 {
		time.Sleep(50 * time.Millisecond)
		stored = storedEvents(t, r.events)
	}
	if len(stored) != 1 || !strings.HasPrefix(stored[0], "tool_result ") || !strings.Contains(stored[0], "Bash") {
		t.Fatalf("copy not stored: %q", stored)
	}
	for _, leaked := range []string{"private body", "alex@example.org", "secret plan", "org-token"} {
		if strings.Contains(stored[0], leaked) {
			t.Errorf("filtered copy kept %q", leaked)
		}
	}
}

func TestOtherHostsAreTunnelledWithoutDecryption(t *testing.T) {
	r := setup(t, []string{"otlp.example.com"})
	if _, _, err := send(t, r.client(r.caPool), "https://example.com/v1/logs"); err == nil {
		t.Fatal("client trusted the proxy CA for a host that is not listed")
	}
	orgPool := x509.NewCertPool()
	orgPool.AddCert(r.org.Certificate())
	status, body, err := send(t, r.client(orgPool), "https://example.com/v1/logs")
	if err != nil || status != http.StatusOK || body != "org-ok" {
		t.Fatalf("tunnelled response = %d %q %v", status, body, err)
	}
	time.Sleep(300 * time.Millisecond)
	if stored := storedEvents(t, r.events); len(stored) != 0 {
		t.Fatalf("tunnelled traffic was copied: %q", stored)
	}
}

func TestAuthorityCannotSignOtherHosts(t *testing.T) {
	r := setup(t, []string{"example.com"})
	leaf, err := r.ca.leaf("bank.example.net")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: r.caPool, DNSName: "bank.example.net"}); err == nil {
		t.Fatal("a leaf outside proxy.hosts verified against the proxy CA")
	}
	again, err := LoadAuthority(filepath.Dir(r.events)+"/.gateway", []string{"example.com"})
	if err != nil || !again.cert.Equal(r.ca.cert) {
		t.Fatalf("unchanged hosts rotated the CA: %v", err)
	}
	rotated, err := LoadAuthority(filepath.Dir(r.events)+"/.gateway", []string{"example.com", "otlp.example.org"})
	if err != nil || rotated.cert.Equal(r.ca.cert) {
		t.Fatalf("changed hosts kept the old CA: %v", err)
	}
}
