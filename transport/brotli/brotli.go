// Package brotli adds brotli request compression to transport.Client, and
// dictionary compression for clients that re-upload a growing
// conversation every step.
//
// Dictionary compression uses the RFC 9842 "dcb" encoding in the request
// direction. RFC 9842 only defines the response direction, so the
// handshake is fantasy's own (the "fantasy dictionary protocol"):
//
//  1. The client marks a body it may build on with Store-As-Dictionary: ?1
//     and Repr-Digest: sha-256=:<base64 sha256 of the plain body>:.
//  2. A server running DecodeRequests keeps the decoded body and answers
//     2xx with Dictionary-Stored: :<base64 sha256>:;ttl=<seconds>. A body
//     it does not keep (over quota) is not acknowledged.
//  3. Only bodies acknowledged that way are used as dictionaries. The next
//     request is sent with Content-Encoding: dcb, Available-Dictionary:
//     :<base64 sha256>:, and a body of 0xff 'D' 'C' 'B', the 32-byte
//     SHA-256 of the dictionary, then a brotli stream that uses the
//     dictionary as a raw prefix (compound) dictionary.
//  4. A server that no longer holds the dictionary answers 400 with
//     Dictionary-Unavailable: ?1; the client forgets that dictionary (not
//     the others) and resends once as plain br.
//
// Servers that do not speak the protocol never send the acknowledgment,
// so a client never sends them dcb.
//
// Threat model: compressing attacker-influenced data next to secrets
// leaks the secrets through sizes (CRIME/BREACH). Servers keep
// dictionaries per authenticated scope (Options.Scope), so one account
// can never reference another's body. A DictCompressor lends any body it
// remembers to any later request with a shared prefix, so use one per
// trust domain (one user or account, as in Crush), never one shared
// across users whose conversations an attacker could partly write and
// whose request sizes they could observe.
package brotli

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	brrr "github.com/molecule-man/go-brrr"

	"charm.land/fantasy/v2/transport"
)

// Header names of the fantasy dictionary protocol (see package doc).
const (
	HeaderStore       = "Store-As-Dictionary"
	HeaderStored      = "Dictionary-Stored"
	HeaderUnavailable = "Dictionary-Unavailable"
	// HeaderAvailable and HeaderDigest are the RFC 9842 and RFC 9530 names.
	HeaderAvailable = "Available-Dictionary"
	HeaderDigest    = "Repr-Digest"
)

const (
	// level 4 is v1's choice: near q5 ratio at a fraction of the CPU.
	level = 4
	// dictLevel is 5 because q4 ignores compound dictionaries once the
	// input reaches 1 MiB (go-brrr, like C brotli, then switches to the
	// H54 hasher, which never looks at them).
	dictLevel = 5
	// lgwin 22 (4 MiB) compresses within 0.1% of 24 on conversation JSON
	// and keeps both ends' ring buffers small; RFC 9842 allows up to 24.
	lgwin = 22
)

// dcbMagic starts every dcb body (RFC 9842 section 4).
const dcbMagic = "\xffDCB"

// dcbHeaderLen is the magic plus the dictionary's SHA-256.
const dcbHeaderLen = 4 + sha256.Size

// Compressor compresses bodies of at least transport.MinCompressSize with
// brotli. The zero value is ready and safe for concurrent use.
type Compressor struct{}

// Compress implements transport.Compressor with the br coding.
func (Compressor) Compress(_ *http.Request, body []byte) ([]byte, string, bool) {
	return compressBr(body)
}

func compressBr(body []byte) ([]byte, string, bool) {
	if len(body) < transport.MinCompressSize {
		return nil, "", false
	}
	// brrr.Compress pools its encoders and passes the exact size hint.
	out, err := brrr.Compress(body, level)
	if err != nil || len(out) >= len(body) {
		return nil, "", false
	}
	return out, "br", true
}

// sfBytes formats a structured-field byte sequence (RFC 9651 3.3.5).
func sfBytes(b []byte) string {
	return ":" + base64.StdEncoding.EncodeToString(b) + ":"
}

var errBadField = errors.New("brotli: malformed structured field")

// parseSFHash parses ":<base64>:" holding a SHA-256, ignoring parameters,
// and returns the ttl parameter if present.
func parseSFHash(v string) (h [sha256.Size]byte, ttl time.Duration, err error) {
	item, params, _ := strings.Cut(strings.TrimSpace(v), ";")
	if len(item) < 2 || item[0] != ':' || item[len(item)-1] != ':' {
		return h, 0, errBadField
	}
	// Decode does not bound its output, so the length is checked first; 44
	// characters without padding still decode to 33 bytes, hence buf.
	if len(item)-2 != base64.StdEncoding.EncodedLen(sha256.Size) {
		return h, 0, errBadField
	}
	var buf [sha256.Size + 1]byte
	n, err := base64.StdEncoding.Decode(buf[:], []byte(item[1:len(item)-1]))
	if err != nil || n != sha256.Size {
		return h, 0, errBadField
	}
	copy(h[:], buf[:])
	for p := range strings.SplitSeq(params, ";") {
		k, val, _ := strings.Cut(strings.TrimSpace(p), "=")
		if k == "ttl" {
			if s, err := strconv.Atoi(val); err == nil && s > 0 {
				ttl = time.Duration(s) * time.Second
			}
		}
	}
	return h, ttl, nil
}

// parseDigest reads the sha-256 member of a Repr-Digest dictionary.
func parseDigest(v string) (h [sha256.Size]byte, ok bool) {
	for m := range strings.SplitSeq(v, ",") {
		k, val, _ := strings.Cut(strings.TrimSpace(m), "=")
		if k == "sha-256" {
			h, _, err := parseSFHash(val)
			return h, err == nil
		}
	}
	return h, false
}
