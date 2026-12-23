package shadowsocks

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
	"lukechampine.com/blake3"
)

const (
	tagSize = 16
	// maxSkew is how many seconds a message may be old, or ahead of the clock
	// of this node.
	maxSkew = 30
)

// key is the shared key of one tunnel with the ciphers of its method.
type key struct {
	psk []byte
	// session makes the cipher of one stream or UDP session from its own key.
	session func(salt []byte) cipher.AEAD
	// Datagrams of the AES methods have their first block encrypted by itself.
	// With ChaCha20 the whole datagram is sealed under the shared key instead.
	block  cipher.Block
	packet cipher.AEAD
}

// newKey never repeats the password in an error: errors are logged, and those
// of a tunnel are reported to the monitor.
func newKey(method, password string) (*key, error) {
	size, aead := 32, newGCM
	switch method {
	case "2022-blake3-aes-128-gcm":
		size = 16
	case "2022-blake3-aes-256-gcm":
	case "2022-blake3-chacha20-poly1305":
		aead = chacha20poly1305.New
	default:
		return nil, errors.New("method must be 2022-blake3-aes-128-gcm, 2022-blake3-aes-256-gcm or 2022-blake3-chacha20-poly1305")
	}
	psk, err := base64.StdEncoding.DecodeString(password)
	if err != nil || len(psk) != size {
		return nil, fmt.Errorf("password must be the output of: openssl rand -base64 %d", size)
	}
	k := &key{psk: psk}
	k.session = func(salt []byte) cipher.AEAD {
		subkey := make([]byte, size)
		blake3.DeriveKey(subkey, "shadowsocks 2022 session subkey", slices.Concat(psk, salt))
		return must(aead(subkey))
	}
	if method == "2022-blake3-chacha20-poly1305" {
		k.packet = must(chacha20poly1305.NewX(psk))
	} else {
		k.block = must(aes.NewCipher(psk))
	}
	return k, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// must unwraps a cipher. Making one only fails for a wrong key length, and
// every key here has the length its method asks for.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func appendNow(b []byte) []byte {
	return binary.BigEndian.AppendUint64(b, uint64(time.Now().Unix()))
}

func checkTime(b []byte) error {
	if skew := time.Now().Unix() - int64(binary.BigEndian.Uint64(b)); skew < -maxSkew || skew > maxSkew {
		return fmt.Errorf("timestamp is %d seconds behind the clock of this node, the limit is %d", skew, maxSkew)
	}
	return nil
}
