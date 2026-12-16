// Package overview merges the public snapshots of several regional monitors
// into one read-only view served through the unchanged public web application.
package overview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	defaultBindAddr     = "127.0.0.1"
	defaultBindPort     = 7402
	defaultPushSeconds  = 2
	defaultStaleSeconds = 10

	// The browser reconnects when no snapshot arrives for ten seconds, so the
	// push interval must stay clearly below that watchdog.
	maxPushSeconds = 8

	maxRegions     = 64
	maxRegionID    = 999
	maxNameBytes   = 128
	maxConfigBytes = 1 << 20
)

// Config is the complete start-up configuration. It is a standalone JSON file
// with the camelCase field style of the native FRP configuration; unknown
// fields are rejected.
type Config struct {
	BindAddr            string         `json:"bindAddr"`
	BindPort            int            `json:"bindPort"`
	CertFile            string         `json:"certFile"`
	KeyFile             string         `json:"keyFile"`
	PushIntervalSeconds int            `json:"pushIntervalSeconds"`
	StaleAfterSeconds   int            `json:"staleAfterSeconds"`
	Regions             []RegionConfig `json:"regions"`
}

// RegionConfig describes one regional monitor. ID becomes both the prefix of
// every node ID from that monitor and the group ID shown by the browser, so it
// must never be reassigned to another region.
type RegionConfig struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	CAFile   string `json:"caFile"`
	AdminURL string `json:"adminURL"`
}

// LoadConfig reads and validates a configuration file.
func LoadConfig(path string) (Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open configuration: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Config{}, fmt.Errorf("open configuration: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Config{}, errors.New("configuration must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return Config{}, fmt.Errorf("read configuration: %w", err)
	}
	if len(data) > maxConfigBytes {
		return Config{}, errors.New("configuration exceeds 1 MiB")
	}
	return ParseConfig(data)
}

// ParseConfig decodes one JSON document, applies defaults and validates it.
func ParseConfig(data []byte) (Config, error) {
	var cfg Config
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse configuration: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Config{}, errors.New("parse configuration: trailing data after the document")
	}
	if err := cfg.normalize(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// normalize fills defaults and rejects every value the service cannot honour.
// It is idempotent, so Start can call it again on a caller-built Config.
func (c *Config) normalize() error {
	if c.BindAddr == "" {
		c.BindAddr = defaultBindAddr
	}
	if c.BindPort == 0 {
		c.BindPort = defaultBindPort
	}
	if c.PushIntervalSeconds == 0 {
		c.PushIntervalSeconds = defaultPushSeconds
	}
	if c.StaleAfterSeconds == 0 {
		c.StaleAfterSeconds = defaultStaleSeconds
	}
	ip := net.ParseIP(c.BindAddr)
	if ip == nil {
		return errors.New("bindAddr must be an IP address")
	}
	if c.BindPort < 1 || c.BindPort > 65535 {
		return errors.New("bindPort must be 1-65535")
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return errors.New("certFile and keyFile must be configured together")
	}
	// The pages carry no login of their own; a listener reachable from other
	// hosts must at least be encrypted, as the regional monitors require.
	if !ip.IsLoopback() && c.CertFile == "" {
		return errors.New("a non-loopback bindAddr requires certFile and keyFile")
	}
	if c.PushIntervalSeconds < 1 || c.PushIntervalSeconds > maxPushSeconds {
		return fmt.Errorf("pushIntervalSeconds must be 1-%d", maxPushSeconds)
	}
	if c.StaleAfterSeconds < 5 || c.StaleAfterSeconds > 300 {
		return errors.New("staleAfterSeconds must be 5-300")
	}
	if c.StaleAfterSeconds <= c.PushIntervalSeconds {
		return errors.New("staleAfterSeconds must exceed pushIntervalSeconds")
	}
	if len(c.Regions) == 0 || len(c.Regions) > maxRegions {
		return fmt.Errorf("regions must list 1-%d entries", maxRegions)
	}
	ids := make(map[int]struct{}, len(c.Regions))
	names := make(map[string]struct{}, len(c.Regions))
	endpoints := make(map[string]struct{}, len(c.Regions))
	for i := range c.Regions {
		region := &c.Regions[i]
		if region.ID < 1 || region.ID > maxRegionID {
			return fmt.Errorf("regions[%d].id must be 1-%d", i, maxRegionID)
		}
		if _, exists := ids[region.ID]; exists {
			return fmt.Errorf("regions[%d].id %d is duplicated", i, region.ID)
		}
		ids[region.ID] = struct{}{}

		region.Name = strings.TrimSpace(region.Name)
		if !validName(region.Name) {
			return fmt.Errorf("regions[%d].name must be 1-%d bytes of text without control characters", i, maxNameBytes)
		}
		if _, exists := names[region.Name]; exists {
			return fmt.Errorf("regions[%d].name is duplicated", i)
		}
		names[region.Name] = struct{}{}

		endpoint, err := parseURL(region.Endpoint, false)
		if err != nil {
			return fmt.Errorf("regions[%d].endpoint %w", i, err)
		}
		region.Endpoint = endpoint
		if _, exists := endpoints[endpoint]; exists {
			return fmt.Errorf("regions[%d].endpoint is duplicated", i)
		}
		endpoints[endpoint] = struct{}{}

		if region.AdminURL != "" {
			admin, err := parseURL(region.AdminURL, true)
			if err != nil {
				return fmt.Errorf("regions[%d].adminURL %w", i, err)
			}
			region.AdminURL = admin
		}
	}
	return nil
}

func validName(name string) bool {
	if name == "" || len(name) > maxNameBytes || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// parseURL accepts HTTPS, or plain HTTP only towards a literal loopback
// address (a monitor on the same host, or a local test). Credentials, queries
// and fragments are refused so a URL can be logged and rendered as a link.
func parseURL(raw string, allowPath bool) (string, error) {
	if raw == "" {
		return "", errors.New("is required")
	}
	if strings.ContainsAny(raw, "?#") {
		return "", errors.New("must not contain a query or fragment")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" {
		return "", errors.New("must be an absolute http(s) URL")
	}
	if u.User != nil {
		return "", errors.New("must not contain credentials")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
			return "", errors.New("may use http only with a literal loopback address")
		}
	default:
		return "", errors.New("must be an absolute http(s) URL")
	}
	host := strings.ToLower(u.Host)
	if !allowPath {
		if u.Path != "" && u.Path != "/" {
			return "", errors.New("must not contain a path")
		}
		return u.Scheme + "://" + host, nil
	}
	return u.Scheme + "://" + host + u.EscapedPath(), nil
}
