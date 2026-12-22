package shared

import (
	"encoding/base64"
	"errors"
	"net"
	"strings"
)

const Version = "0.4.0-p4"

// AgentConfig is the content of frp-plus-agent.toml. The native frpc.toml has
// no field for it, so that file stays valid for the original frpc.
type AgentConfig struct {
	// Enabled is set by whoever loads the file: having the file is the switch.
	Enabled               bool            `json:"-"`
	Endpoint              string          `json:"endpoint,omitempty"`
	Token                 string          `json:"token,omitempty"`
	CAFile                string          `json:"caFile,omitempty"`
	Iface                 string          `json:"iface,omitempty"`
	AllowInsecureLoopback bool            `json:"allowInsecureLoopback,omitempty"`
	PublicIP              *PublicIPConfig `json:"publicIP,omitempty"`
}

// Complete has no defaults to fill. Both files are loaded by the same code,
// which completes what it read.
func (c *AgentConfig) Complete() error { return c.Validate() }

func (c AgentConfig) Validate() error {
	if err := c.PublicIP.Validate(); err != nil {
		return err
	}
	if !c.Enabled {
		return nil
	}
	// The decoder skips line breaks, which would end the header carrying the token.
	raw, err := base64.RawURLEncoding.DecodeString(c.Token)
	if err != nil || strings.ContainsAny(c.Token, "\r\n") || len(raw) < 32 || len(raw) > 256 {
		return errors.New("telemetry token must be base64url with at least 32 bytes")
	}
	if !configPath(c.CAFile, false) {
		return errors.New("invalid telemetry CA file path")
	}
	if len(c.Endpoint) > 4096 {
		return errors.New("telemetry endpoint is too long")
	}
	u, ok := PlainURL(c.Endpoint)
	if !ok || u.Path != "/agent/v1/ws" || u.RawPath != "" {
		return errors.New("telemetry endpoint must identify /agent/v1/ws without userinfo, query or fragment")
	}
	if u.Scheme != "wss" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "ws" || !c.AllowInsecureLoopback || ip == nil || !ip.IsLoopback() {
			return errors.New("telemetry requires wss; explicit development ws is restricted to literal loopback")
		}
	}
	if !bounded(c.Iface, MaxStringBytes, true) {
		return errors.New("invalid telemetry iface")
	}
	return nil
}

// MonitorConfig is the content of frp-plus.toml. The native frps.toml has no
// field for it, so that file stays valid for the original frps.
type MonitorConfig struct {
	// Enabled is set by whoever loads the file: having the file is the switch.
	Enabled               bool    `json:"-"`
	BindAddr              string  `json:"bindAddr,omitempty"`
	BindPort              int     `json:"bindPort,omitempty"`
	ServerID              string  `json:"serverID,omitempty"`
	CertFile              string  `json:"certFile,omitempty"`
	KeyFile               string  `json:"keyFile,omitempty"`
	ReportIntervalSeconds int     `json:"reportIntervalSeconds,omitempty"`
	DatabaseFile          string  `json:"databaseFile,omitempty"`
	RetentionDays         int     `json:"retentionDays,omitempty"`
	HistoryDataPath       string  `json:"historyDataPath,omitempty"`
	GitHubClientID        string  `json:"githubClientID,omitempty"`
	GitHubClientSecret    string  `json:"githubClientSecret,omitempty"`
	GitHubCallbackURL     string  `json:"githubCallbackURL,omitempty"`
	GitHubAdminIDs        []int64 `json:"githubAdminIDs,omitempty"`
	// FRPToken is the login token of the frps in this process, handed over by
	// that frps and never written in this file. A machine that registers itself
	// as a node receives it. Without it no machine can register.
	FRPToken string `json:"-"`
}

func (c *MonitorConfig) Complete() error {
	if !c.Enabled {
		return nil
	}
	if c.BindAddr == "" {
		c.BindAddr = "127.0.0.1"
	}
	if c.BindPort == 0 {
		c.BindPort = 7401
	}
	if c.ServerID == "" {
		c.ServerID = "default"
	}
	if c.ReportIntervalSeconds == 0 {
		c.ReportIntervalSeconds = 1
	}
	if c.RetentionDays == 0 {
		c.RetentionDays = 7
	}
	return c.Validate()
}

func (c MonitorConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	ip := net.ParseIP(c.BindAddr)
	if ip == nil || c.BindPort < 1 || c.BindPort > 65535 {
		return errors.New("invalid monitor bind address or port")
	}
	if !bounded(c.ServerID, 128, false) || c.ReportIntervalSeconds < 1 || c.ReportIntervalSeconds > 3600 {
		return errors.New("invalid monitor serverID or reportIntervalSeconds")
	}
	if !configPath(c.DatabaseFile, true) || !configPath(c.CertFile, false) || !configPath(c.KeyFile, false) {
		return errors.New("invalid monitor database or TLS file path")
	}
	if !configPath(c.HistoryDataPath, c.HistoryDataPath != "") {
		return errors.New("invalid monitor history path")
	}
	if c.HistoryDataPath != "" && (c.RetentionDays < 1 || c.RetentionDays > 365) {
		return errors.New("monitor retentionDays must be 1..365")
	}
	configured := c.GitHubClientID != "" || c.GitHubClientSecret != "" || c.GitHubCallbackURL != "" || len(c.GitHubAdminIDs) > 0
	if configured {
		if !bounded(c.GitHubClientID, 256, false) || c.GitHubClientSecret == "" || len(c.GitHubAdminIDs) == 0 || len(c.GitHubAdminIDs) > 32 {
			return errors.New("GitHub client, secret, callback and numeric administrator IDs are required together")
		}
		if n := len(c.GitHubClientSecret); n < 8 || n > 256 || strings.ContainsAny(c.GitHubClientSecret, "\x00\r\n\t ") {
			return errors.New("invalid GitHub client secret")
		}
		if len(c.GitHubCallbackURL) > 4096 {
			return errors.New("GitHub callback URL is too long")
		}
		u, ok := PlainURL(c.GitHubCallbackURL)
		if !ok || u.RawPath != "" || u.Path != "/api/admin/v1/auth/github/callback" {
			return errors.New("invalid GitHub callback URL")
		}
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "https" && !(u.Scheme == "http" && ip != nil && ip.IsLoopback()) {
			return errors.New("GitHub callback requires HTTPS or literal loopback HTTP")
		}
		seen := make(map[int64]bool, len(c.GitHubAdminIDs))
		for _, id := range c.GitHubAdminIDs {
			if id <= 0 || seen[id] {
				return errors.New("GitHub administrator IDs must be unique positive integers")
			}
			seen[id] = true
		}
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return errors.New("monitor certFile and keyFile must be specified together")
	}
	if !ip.IsLoopback() && c.CertFile == "" {
		return errors.New("non-loopback monitor listener requires TLS")
	}
	return nil
}

func configPath(s string, required bool) bool {
	return (!required || strings.TrimSpace(s) != "") && len(s) <= 4096 && !strings.ContainsAny(s, "\x00\r\n")
}
