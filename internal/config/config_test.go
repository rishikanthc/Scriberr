package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrecedenceAndSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	key := filepath.Join(dir, "key")
	os.WriteFile(key, []byte("file-secret\n"), 0600)
	os.WriteFile(path, []byte(`{"listen":"127.0.0.1:8001","queue_per_user":5}`), 0600)
	t.Setenv("SCRIBERR_LISTEN", "127.0.0.1:8002")
	t.Setenv("SCRIBERR_ASR_API_KEY", "env-secret")
	c, err := Parse([]string{"--config", path, "--listen", "127.0.0.1:8003", "--asr-key-file", key})
	if err != nil || c.Listen != "127.0.0.1:8003" || c.QueuePerUser != 5 || c.Inference.APIKey != "file-secret" {
		t.Fatal("precedence failed", err)
	}
	os.WriteFile(path, []byte(`{"unknown":true}`), 0600)
	if _, err = Parse([]string{"--config", path}); err == nil {
		t.Fatal("unknown config accepted")
	}
}
func TestInvalidConfiguration(t *testing.T) {
	for _, args := range [][]string{{"--dev", "--listen", "0.0.0.0:8080"}, {"--asr-url", "https://user:secret@example.com"}, {"--max-prepared-bytes", "99999999999"}, {"--queue-global", "0"}, {"--origin", "http://example.com"}} {
		if _, err := Parse(args); err == nil {
			t.Fatal("accepted", args)
		}
	}
}

func TestSingleDashConfigFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"queue_per_user":3}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-config", path}, {"-config=" + path}} {
		c, err := Parse(args)
		if err != nil || c.QueuePerUser != 3 {
			t.Fatal(c.QueuePerUser, err)
		}
	}
}
