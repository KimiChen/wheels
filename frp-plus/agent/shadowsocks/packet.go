package shadowsocks

import (
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"math"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatedier/golib/errors"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.zx2c4.com/wireguard/replay"

	"github.com/fatedier/frp/pkg/msg"
)

const (
	// idleTimeout ends a session nothing passes through. It has to be longer
	// than the time in which a datagram is good, or a repeated one could open
	// the session again.
	idleTimeout = 5 * time.Minute
	// packetHeader is the session ID and the packet number.
	packetHeader = 8 + 8
	nonceSize    = chacha20poly1305.NonceSizeX
)

// tunnel is a UDP tunnel for the lifetime of its work connection.
type tunnel struct {
	key    *key
	egress egress
	out    chan<- msg.Message
	size   int

	mu       sync.Mutex
	sessions map[uint64]*session
}

// session is what the client uses for one of its own sockets. It has a socket
// here, so servers see one source for it.
type session struct {
	id      uint64
	in, out cipher.AEAD
	seen    replay.Filter
	// visitor is where the client sent its last datagram from. Its address can
	// change within a session.
	visitor atomic.Pointer[net.UDPAddr]
	conn    *net.UDPConn
	queue   chan datagram
}

type datagram struct {
	target  string
	payload []byte
}

// HandlePackets serves a UDP tunnel until in is closed. Datagrams for the frps
// of more than size bytes are dropped, frp has no room for them.
func (p *Plugin) HandlePackets(in <-chan *msg.UDPPacket, out chan<- msg.Message, size int) {
	t := &tunnel{key: p.key, egress: p.egress, out: out, size: size, sessions: map[uint64]*session{}}
	for m := range in {
		t.receive(m)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.sessions {
		s.conn.Close()
	}
}

// receive hands a datagram to its session. Whatever is wrong with it, it is
// dropped without an answer.
func (t *tunnel) receive(m *msg.UDPPacket) {
	var header [packetHeader]byte
	b := m.Content
	if t.key.packet != nil {
		if len(b) < nonceSize {
			return
		}
		var err error
		if b, err = t.key.packet.Open(b[nonceSize:nonceSize], b[:nonceSize], b[nonceSize:], nil); err != nil || len(b) < packetHeader {
			return
		}
		copy(header[:], b)
	} else {
		if len(b) < packetHeader {
			return
		}
		t.key.block.Decrypt(header[:], b)
	}
	b = b[packetHeader:]

	id := binary.BigEndian.Uint64(header[:])
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[id]
	if s == nil {
		// Kept only if the datagram turns out to be good.
		s = &session{id: id, in: t.key.session(header[:8])}
	}
	if t.key.packet == nil {
		var err error
		if b, err = s.in.Open(b[:0], header[4:], b, nil); err != nil {
			return
		}
	}
	// Type, time, padding, address, payload.
	if len(b) < 1+8+2 || b[0] != 0 || checkTime(b[1:]) != nil {
		return
	}
	padding := int(binary.BigEndian.Uint16(b[9:]))
	if b = b[11:]; len(b) < padding {
		return
	}
	target, payload, ok := parseAddress(b[padding:])
	if !ok || !s.seen.ValidateCounter(binary.BigEndian.Uint64(header[8:]), math.MaxUint64) {
		return
	}
	s.visitor.Store(m.RemoteAddr)
	if s.conn == nil && !t.open(s) {
		return
	}
	select {
	case s.queue <- datagram{target, payload}:
	default:
	}
}

func (t *tunnel) open(s *session) bool {
	conn, err := t.egress.listen()
	if err != nil {
		return false
	}
	_ = conn.SetReadDeadline(time.Now().Add(idleTimeout))
	s.conn, s.queue = conn, make(chan datagram, 64)
	t.sessions[s.id] = s
	go s.forward(t.egress.network("udp"))
	go t.answer(s)
	return true
}

// forward sends the datagrams of the client. It has its own goroutine because
// looking up a name can take long, and must only delay its own session.
func (s *session) forward(network string) {
	var (
		target string
		addr   *net.UDPAddr
	)
	for d := range s.queue {
		// Fails once the session is over. Nobody waits for what is left then,
		// and every name in it would be looked up first.
		if s.conn.SetReadDeadline(time.Now().Add(idleTimeout)) != nil {
			return
		}
		if d.target != target {
			a, err := net.ResolveUDPAddr(network, d.target)
			if err != nil {
				continue
			}
			target, addr = d.target, a
		}
		_, _ = s.conn.WriteToUDP(d.payload, addr)
	}
}

// answer sends what arrives for the session back to the client, and ends the
// session once it is idle or its tunnel is closed.
func (t *tunnel) answer(s *session) {
	defer func() {
		s.conn.Close()
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.sessions, s.id)
		close(s.queue)
	}()
	var header [packetHeader]byte
	_, _ = rand.Read(header[:8])
	s.out = t.key.session(header[:8])
	buf := make([]byte, t.size)
	for number := uint64(0); ; number++ {
		n, from, err := s.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		_ = s.conn.SetReadDeadline(time.Now().Add(idleTimeout))
		binary.BigEndian.PutUint64(header[8:], number)
		b := t.seal(s, header[:], from, buf[:n])
		if len(b) > t.size {
			continue
		}
		// The channel is closed together with the work connection.
		if errors.PanicToError(func() {
			select {
			case t.out <- &msg.UDPPacket{Content: b, RemoteAddr: s.visitor.Load()}:
			default:
			}
		}) != nil {
			return
		}
	}
}

func (t *tunnel) seal(s *session, header []byte, from netip.AddrPort, payload []byte) []byte {
	// Type, time, session of the client, no padding, address, payload.
	body := binary.BigEndian.AppendUint64(appendNow([]byte{1}), s.id)
	body = append(appendAddress(append(body, 0, 0), from), payload...)
	if t.key.packet != nil {
		nonce := make([]byte, nonceSize)
		_, _ = rand.Read(nonce)
		return t.key.packet.Seal(nonce, nonce, append(header[:packetHeader:packetHeader], body...), nil)
	}
	b := make([]byte, packetHeader, packetHeader+len(body)+tagSize)
	t.key.block.Encrypt(b, header)
	return s.out.Seal(b, header[4:], body, nil)
}
