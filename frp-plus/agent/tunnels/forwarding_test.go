package tunnels_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/client"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/pkg/config"
	"github.com/fatedier/frp/pkg/config/source"
	v1 "github.com/fatedier/frp/pkg/config/v1"
	"github.com/fatedier/frp/server"
	"github.com/gorilla/websocket"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// collector stands in for the monitor and keeps the last tunnel status.
type collector struct{ statuses chan shared.FRPStatus }

func (c collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		frame, err := shared.DecodeFrame(data)
		if err != nil {
			return
		}
		if frame.Hello != nil {
			_ = conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": shared.HelloResult{ReportInterval: 1}})
		}
		if frame.FRP != nil {
			select {
			case <-c.statuses:
			default:
			}
			c.statuses <- *frame.FRP
		}
	}
}

// The patched frpc forwards through an frps of the same source while its
// telemetry reports to a stand-in monitor. The numbers must match the payload
// exactly, for every kind of tunnel and both with and without the stream
// wrappers of FRP.
func TestForwardedPayloadIsReported(t *testing.T) {
	dir := t.TempDir()
	serverPort, vhostPort := freePort(t), freePort(t)
	serverCfg := &v1.ServerConfig{BindAddr: "127.0.0.1", BindPort: serverPort, ProxyBindAddr: "127.0.0.1", VhostHTTPPort: vhostPort}
	if err := serverCfg.Complete(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startServer := func() (context.CancelFunc, chan struct{}) {
		svr, err := server.NewService(serverCfg)
		if err != nil {
			t.Fatal(err)
		}
		serverCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { svr.Run(serverCtx); close(done) }()
		return func() { stop(); svr.Close() }, done
	}
	stopServer, serverDone := startServer()

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	datagrams, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer datagrams.Close()
	go func() {
		buffer := make([]byte, 2048)
		for {
			n, from, err := datagrams.ReadFrom(buffer)
			if err != nil {
				return
			}
			_, _ = datagrams.WriteTo(append([]byte("re:"), buffer[:n]...), from)
		}
	}()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer web.Close()
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), bytes.Repeat([]byte("f"), 5000), 0o600); err != nil {
		t.Fatal(err)
	}

	monitor := collector{make(chan shared.FRPStatus, 1)}
	endpoint := httptest.NewServer(monitor)
	defer endpoint.Close()
	tcpPort, wrappedPort, udpPort, filePort, deadPort, stcpPort, takenPort := freePort(t), freePort(t), freePort(t), freePort(t), freePort(t), freePort(t), freePort(t)
	taken, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", takenPort))
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	echoPort := echo.Addr().(*net.TCPAddr).Port
	path := filepath.Join(dir, "frpc.toml")
	text := fmt.Sprintf(`serverAddr = "127.0.0.1"
serverPort = %d
user = "someone"
loginFailExit = false
[[proxies]]
name = "tcp"
type = "tcp"
localPort = %d
remotePort = %d
[[proxies]]
name = "wrapped"
type = "tcp"
localPort = %d
remotePort = %d
transport.useEncryption = true
transport.useCompression = true
transport.bandwidthLimit = "10MB"
[[proxies]]
name = "udp"
type = "udp"
localPort = %d
remotePort = %d
[[proxies]]
name = "http"
type = "http"
localPort = %d
customDomains = ["web.example.invalid"]
[[proxies]]
name = "file"
type = "tcp"
remotePort = %d
[proxies.plugin]
type = "static_file"
localPath = %q
[[proxies]]
name = "dead"
type = "tcp"
localPort = 1
remotePort = %d
[[proxies]]
name = "stcp"
type = "stcp"
secretKey = "k"
localPort = %d
[[proxies]]
name = "taken"
type = "tcp"
localPort = %d
remotePort = %d
[[visitors]]
name = "visitor"
type = "stcp"
serverName = "stcp"
secretKey = "k"
bindPort = %d
`, serverPort, echoPort, tcpPort, echoPort, wrappedPort, datagrams.LocalAddr().(*net.UDPAddr).Port, udpPort,
		web.Listener.Addr().(*net.TCPAddr).Port, filePort, dir, deadPort, echoPort, echoPort, takenPort, stcpPort)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := config.LoadClientConfigResult(path, true)
	if err != nil {
		t.Fatal(err)
	}
	result.Common.Telemetry = shared.AgentConfig{Enabled: true, Token: strings.Repeat("A", 43), AllowInsecureLoopback: true,
		Endpoint: "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/agent/v1/ws"}
	configured := source.NewConfigSource()
	if err := configured.ReplaceAll(result.Proxies, result.Visitors); err != nil {
		t.Fatal(err)
	}
	frpc, err := client.NewService(client.ServiceOptions{Common: result.Common, ConfigSourceAggregator: source.NewAggregator(configured)})
	if err != nil {
		t.Fatal(err)
	}
	clientDone := make(chan struct{})
	go func() { _ = frpc.Run(ctx); close(clientDone) }()
	defer func() {
		cancel()
		<-clientDone
	}()

	last := map[string]shared.Tunnel{}
	var status shared.FRPStatus
	wait := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.After(15 * time.Second)
		for {
			select {
			case status = <-monitor.statuses:
				last = map[string]shared.Tunnel{}
				for _, v := range status.Tunnels {
					last[v.Name] = v
				}
				if ok() {
					return
				}
			case <-deadline:
				data, _ := json.Marshal(status)
				t.Fatalf("%s: %s", what, data)
			}
		}
	}
	wait("tunnels", func() bool {
		for name, v := range last {
			if name != "taken" && v.State != shared.TunnelRunning {
				return false
			}
		}
		return status.ConnectedAtMS > 0 && len(last) == 8 && last["taken"].State == shared.TunnelFailed && last["taken"].Error != ""
	})
	if last["tcp"].RemoteAddr != fmt.Sprintf(":%d", tcpPort) || last["http"].RemoteAddr == "" {
		t.Fatal("entries:", last)
	}

	dial := func(port int) net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		return c
	}
	exchange := func(c net.Conn, size int) {
		t.Helper()
		sent := bytes.Repeat([]byte("0123456789"), size/10)
		go func() { _, _ = c.Write(sent) }()
		got := make([]byte, len(sent))
		if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, sent) {
			t.Fatal("payload mismatch", err)
		}
	}
	held, wrapped, private := dial(tcpPort), dial(wrappedPort), dial(stcpPort)
	exchange(held, 1000000)
	exchange(wrapped, 300000)
	exchange(private, 2000)
	short := dial(tcpPort)
	exchange(short, 500)
	short.Close()
	// Nothing listens on the local port of this tunnel.
	refused := dial(deadPort)
	_, _ = io.Copy(io.Discard, refused)
	refused.Close()
	packets, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", udpPort))
	if err != nil {
		t.Fatal(err)
	}
	defer packets.Close()
	answer := make([]byte, 2048)
	for range 3 {
		_ = packets.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := packets.Write([]byte("datagram")); err != nil {
			t.Fatal(err)
		}
		if n, err := packets.Read(answer); err != nil || string(answer[:n]) != "re:datagram" {
			t.Fatal(string(answer[:n]), err)
		}
	}
	get := func(url, host string, size int) {
		t.Helper()
		r, _ := http.NewRequest(http.MethodGet, url, nil)
		if host != "" {
			r.Host = host
		}
		response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}).Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if data, err := io.ReadAll(response.Body); err != nil || response.StatusCode != 200 || len(data) != size {
			t.Fatal(response.Status, len(data), err)
		}
	}
	get(fmt.Sprintf("http://127.0.0.1:%d/", vhostPort), "web.example.invalid", 5)
	get(fmt.Sprintf("http://127.0.0.1:%d/file.txt", filePort), "", 5000)

	// Held connections are counted while they are open, not when they close. The
	// file travels compressed, so only its order of magnitude is known.
	wait("open connections", func() bool {
		tcp, enc, stcp := last["tcp"], last["wrapped"], last["stcp"]
		return tcp.RXBytes == 1000500 && tcp.TXBytes == 1000500 && *tcp.Connections == 1 &&
			enc.RXBytes == 300000 && enc.TXBytes == 300000 && *enc.Connections == 1 &&
			stcp.RXBytes == 2000 && stcp.TXBytes == 2000 && *stcp.Connections == 1 &&
			last["udp"].RXBytes == 24 && last["udp"].TXBytes == 33 && last["udp"].Connections == nil &&
			last["file"].TXBytes > 100 && *last["file"].Connections == 0 && last["http"].TXBytes > 5 &&
			*last["dead"].Connections == 0 && last["dead"].TXBytes == 0
	})
	for _, c := range []net.Conn{held, wrapped, private} {
		c.Close()
	}
	wait("closed connections", func() bool {
		return *last["tcp"].Connections == 0 && *last["wrapped"].Connections == 0 && *last["stcp"].Connections == 0
	})

	// Without its frps the tunnels are stopped, and their totals stay. The next
	// sign-in is a later one.
	since := status.ConnectedAtMS
	stopServer()
	<-serverDone
	wait("signed out", func() bool {
		return status.ConnectedAtMS == 0 && last["tcp"].State == shared.TunnelStopped && last["tcp"].RXBytes == 1000500
	})
	stopServer, serverDone = startServer()
	defer func() { stopServer(); <-serverDone }()
	wait("signed in again", func() bool { return status.ConnectedAtMS > since && last["tcp"].State == shared.TunnelRunning })
	again := dial(tcpPort)
	defer again.Close()
	exchange(again, 100)
	wait("counting goes on", func() bool { return last["tcp"].RXBytes == 1000600 })
}
