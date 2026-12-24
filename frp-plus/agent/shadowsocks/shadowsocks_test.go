package shadowsocks

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/fatedier/frp/pkg/config/v1"
	"github.com/fatedier/frp/pkg/msg"
	plugin "github.com/fatedier/frp/pkg/plugin/client"
)

func TestKeyHasTheExactLengthOfItsMethod(t *testing.T) {
	for method, size := range Methods {
		if err := Validate(&v1.ShadowsocksPluginOptions{Method: method, Password: Password(size)}); err != nil {
			t.Error(method, err)
		}
		for _, password := range []string{"", "a common password", Password(size - 1), Password(size + 1), Password(size) + ":" + Password(size), base64.RawStdEncoding.EncodeToString(make([]byte, size))} {
			err := Validate(&v1.ShadowsocksPluginOptions{Method: method, Password: password})
			if err == nil || password != "" && strings.Contains(err.Error(), password) {
				t.Errorf("%s with password %q: %v", method, password, err)
			}
		}
	}
	for version, ok := range map[int]bool{0: true, 4: true, 6: true, 5: false, -4: false} {
		if err := Validate(&v1.ShadowsocksPluginOptions{Method: "2022-blake3-aes-128-gcm", Password: Password(16), IPVersion: version}); (err == nil) != ok {
			t.Errorf("ipVersion %d: %v", version, err)
		}
	}
	for _, method := range []string{"", "aes-256-gcm", "chacha20-ietf-poly1305", "none", "2022-blake3-chacha8-poly1305"} {
		if Validate(&v1.ShadowsocksPluginOptions{Method: method, Password: Password(32)}) == nil {
			t.Errorf("method %q accepted", method)
		}
	}
}

func TestAddresses(t *testing.T) {
	name := append([]byte{3, 12}, "host.invalid\x01\xbbrest"...)
	for want, b := range map[string][]byte{
		"192.0.2.1:443":     append(target("192.0.2.1:443"), "rest"...),
		"[2001:db8::1]:443": append(target("[2001:db8::1]:443"), "rest"...),
		"192.0.2.2:443":     append(append([]byte{4}, netip.MustParseAddr("::ffff:192.0.2.2").AsSlice()...), "\x01\xbbrest"...),
		"host.invalid:443":  name,
	} {
		got, rest, ok := parseAddress(b)
		if !ok || got != want || string(rest) != "rest" {
			t.Error(want, got, string(rest), ok)
		}
		for n := range len(b) - len("rest") {
			if _, _, ok := parseAddress(b[:n]); ok {
				t.Errorf("%s accepted with %d bytes", want, n)
			}
		}
	}
	for _, b := range [][]byte{{3, 0, 0, 80}, {2, 1, 1, 1, 1, 0, 80}} {
		if _, _, ok := parseAddress(b); ok {
			t.Error("accepted", b)
		}
	}
}

func newPlugin(t *testing.T, method string) (*Plugin, *Client) {
	t.Helper()
	password := Password(Methods[method])
	p, err := New(plugin.PluginContext{}, &v1.ShadowsocksPluginOptions{Method: method, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	return p.(*Plugin), NewClient(t, method, password)
}

func echo(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return l.Addr().String()
}

// oneByOne delivers a stream in the smallest possible parts.
type oneByOne struct{ net.Conn }

func (c oneByOne) Read(p []byte) (int, error) { return c.Conn.Read(p[:min(len(p), 1)]) }

func TestStreamInBothDirections(t *testing.T) {
	address := echo(t)
	for method := range Methods {
		for name, cut := range map[string]func(net.Conn) net.Conn{
			"whole": func(c net.Conn) net.Conn { return c },
			"cut":   func(c net.Conn) net.Conn { return oneByOne{c} },
		} {
			t.Run(method+"/"+name, func(t *testing.T) {
				p, client := newPlugin(t, method)
				near, far := net.Pipe()
				done := make(chan struct{})
				go func() {
					p.Handle(context.Background(), &plugin.ConnectionInfo{Conn: cut(far), UnderlyingConn: far})
					close(done)
				}()
				_ = near.SetDeadline(time.Now().Add(10 * time.Second))
				// More than fits into one chunk.
				data := bytes.Repeat([]byte("0123456789"), 10000)
				s := client.Dial(near, address, data[:10])
				go func() { _, _ = s.Write(data[10:]) }()
				got := make([]byte, len(data))
				if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, data) {
					t.Fatal("payload mismatch", err)
				}
				near.Close()
				<-done
			})
		}
	}
}

// Every bad request ends the same way: nothing is sent, and the connection is
// closed when the time for the handshake is over, not when the check failed.
func TestBadRequestsAreIndistinguishable(t *testing.T) {
	const address = "127.0.0.1:1"
	for method := range Methods {
		p, client := newPlugin(t, method)
		_, stranger := newPlugin(t, method)
		request := func(c *Client, skew time.Duration, kind byte, rest string) func() []byte {
			return func() []byte {
				c := &Client{t: c.t, k: c.k, Skew: skew}
				b, _ := c.header(kind, target(address), []byte(rest))
				return b
			}
		}
		repeated := func() []byte {
			b := request(client, 0, 0, "\x00\x00x")()
			_, _, _ = accept(readOnly{bytes.NewReader(b)}, p.key)
			return b
		}
		for name, data := range map[string]func() []byte{
			"one byte":            func() []byte { return []byte{1} },
			"noise":               func() []byte { return make([]byte, 500) },
			"wrong key":           request(stranger, 0, 0, "\x00\x00x"),
			"old":                 request(client, -31*time.Second, 0, "\x00\x00x"),
			"from the future":     request(client, 31*time.Second, 0, "\x00\x00x"),
			"response as request": request(client, 0, 1, "\x00\x00x"),
			"no payload, padding": request(client, 0, 0, "\x00\x00"),
			"padding too long":    request(client, 0, 0, "\x00\x05abcd"),
			"no padding length":   request(client, 0, 0, "\x00"),
			"repeated":            repeated,
		} {
			t.Run(method+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					near, far := net.Pipe()
					go p.Handle(context.Background(), &plugin.ConnectionInfo{Conn: far, UnderlyingConn: far})
					start := time.Now()
					go func() { _, _ = near.Write(data()) }()
					if n, err := near.Read(make([]byte, 1)); n != 0 || err != io.EOF {
						t.Fatal(n, err)
					}
					if took := time.Since(start); took != handshakeTimeout {
						t.Fatal("closed after", took)
					}
				})
			})
		}
	}
}

type readOnly struct{ io.Reader }

func (readOnly) Write([]byte) (int, error)        { return 0, io.ErrClosedPipe }
func (readOnly) Close() error                     { return nil }
func (readOnly) LocalAddr() net.Addr              { return nil }
func (readOnly) RemoteAddr() net.Addr             { return nil }
func (readOnly) SetDeadline(time.Time) error      { return nil }
func (readOnly) SetReadDeadline(time.Time) error  { return nil }
func (readOnly) SetWriteDeadline(time.Time) error { return nil }

func TestClockSkewWithinTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, client := newPlugin(t, "2022-blake3-aes-128-gcm")
		for _, skew := range []time.Duration{-30 * time.Second, 30 * time.Second} {
			client.Skew = skew
			b, _ := client.header(0, target("192.0.2.1:80"), []byte("\x00\x03abcpayload"))
			s, address, err := accept(readOnly{bytes.NewReader(b)}, p.key)
			if err != nil || address != "192.0.2.1:80" || string(s.unread) != "payload" {
				t.Fatal(skew, address, err)
			}
		}
	})
}

func TestSaltsAreForgottenOnlyWhenTheyAreUseless(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := saltPool{seen: map[string]time.Time{}}
		if !pool.add([]byte("a")) || pool.add([]byte("a")) || !pool.add([]byte("b")) {
			t.Fatal("a repeated salt was not noticed")
		}
		time.Sleep(60 * time.Second)
		if pool.add([]byte("a")) {
			t.Fatal("forgotten while a request from a clock ahead is still good")
		}
		time.Sleep(63 * time.Second)
		pool.add([]byte("c"))
		if len(pool.seen) != 1 {
			t.Fatal("old salts stay:", len(pool.seen))
		}
	})
}

// udpServer answers every datagram with its content and the address it saw.
func udpServer(t *testing.T) string {
	t.Helper()
	l, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		b := make([]byte, 65535)
		for {
			n, from, err := l.ReadFrom(b)
			if err != nil {
				return
			}
			_, _ = l.WriteTo(append([]byte(from.String()+" "), b[:n]...), from)
		}
	}()
	return l.LocalAddr().String()
}

// The queue of a session that is over is not worked off.
func TestClosedSessionLeavesItsQueue(t *testing.T) {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	s := &session{conn: conn, queue: make(chan datagram, 3)}
	for range cap(s.queue) {
		s.queue <- datagram{target: "missing.invalid:53"}
	}
	done := make(chan struct{})
	go func() { s.forward("udp"); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still at work")
	}
	if left := len(s.queue); left != 2 {
		t.Fatal(left)
	}
}

func TestPackets(t *testing.T) {
	server := udpServer(t)
	for method := range Methods {
		t.Run(method, func(t *testing.T) {
			p, client := newPlugin(t, method)
			_, stranger := newPlugin(t, method)
			in, out := make(chan *msg.UDPPacket), make(chan msg.Message, 10)
			done := make(chan struct{})
			go func() { p.HandlePackets(in, out, 1500); close(done) }()
			here, there := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1}, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 2}
			send := func(b []byte, from *net.UDPAddr) { in <- &msg.UDPPacket{Content: bytes.Clone(b), RemoteAddr: from} }
			receive := func(s *Session, to *net.UDPAddr) (source, payload string) {
				t.Helper()
				select {
				case m := <-out:
					packet := m.(*msg.UDPPacket)
					from, b := s.Open(packet.Content)
					if from != server || packet.RemoteAddr != to {
						t.Fatal("answer from", from, "to", packet.RemoteAddr)
					}
					source, payload, _ = strings.Cut(string(b), " ")
					return source, payload
				case <-time.After(5 * time.Second):
					t.Fatal("no answer")
					return "", ""
				}
			}
			a, b := client.Session(), client.Session()
			first := a.Seal(server, 0, []byte("one"))
			send(first, here)
			source, payload := receive(a, here)
			if payload != "one" {
				t.Fatal(payload)
			}
			// Another session has a socket of its own. The same session keeps its
			// socket when the address of the client changes, and is answered there.
			send(b.Seal(server, 7, []byte("two")), here)
			if other, payload := receive(b, here); other == source || payload != "two" {
				t.Fatal(other, payload)
			}
			send(a.Seal(server, 0, []byte("three")), there)
			if same, payload := receive(a, there); same != source || payload != "three" {
				t.Fatal(same, payload)
			}
			// None of these is answered, and none moves the session elsewhere.
			late := client.Session()
			late.Client = &Client{t: t, k: client.k, Skew: -31 * time.Second}
			lateHere := *a
			lateHere.Client = late.Client
			for _, bad := range [][]byte{nil, make([]byte, 10), make([]byte, 200), first, first[:len(first)-1], stranger.Session().Seal(server, 0, []byte("x")), late.Seal(server, 0, []byte("x")), lateHere.Seal(server, 0, []byte("x"))} {
				send(bad, here)
			}
			// The largest answer that fits, and one byte more.
			overhead := 16 + 1 + 8 + 8 + 2 + 7 + tagSize
			if p.key.packet != nil {
				overhead += nonceSize
			}
			fits := 1500 - overhead - len(source) - 1
			send(a.Seal(server, 0, make([]byte, fits+1)), there)
			send(a.Seal(server, 0, make([]byte, fits)), there)
			if _, payload := receive(a, there); len(payload) != fits {
				t.Fatal(len(payload), fits)
			}
			// The work connection of the tunnel ends.
			close(in)
			<-done
			select {
			case m := <-out:
				t.Fatal("unexpected answer", m)
			case <-time.After(100 * time.Millisecond):
			}
			close(out)
		})
	}
}
