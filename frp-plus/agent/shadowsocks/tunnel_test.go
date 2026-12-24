package shadowsocks_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fatedier/frp/client"
	"github.com/fatedier/frp/extension/frpmonitor/agent/shadowsocks"
	"github.com/fatedier/frp/extension/frpmonitor/agent/tunnels"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/pkg/config"
	"github.com/fatedier/frp/pkg/config/source"
	v1 "github.com/fatedier/frp/pkg/config/v1"
	"github.com/fatedier/frp/server"
)

type counted struct {
	net.Conn
	sent, received int
}

func (c *counted) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.sent += n
	return n, err
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.received += n
	return n, err
}

// A TCP and a UDP tunnel with the plugin share one port of an frps and one key.
// The counters of the node hold what passes the tunnel, which is the encrypted
// traffic.
func TestTunnelsAreCounted(t *testing.T) {
	const method = "2022-blake3-aes-256-gcm"
	password := shadowsocks.Password(shadowsocks.Methods[method])
	free := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	serverPort, port := free(), free()
	// The counters outlive the test, so every run counts under names of its own.
	name := func(kind string) string { return fmt.Sprintf("ss-%s-%d", kind, port) }
	serverCfg := &v1.ServerConfig{BindAddr: "127.0.0.1", BindPort: serverPort, ProxyBindAddr: "127.0.0.1"}
	if err := serverCfg.Complete(); err != nil {
		t.Fatal(err)
	}
	frps, err := server.NewService(serverCfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go frps.Run(ctx)
	defer frps.Close()
	defer cancel()

	path := filepath.Join(t.TempDir(), "frpc.toml")
	text := fmt.Sprintf("serverAddr = \"127.0.0.1\"\nserverPort = %d\nloginFailExit = false\n", serverPort)
	for _, kind := range []string{"tcp", "udp"} {
		// The plugin has no use for a local address, so it is not looked up.
		text += fmt.Sprintf("[[proxies]]\nname = %q\ntype = %q\nremotePort = %d\nlocalIP = \"missing.invalid\"\n[proxies.plugin]\ntype = \"shadowsocks\"\nmethod = %q\npassword = %q\n", name(kind), kind, port, method, password)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := config.LoadClientConfigResult(path, true)
	if err != nil {
		t.Fatal(err)
	}
	configured := source.NewConfigSource()
	if err := configured.ReplaceAll(result.Proxies, result.Visitors); err != nil {
		t.Fatal(err)
	}
	frpc, err := client.NewService(client.ServiceOptions{Common: result.Common, ConfigSourceAggregator: source.NewAggregator(configured)})
	if err != nil {
		t.Fatal(err)
	}
	tunnels.Enable()
	done := make(chan struct{})
	go func() { _ = frpc.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	report := func() (tcp, udp shared.Tunnel) {
		list, _ := tunnels.Report([]tunnels.Proxy{{Name: name("tcp"), Type: "tcp"}, {Name: name("udp"), Type: "udp"}})
		return list[0], list[1]
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for range 200 {
			if ok() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		tcp, udp := report()
		t.Fatal(what, tcp, udp)
	}

	address := fmt.Sprintf("127.0.0.1:%d", port)
	peer := shadowsocks.NewClient(t, method, password)
	var conn *counted
	wait("tcp tunnel", func() bool {
		c, err := net.Dial("tcp", address)
		conn = &counted{Conn: c}
		return err == nil
	})
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		if c, err := echo.Accept(); err == nil {
			_, _ = io.Copy(c, c)
			c.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	data := bytes.Repeat([]byte("0123456789"), 5000)
	s := peer.Dial(conn, echo.Addr().String(), data)
	got := make([]byte, len(data))
	if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, data) {
		t.Fatal("payload mismatch", err)
	}
	wait("open connection", func() bool {
		tcp, _ := report()
		return tcp.RXBytes == uint64(conn.sent) && tcp.TXBytes == uint64(conn.received) && *tcp.Connections == 1
	})
	conn.Close()
	wait("closed connection", func() bool { tcp, _ := report(); return *tcp.Connections == 0 })

	datagrams, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer datagrams.Close()
	go func() {
		b := make([]byte, 2000)
		for {
			n, from, err := datagrams.ReadFrom(b)
			if err != nil {
				return
			}
			_, _ = datagrams.WriteTo(b[:n], from)
		}
	}()
	packets, err := net.Dial("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer packets.Close()
	session := peer.Session()
	sent, received, b := 0, 0, make([]byte, 2000)
	for i := range 3 {
		n, err := packets.Write(session.Seal(datagrams.LocalAddr().String(), i, []byte("datagram")))
		if err != nil {
			t.Fatal(err)
		}
		sent += n
		_ = packets.SetReadDeadline(time.Now().Add(5 * time.Second))
		if n, err = packets.Read(b); err != nil {
			t.Fatal(err)
		}
		received += n
		if from, payload := session.Open(b[:n]); from != datagrams.LocalAddr().String() || string(payload) != "datagram" {
			t.Fatal(from, string(payload))
		}
	}
	wait("datagrams", func() bool {
		_, udp := report()
		return udp.RXBytes == uint64(sent) && udp.TXBytes == uint64(received) && udp.Connections == nil
	})
}
