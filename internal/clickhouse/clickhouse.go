package clickhouse

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

var client = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type Target struct {
	Endpoint string
	User     string
	Password string
}

func (t Target) InsertJSONRows(ctx context.Context, table string, rows []byte) error {
	body := append([]byte("INSERT INTO "+table+" FORMAT JSONEachRow\n"), rows...)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.Endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build ClickHouse request: %w", err)
	}
	req.Header.Set("X-ClickHouse-User", t.User)
	req.Header.Set("X-ClickHouse-Key", t.Password)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("insert into %s: %w", table, err)
	}
	defer resp.Body.Close()
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return fmt.Errorf("read ClickHouse reply: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("insert into %s refused with HTTP %d, check the schema and grants", table, resp.StatusCode)
	}
	if len(bytes.TrimSpace(reply)) > 0 {
		return fmt.Errorf("insert into %s returned an unexpected reply", table)
	}
	return nil
}
