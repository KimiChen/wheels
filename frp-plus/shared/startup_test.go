package shared

import "testing"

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
