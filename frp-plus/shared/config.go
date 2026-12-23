package shared

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"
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
	Forwards              []ForwardConfig `json:"forwards,omitempty"`
}

// ForwardConfig passes ports of this machine on to the next hop of a line. The
// port number stays the same on every hop.
type ForwardConfig struct {
	// Listen is an address of this machine, empty for all of them.
	Listen string `json:"listen,omitempty"`
	Target string `json:"target,omitempty"`
	Ports  []int  `json:"ports,omitempty"`
	// Check is the control port of the frps at the end of the line. With it the
	// line is watched from here; the hops that follow have to forward it.
	Check int `json:"check,omitempty"`
}

func validateForwards(forwards []ForwardConfig) error {
	seen := map[int]bool{}
	for _, f := range forwards {
		if f.Listen != "" && net.ParseIP(f.Listen) == nil {
			return errors.New("listen of a forward must be an IP address of this machine")
		}
		if !ValidHost(f.Target) {
			return errors.New("target of a forward must be a host name or an IP address without a port")
		}
		if f.Check < 0 || f.Check > 65535 {
			return fmt.Errorf("check of the forward to %s must be a port", f.Target)
		}
		if len(f.Ports) == 0 {
			return fmt.Errorf("the forward to %s has no ports", f.Target)
		}
		for _, port := range f.Ports {
			if port < 1 || port > 65535 || seen[port] {
				return fmt.Errorf("forwarded port %d is invalid or repeated", port)
			}
			seen[port] = true
		}
	}
	if len(seen) > MaxForwards {
		return fmt.Errorf("at most %d ports can be forwarded", MaxForwards)
	}
	return nil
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
	if err := validateForwards(c.Forwards); err != nil {
		return err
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

// MonitorConfig is the content of frp-plus-overview.toml.
type MonitorConfig struct {
	BindAddr              string `json:"bindAddr,omitempty"`
	BindPort              int    `json:"bindPort,omitempty"`
	CertFile              string `json:"certFile,omitempty"`
	KeyFile               string `json:"keyFile,omitempty"`
	ReportIntervalSeconds int    `json:"reportIntervalSeconds,omitempty"`
	// Timezone is the calendar of the daily traffic and of the monthly plan
	// reset for every node, wherever the node or this machine stands.
	Timezone           string  `json:"timezone,omitempty"`
	DatabaseFile       string  `json:"databaseFile,omitempty"`
	RetentionDays      int     `json:"retentionDays,omitempty"`
	HistoryDataPath    string  `json:"historyDataPath,omitempty"`
	GitHubClientID     string  `json:"githubClientID,omitempty"`
	GitHubClientSecret string  `json:"githubClientSecret,omitempty"`
	GitHubCallbackURL  string  `json:"githubCallbackURL,omitempty"`
	GitHubAdminIDs     []int64 `json:"githubAdminIDs,omitempty"`
	// ShadowsocksPassword is the key the admin page writes into the tunnels it
	// generates, the same for every node. This program does not use it.
	ShadowsocksPassword string         `json:"shadowsocksPassword,omitempty"`
	Regions             []RegionConfig `json:"regions,omitempty"`
	Lines               []LineConfig   `json:"lines,omitempty"`
}

// RegionConfig describes the frps of one region. This program never connects
// to it: the values go to the machines that register as nodes of the region.
type RegionConfig struct {
	// ID is stored with every node of the region and must stay the same.
	ID string `json:"id,omitempty"`
	// Number is the digit of the region in the public ports of its nodes:
	// 21070 to 21079 belong to node 7 of region 1. The admin page derives the
	// ports from it; nothing refuses a tunnel that uses another one.
	Number int    `json:"number,omitempty"`
	Name   string `json:"name,omitempty"`
	// ServerAddr, ServerPort and Token are what a frpc.toml needs to sign in.
	ServerAddr string `json:"serverAddr,omitempty"`
	ServerPort int    `json:"serverPort,omitempty"`
	Token      string `json:"token,omitempty"`
}

// A region number is one digit.
const maxRegions = 9

// RelayRegion stands in the place of a region for the machines that belong to
// none: they pass ports on for the lines and sign in to no frps.
const RelayRegion = "relay"

var regionID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func ValidRegionID(id string) bool { return regionID.MatchString(id) }

func (r RegionConfig) validate() error {
	if !ValidRegionID(r.ID) {
		return errors.New("a region id has 1..32 lower-case letters, digits or hyphens")
	}
	if r.ID == RelayRegion {
		return fmt.Errorf("the region id %s is reserved for the relays", RelayRegion)
	}
	if r.Number < 1 || r.Number > maxRegions {
		return fmt.Errorf("number of region %s must be 1..%d", r.ID, maxRegions)
	}
	if !printable(r.Name, 128, false) || strings.TrimSpace(r.Name) != r.Name {
		return fmt.Errorf("invalid name of region %s", r.ID)
	}
	if !ValidHost(r.ServerAddr) {
		return fmt.Errorf("serverAddr of region %s must be a host name or an IP address without a port", r.ID)
	}
	if r.ServerPort < 1 || r.ServerPort > 65535 {
		return fmt.Errorf("invalid serverPort of region %s", r.ID)
	}
	// The answer to a registration has one value per line.
	if !printable(r.Token, 1024, false) {
		return fmt.Errorf("token of region %s must be one line of text", r.ID)
	}
	return nil
}

// LineConfig describes a line: machines that pass tunnel ports of a region on,
// one to the next and the last one to the frps. This program connects to none
// of them. It shows what they report, and writes the forwards of each for an
// administrator to copy.
type LineConfig struct {
	Name string `json:"name,omitempty"`
	// Region is where the line ends.
	Region string `json:"region,omitempty"`
	// Addr is where the last hop finds the frps of the region, empty for its
	// serverAddr.
	Addr string `json:"addr,omitempty"`
	// Hops are in the order of a visitor's request.
	Hops []HopConfig `json:"hops,omitempty"`
}

// HopConfig is one machine of a line, a relay.
type HopConfig struct {
	// Node is its number on the admin page.
	Node int64 `json:"node,omitempty"`
	// Addr is where the hop before it, or the visitor, connects.
	Addr string `json:"addr,omitempty"`
}

const (
	maxLines = 16
	maxHops  = 8
)

func (c MonitorConfig) validateLines(regions map[string]bool) error {
	if len(c.Lines) > maxLines {
		return fmt.Errorf("at most %d lines are possible", maxLines)
	}
	names := map[string]bool{}
	for _, l := range c.Lines {
		if !printable(l.Name, 128, false) || strings.TrimSpace(l.Name) != l.Name || names[l.Name] {
			return errors.New("every line needs a name of its own")
		}
		names[l.Name] = true
		if !regions[l.Region] {
			return fmt.Errorf("line %s ends in an unknown region", l.Name)
		}
		if len(l.Hops) == 0 || len(l.Hops) > maxHops {
			return fmt.Errorf("line %s needs 1..%d hops", l.Name, maxHops)
		}
		if l.Addr != "" && !ValidHost(l.Addr) {
			return fmt.Errorf("addr of line %s must be a host name or an IP address without a port", l.Name)
		}
		nodes := map[int64]bool{}
		for _, h := range l.Hops {
			if h.Node < 1 || nodes[h.Node] {
				return fmt.Errorf("a hop of line %s has an invalid or repeated node", l.Name)
			}
			nodes[h.Node] = true
			if !ValidHost(h.Addr) {
				return fmt.Errorf("addr of node %d in line %s must be a host name or an IP address without a port", h.Node, l.Name)
			}
		}
	}
	return nil
}

// ValidHost tells whether a text is a host name or an IP address, without a port.
func ValidHost(host string) bool { return hostName.MatchString(host) || net.ParseIP(host) != nil }

var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

func (c *MonitorConfig) Complete() error {
	if c.BindAddr == "" {
		c.BindAddr = "127.0.0.1"
	}
	if c.BindPort == 0 {
		c.BindPort = 7402
	}
	if c.ReportIntervalSeconds == 0 {
		c.ReportIntervalSeconds = 5
	}
	if c.Timezone == "" {
		c.Timezone = "Asia/Shanghai"
	}
	if c.RetentionDays == 0 {
		c.RetentionDays = 7
	}
	return c.Validate()
}

// Location is the calendar Timezone names. Validate has checked it.
func (c MonitorConfig) Location() *time.Location {
	location, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return time.UTC
	}
	return location
}

func (c MonitorConfig) Validate() error {
	ip := net.ParseIP(c.BindAddr)
	if ip == nil || c.BindPort < 1 || c.BindPort > 65535 {
		return errors.New("invalid monitor bind address or port")
	}
	if c.ReportIntervalSeconds < 1 || c.ReportIntervalSeconds > 60 {
		return errors.New("reportIntervalSeconds must be 1..60")
	}
	// "Local" would follow the machine, which this setting is there to avoid.
	if _, err := time.LoadLocation(c.Timezone); err != nil || c.Timezone == "" || c.Timezone == "Local" {
		return errors.New("timezone must be a name such as Asia/Shanghai")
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
	if len(c.Regions) == 0 || len(c.Regions) > maxRegions {
		return fmt.Errorf("1..%d regions are required", maxRegions)
	}
	ids, names, numbers := map[string]bool{}, map[string]bool{}, map[int]bool{}
	for _, r := range c.Regions {
		if err := r.validate(); err != nil {
			return err
		}
		if ids[r.ID] || names[r.Name] || numbers[r.Number] {
			return fmt.Errorf("region %s repeats an id, a name or a number", r.ID)
		}
		ids[r.ID], names[r.Name], numbers[r.Number] = true, true, true
	}
	if err := c.validateLines(ids); err != nil {
		return err
	}
	// The generated tunnels use 2022-blake3-aes-256-gcm. The decoder skips line
	// breaks, the length of the text rules them out.
	if key, err := base64.StdEncoding.DecodeString(c.ShadowsocksPassword); c.ShadowsocksPassword != "" && (err != nil || len(key) != 32 || len(c.ShadowsocksPassword) != 44) {
		return errors.New("shadowsocksPassword must be the output of: openssl rand -base64 32")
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
