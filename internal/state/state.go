package state

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

var ErrNoReceiverKey = errors.New("no receiver key, run apply and start the gateway first")

var validKey = regexp.MustCompile(`^[A-Za-z0-9_.-]{24,95}$`)

func Dir(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), ".gateway")
}

func QueuePath(dir string) string { return filepath.Join(dir, "queue.sqlite") }

func LogPath(dir string) string { return filepath.Join(dir, "gateway.log") }

func LockPath(dir string) string { return filepath.Join(dir, "gateway.lock") }

func LiveSincePath(dir string) string { return filepath.Join(dir, "live-since.json") }

func HistorySentPath(dir string) string { return filepath.Join(dir, "history-sent.json") }

func keyPath(dir string) string { return filepath.Join(dir, "receiver.key") }

func WriteFile(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gateway-*")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

func ReadOptional(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

func ExistingKey(dir string) (string, error) {
	data, err := ReadOptional(keyPath(dir))
	if err != nil {
		return "", err
	}
	if data == nil {
		return "", ErrNoReceiverKey
	}
	if !validKey.Match(data) {
		return "", errors.New("invalid receiver key")
	}
	return string(data), nil
}

func ReceiverKey(dir string) (string, error) {
	key, err := ExistingKey(dir)
	if !errors.Is(err, ErrNoReceiverKey) {
		return key, err
	}
	key = rand.Text()
	return key, WriteFile(keyPath(dir), []byte(key))
}
