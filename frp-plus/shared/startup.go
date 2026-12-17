package shared

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
)

// ReadPrivateFile reads a secret of at most limit bytes once at startup. The
// mode check is a deployment self-check: a secret that group or others can
// read is a mistake worth refusing to start on.
func ReadPrivateFile(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("private file unavailable")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm() != 0600 {
		return nil, errors.New("private file must have mode 0600")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil, errors.New("private file too large")
	}
	return data, nil
}

// ClientTLS returns the TLS settings for dialing a monitor. With caFile only
// that CA is trusted: merging the system roots would let any public CA
// impersonate a monitor that runs on a private one.
func ClientTLS(caFile string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile == "" {
		return config, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read caFile: %w", err)
	}
	config.RootCAs = x509.NewCertPool()
	if !config.RootCAs.AppendCertsFromPEM(pem) {
		return nil, errors.New("caFile contains no PEM certificate")
	}
	return config, nil
}

// PlainURL parses a configured absolute URL. Credentials, a query or a
// fragment are refused, so the URL can be logged and shown as it is, and a
// port must be in range.
func PlainURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return nil, false
		}
	}
	return u, true
}
