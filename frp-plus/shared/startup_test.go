package shared

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadPrivateFileBoundsAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(path, []byte("12345678"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadPrivateFile(path, 8); err != nil || string(got) != "12345678" {
		t.Fatalf("read at limit: %q, %v", got, err)
	}
	if _, err := ReadPrivateFile(path, 7); err == nil {
		t.Fatal("accepted a file over the byte limit")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivateFile(path, 8); err == nil {
		t.Fatal("accepted a secret readable by group and others")
	}
	if _, err := ReadPrivateFile(filepath.Dir(path), 4096); err == nil {
		t.Fatal("accepted a directory")
	}
}

func TestPlainURLRefusesCredentialsQueriesFragmentsAndBadPorts(t *testing.T) {
	for _, raw := range []string{"https://monitor.example.invalid/path", "http://127.0.0.1:7400", "wss://[2001:db8::1]:443/agent/v1/ws"} {
		if _, ok := PlainURL(raw); !ok {
			t.Fatalf("rejected %q", raw)
		}
	}
	for _, raw := range []string{"", "monitor.example.invalid", "mailto:ops@example.invalid", "https://user@monitor.example.invalid", "https://monitor.example.invalid/?q=1", "https://monitor.example.invalid/?", "https://monitor.example.invalid/#top", "https://monitor.example.invalid:0", "https://monitor.example.invalid:65536", "https://:443"} {
		if _, ok := PlainURL(raw); ok {
			t.Fatalf("accepted %q", raw)
		}
	}
}
