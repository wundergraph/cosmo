package caching

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// keyFormatVersion leads every key this package builds. A change to the key
// layout, to the meaning of any digest, or to the stored entry format (see
// entry.go) bumps it, and the reader must then still decode the older formats.
// Entries under an orphaned version are not deleted, they simply stop being
// asked for and fall out on their own TTL.
// 2: tiered surrogate keys, which a reader of 1 cannot decode.
// 3: orphans entries written under 2.
// 4: orphans entries written under 3, so a store can change its own entry
// layout (the Redis adapter's expiry header) without reading the old one.
//
// Layout: version ':' entity ':' selection, plus ':' privateID for an entry
// that belongs to one user, each a Digest in hex. The segment count keeps the
// two forms apart, so a private key never reads as a public one. Either form
// may carry '+' vary for a variant of a response that varies by request
// header; the separator differs so a variant never reads as a private key.
const keyFormatVersion = "4"

const (
	digestHex     = 2 * sha256.Size
	keyLen        = len(keyFormatVersion) + 1 + digestHex + 1 + digestHex
	privateKeyLen = keyLen + 1 + digestHex
	variantSep    = '+'
)

// Digest is the SHA-256 of one input to a key. Collision resistant, so two
// inputs cannot end up on one key, and fixed size, so raw inputs never reach
// the store.
type Digest [sha256.Size]byte

func DigestBytes(b []byte) Digest {
	return sha256.Sum256(b)
}

func DigestString(s string) Digest {
	return sha256.Sum256([]byte(s))
}

// DigestParts digests the parts in order, each led by its length, so no byte
// can move between parts unnoticed, whatever the parts contain.
func DigestParts(parts ...[]byte) Digest {
	h := sha256.New()
	var n [8]byte
	for _, part := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write(part)
	}
	var d Digest
	h.Sum(d[:0])
	return d
}

// Key builds the cache key for one entity within one fetch.
func Key(entity, selection Digest) string {
	buf := make([]byte, 0, keyLen)
	buf = appendKey(buf, entity, selection)
	return string(buf)
}

// PrivateKey builds the key for one entity within one fetch as seen by one
// user.
func PrivateKey(entity, selection, privateID Digest) string {
	buf := make([]byte, 0, privateKeyLen)
	buf = appendKey(buf, entity, selection)
	buf = append(buf, ':')
	buf = hex.AppendEncode(buf, privateID[:])
	return string(buf)
}

// VariantKey builds the key of one variant of the entry at base, a public or
// private key, for the request header values vary digests.
func VariantKey(base string, vary Digest) string {
	buf := make([]byte, 0, len(base)+1+digestHex)
	buf = append(buf, base...)
	buf = append(buf, variantSep)
	buf = hex.AppendEncode(buf, vary[:])
	return string(buf)
}

func appendKey(buf []byte, entity, selection Digest) []byte {
	buf = append(buf, keyFormatVersion...)
	buf = append(buf, ':')
	buf = hex.AppendEncode(buf, entity[:])
	buf = append(buf, ':')
	buf = hex.AppendEncode(buf, selection[:])
	return buf
}
