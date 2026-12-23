package shadowsocks

import (
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// salts remembers the requests of the time in which their timestamp is good,
// so none can be sent twice. All tunnels share it: a reload or a new sign-in
// to the frps makes new plugins, and must not open them for a replay.
var salts = saltPool{seen: map[string]time.Time{}}

type saltPool struct {
	mu    sync.Mutex
	seen  map[string]time.Time
	sweep time.Time
}

func (p *saltPool) add(salt []byte) bool {
	// A timestamp may be maxSkew ahead and is good for maxSkew after that, in
	// whole seconds.
	const keep = (2*maxSkew + 1) * time.Second
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.After(p.sweep) {
		for s, at := range p.seen {
			if now.Sub(at) > keep {
				delete(p.seen, s)
			}
		}
		p.sweep = now.Add(keep)
	}
	if _, ok := p.seen[string(salt)]; ok {
		return false
	}
	p.seen[string(salt)] = now
	return true
}

// chunks seals or opens the chunks of one direction. The nonce counts them.
type chunks struct {
	aead  cipher.AEAD
	nonce [12]byte
}

func (c *chunks) seal(dst, plain []byte) []byte {
	defer c.next()
	return c.aead.Seal(dst, c.nonce[:], plain, nil)
}

func (c *chunks) open(sealed []byte) ([]byte, error) {
	defer c.next()
	return c.aead.Open(sealed[:0], c.nonce[:], sealed, nil)
}

func (c *chunks) next() {
	for i := range c.nonce {
		if c.nonce[i]++; c.nonce[i] != 0 {
			return
		}
	}
}

// stream is the plain side of an accepted connection. One goroutine may read
// while another writes.
type stream struct {
	net.Conn
	key  *key
	salt []byte // of the request, the answer has to repeat it

	in     chunks
	inBuf  []byte
	unread []byte

	out    chunks
	outBuf []byte
}

// accept reads the header of a request. The specification wants it to arrive
// in a single read, but frp cuts the stream anew, so here it may come in parts.
func accept(conn net.Conn, k *key) (s *stream, target string, err error) {
	s = &stream{Conn: conn, key: k, salt: make([]byte, len(k.psk))}
	if _, err = io.ReadFull(conn, s.salt); err != nil {
		return nil, "", err
	}
	s.in.aead = k.session(s.salt)
	// Type, time, and length of the variable header.
	b, err := s.readChunk(1 + 8 + 2)
	if err != nil {
		return nil, "", err
	}
	if b[0] != 0 {
		return nil, "", errors.New("not a request")
	}
	if err = checkTime(b[1:]); err != nil {
		return nil, "", err
	}
	// Only a request that proved to know the key may fill the pool.
	if !salts.add(s.salt) {
		return nil, "", errors.New("repeated request")
	}
	if b, err = s.readChunk(int(binary.BigEndian.Uint16(b[9:]))); err != nil {
		return nil, "", err
	}
	// Address, padding, and the first payload. One of the last two must be there.
	target, b, ok := parseAddress(b)
	if !ok || len(b) <= 2 || len(b)-2 < int(binary.BigEndian.Uint16(b)) {
		return nil, "", errors.New("malformed header")
	}
	s.unread = b[2+binary.BigEndian.Uint16(b):]
	return s, target, nil
}

// readChunk returns the next chunk, which has n bytes of content. They are
// valid until the next call.
func (s *stream) readChunk(n int) ([]byte, error) {
	if cap(s.inBuf) < n+tagSize {
		s.inBuf = make([]byte, n+tagSize)
	}
	b := s.inBuf[:n+tagSize]
	if _, err := io.ReadFull(s.Conn, b); err != nil {
		return nil, err
	}
	return s.in.open(b)
}

func (s *stream) Read(p []byte) (int, error) {
	for len(s.unread) == 0 {
		b, err := s.readChunk(2)
		if err != nil {
			return 0, err
		}
		if s.unread, err = s.readChunk(int(binary.BigEndian.Uint16(b))); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.unread)
	s.unread = s.unread[n:]
	return n, nil
}

func (s *stream) Write(p []byte) (written int, err error) {
	for len(p) > 0 {
		payload := p[:min(len(p), 0xffff)]
		size := binary.BigEndian.AppendUint16(nil, uint16(len(payload)))
		b := s.outBuf[:0]
		if s.out.aead == nil {
			salt := make([]byte, len(s.salt))
			_, _ = rand.Read(salt)
			s.out.aead = s.key.session(salt)
			b = append(b, salt...)
			size = append(append(appendNow([]byte{1}), s.salt...), size...)
		}
		s.outBuf = s.out.seal(s.out.seal(b, size), payload)
		if _, err = s.Conn.Write(s.outBuf); err != nil {
			return written, err
		}
		written += len(payload)
		p = p[len(payload):]
	}
	return written, nil
}
