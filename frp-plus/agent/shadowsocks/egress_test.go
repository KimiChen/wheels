package shadowsocks

import (
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	v1 "github.com/fatedier/frp/pkg/config/v1"
	"github.com/fatedier/frp/pkg/msg"
	plugin "github.com/fatedier/frp/pkg/plugin/client"
)

// devices returns the loopback device and one that leads outside, or "".
func devices(t *testing.T) (loopback, outside string) {
	t.Helper()
	list, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range list {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		if i.Flags&net.FlagLoopback != 0 {
			loopback = i.Name
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
				outside = i.Name
			}
		}
	}
	return loopback, outside
}

// speakers listen on one port of both loopback addresses, for TCP and UDP. Each
// says which one it is.
func speakers(t *testing.T) (port string) {
	t.Helper()
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = strconv.Itoa(first.Addr().(*net.TCPAddr).Port)
	second, err := net.Listen("tcp", net.JoinHostPort("::1", port))
	if err != nil {
		t.Skip("no IPv6 on the loopback device: ", err)
	}
	for name, l := range map[string]net.Listener{"four": first, "six!": second} {
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_, _ = io.WriteString(c, name)
				c.Close()
			}
		}()
		p, err := net.ListenPacket("udp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		go func() {
			b := make([]byte, 100)
			for {
				_, from, err := p.ReadFrom(b)
				if err != nil {
					return
				}
				_, _ = p.WriteTo([]byte(name), from)
			}
		}()
	}
	return port
}

// The whole way of a request, once over TCP and once over UDP. An empty answer
// means that nothing was reached.
func TestEgress(t *testing.T) {
	const method = "2022-blake3-aes-128-gcm"
	port := speakers(t)
	loopback, outside := devices(t)
	name, four, six := net.JoinHostPort("localhost", port), net.JoinHostPort("127.0.0.1", port), net.JoinHostPort("::1", port)
	for what, test := range map[string]struct {
		device  string
		version int
		answers map[string]string
	}{
		"system":      {"", 0, map[string]string{four: "four", six: "six!"}},
		"IPv4":        {"", 4, map[string]string{name: "four", four: "four", six: ""}},
		"IPv6":        {"", 6, map[string]string{name: "six!", four: "", six: "six!"}},
		"device":      {loopback, 0, map[string]string{four: "four", six: "six!"}},
		"device IPv4": {loopback, 4, map[string]string{name: "four", six: ""}},
		"device IPv6": {loopback, 6, map[string]string{name: "six!", four: ""}},
		// Without its device a tunnel leads nowhere, not to another way out.
		"missing": {"missing0", 0, map[string]string{four: "", six: ""}},
		"other":   {outside, 0, map[string]string{four: ""}},
	} {
		if what == "other" && outside == "" {
			continue
		}
		t.Run(what, func(t *testing.T) {
			password := Password(Methods[method])
			made, err := New(plugin.PluginContext{Name: "ss"}, &v1.ShadowsocksPluginOptions{Method: method, Password: password, Interface: test.device, IPVersion: test.version})
			if err != nil {
				t.Fatal(err)
			}
			p, client := made.(*Plugin), NewClient(t, method, password)
			in, out := make(chan *msg.UDPPacket), make(chan msg.Message, 10)
			go p.HandlePackets(in, out, 1500)
			defer close(in)
			for address, want := range test.answers {
				near, far := net.Pipe()
				go p.Handle(context.Background(), &plugin.ConnectionInfo{Conn: far, UnderlyingConn: far})
				_ = near.SetDeadline(time.Now().Add(5 * time.Second))
				got, _ := io.ReadAll(client.Dial(near, address, []byte("x")))
				near.Close()
				if string(got) != want {
					t.Errorf("TCP to %s: %q, want %q", address, got, want)
				}

				if what == "other" {
					// macOS delivers UDP for the machine itself whatever the socket is
					// bound to. It does not leave through another device by that.
					continue
				}
				session := client.Session()
				in <- &msg.UDPPacket{Content: session.Seal(address, 0, []byte("x")), RemoteAddr: &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1}}
				wait := 5 * time.Second
				if want == "" {
					wait = 200 * time.Millisecond
				}
				answer := ""
				select {
				case m := <-out:
					_, b := session.Open(m.(*msg.UDPPacket).Content)
					answer = string(b)
				case <-time.After(wait):
				}
				if answer != want {
					t.Errorf("UDP to %s: %q, want %q", address, answer, want)
				}
			}
		})
	}
}
