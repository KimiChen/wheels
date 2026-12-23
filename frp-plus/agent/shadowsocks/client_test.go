package shadowsocks

import (
	"bytes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"
)

// Methods lists every supported method with the length of its key.
var Methods = map[string]int{"2022-blake3-aes-128-gcm": 16, "2022-blake3-aes-256-gcm": 32, "2022-blake3-chacha20-poly1305": 32}

func Password(size int) string {
	b := make([]byte, size)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// Client is the other end of the protocol, just enough to test the server. The
// interoperation with a real client is checked by tests/shadowsocks_smoke.py.
type Client struct {
	t *testing.T
	k *key
	// Skew is added to the clock.
	Skew time.Duration
}

func NewClient(t *testing.T, method, password string) *Client {
	t.Helper()
	k, err := newKey(method, password)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{t: t, k: k}
}

func (c *Client) now() []byte {
	return binary.BigEndian.AppendUint64(nil, uint64(time.Now().Add(c.Skew).Unix()))
}

func target(address string) []byte {
	if a, err := netip.ParseAddrPort(address); err == nil {
		return appendAddress(nil, a)
	}
	host, port, _ := net.SplitHostPort(address)
	number, _ := strconv.Atoi(port)
	return binary.BigEndian.AppendUint16(append([]byte{3, byte(len(host))}, host...), uint16(number))
}

// header starts a request. rest is the variable header behind the address.
func (c *Client) header(kind byte, address, rest []byte) (request []byte, s *stream) {
	s = &stream{key: c.k, salt: make([]byte, len(c.k.psk))}
	_, _ = rand.Read(s.salt)
	s.out.aead = c.k.session(s.salt)
	variable := append(bytes.Clone(address), rest...)
	fixed := binary.BigEndian.AppendUint16(append([]byte{kind}, c.now()...), uint16(len(variable)))
	return s.out.seal(s.out.seal(bytes.Clone(s.salt), fixed), variable), s
}

// Dial sends a request with a first payload over conn. The result reads and
// writes the plain stream.
func (c *Client) Dial(conn net.Conn, address string, payload []byte) io.ReadWriter {
	request, s := c.header(0, target(address), append([]byte{0, 0}, payload...))
	s.Conn = conn
	if _, err := conn.Write(request); err != nil {
		c.t.Error(err)
	}
	return &clientStream{stream: s, c: c}
}

type clientStream struct {
	*stream
	c *Client
}

func (s *clientStream) Read(p []byte) (int, error) {
	if s.in.aead == nil {
		salt := make([]byte, len(s.salt))
		if _, err := io.ReadFull(s.Conn, salt); err != nil {
			return 0, err
		}
		s.in.aead = s.key.session(salt)
		b, err := s.readChunk(1 + 8 + len(salt) + 2)
		if err != nil {
			return 0, err
		}
		if b[0] != 1 || checkTime(b[1:]) != nil || !bytes.Equal(b[9:9+len(salt)], s.salt) {
			s.c.t.Error("bad response header")
		}
		if s.unread, err = s.readChunk(int(binary.BigEndian.Uint16(b[9+len(salt):]))); err != nil {
			return 0, err
		}
	}
	return s.stream.Read(p)
}

// Session is a UDP session of the client.
type Session struct {
	*Client
	id     uint64
	aead   cipher.AEAD
	Number uint64
}

func (c *Client) Session() *Session {
	var id [8]byte
	_, _ = rand.Read(id[:])
	return &Session{Client: c, id: binary.BigEndian.Uint64(id[:]), aead: c.k.session(id[:])}
}

// Seal makes the next datagram.
func (s *Session) Seal(address string, padding int, payload []byte) []byte {
	header := binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(nil, s.id), s.Number)
	s.Number++
	body := binary.BigEndian.AppendUint16(append([]byte{0}, s.now()...), uint16(padding))
	body = append(append(append(body, make([]byte, padding)...), target(address)...), payload...)
	if s.k.packet != nil {
		nonce := make([]byte, nonceSize)
		_, _ = rand.Read(nonce)
		return s.k.packet.Seal(nonce, nonce, append(header, body...), nil)
	}
	b := make([]byte, packetHeader)
	s.k.block.Encrypt(b, header)
	return s.aead.Seal(b, header[4:], body, nil)
}

// Open reads an answer.
func (s *Session) Open(b []byte) (from string, payload []byte) {
	s.t.Helper()
	header := make([]byte, packetHeader)
	var err error
	if s.k.packet != nil {
		if b, err = s.k.packet.Open(nil, b[:nonceSize], b[nonceSize:], nil); err == nil {
			header, b = b[:packetHeader], b[packetHeader:]
		}
	} else {
		s.k.block.Decrypt(header, b)
		b, err = s.k.session(header[:8]).Open(nil, header[4:], b[packetHeader:], nil)
	}
	if err != nil {
		s.t.Fatal(err)
	}
	if b[0] != 1 || checkTime(b[1:]) != nil || binary.BigEndian.Uint64(b[9:]) != s.id {
		s.t.Fatal("bad answer header")
	}
	from, payload, ok := parseAddress(b[19+int(binary.BigEndian.Uint16(b[17:])):])
	if !ok {
		s.t.Fatal("bad address in the answer")
	}
	return from, payload
}
