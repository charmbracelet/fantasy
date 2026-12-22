package transport

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"sync"
)

// MinCompressSize is the smallest body worth compressing: below it the
// saving is smaller than the Content-Encoding header.
const MinCompressSize = 1 << 10

// gzipLevel trades ratio for CPU on the critical path of every request.
const gzipLevel = 6

// Compressor encodes request bodies for Client.Compress. Implementations
// must be safe for concurrent use and must not retain body after
// returning, because the caller may reuse it.
type Compressor interface {
	// Compress returns body encoded for the wire and its Content-Encoding,
	// or ok false to send body as is. It may set headers on req that
	// describe the encoding; Auth sees them. The returned slice must stay
	// valid and unchanged until the request finishes: net/http may still be
	// writing it after Post returns, and a redirect or resend reads it again.
	Compress(req *http.Request, body []byte) (out []byte, encoding string, ok bool)
}

// Observer is an optional Compressor extension for compressors that learn
// from the server, such as dictionary compressors.
type Observer interface {
	// Observe sees every response (status and headers only; it must not
	// read the body) together with the plain body of that request.
	// Returning true on a 400 or 415 to a compressed body asks for one
	// more Compress before Post falls back to the next compressor or the
	// plain body; return it only for a signal that the server rejected the
	// encoding before doing any work (e.g. a dictionary miss), never for
	// a generic 400.
	Observe(req *http.Request, body []byte, resp *http.Response) (retry bool)
}

// Chain returns a Compressor that tries cs in order, skipping nils. An
// empty chain (or one holding only nils) returns nil, meaning no
// compression; a single remaining compressor is returned as is. Nested
// chains are flattened.
//
// Used as Client.Compress, a chain falls through: on a 415 (Unsupported
// Media Type) or an Observer-requested 400, the first rejection after one
// Observer resend (a dictionary miss, say) moves to the next member, and
// the body is sent plain once every member is done. At most one Observer
// resend happens per request, then each rejection advances a member, so a
// server answering 415 forever cannot loop. Used directly, Compress
// returns the first member's successful encoding, and Observe forwards
// responses to every Observer member.
func Chain(cs ...Compressor) Compressor {
	out := make([]Compressor, 0, len(cs))
	for _, c := range cs {
		switch c := c.(type) {
		case nil:
		case chain:
			for _, sub := range c {
				if sub != nil {
					out = append(out, sub)
				}
			}
		default:
			out = append(out, c)
		}
	}
	switch len(out) {
	case 0:
		return nil
	case 1:
		return out[0]
	}
	return chain(out)
}

// chain is an ordered fallback list. It is a named slice rather than a
// struct so its runtime type stays small in binaries that link
// Client.Post without using Chain.
type chain []Compressor

func (c chain) Compress(req *http.Request, body []byte) ([]byte, string, bool) {
	for _, comp := range c {
		if out, enc, ok := comp.Compress(req, body); ok {
			return out, enc, true
		}
	}
	return nil, "", false
}

// Observe forwards the response to each Observer member, reporting
// whether any asked for one more resend.
func (c chain) Observe(req *http.Request, body []byte, resp *http.Response) bool {
	retry := false
	for _, comp := range c {
		if o, ok := comp.(Observer); ok && o.Observe(req, body, resp) {
			retry = true
		}
	}
	return retry
}

// split returns the first member and the fallback after it. Client.Post
// walks the chain with it, so it knows which member encoded the body and
// a rejection moves past that one, not one that declined. A chain has at
// least two members.
func (c chain) split() (first, rest Compressor) {
	if len(c) == 2 {
		return c[0], c[1]
	}
	return c[0], c[1:]
}

// Gzip compresses bodies of at least MinCompressSize with gzip level 6.
// The zero value is ready and safe for concurrent use.
type Gzip struct {
	writers sync.Pool
}

// Compress implements Compressor with the gzip coding.
func (g *Gzip) Compress(_ *http.Request, body []byte) ([]byte, string, bool) {
	if len(body) < MinCompressSize {
		return nil, "", false
	}
	// Not pooled: net/http may still be writing it after Do returns.
	var buf bytes.Buffer
	buf.Grow(len(body)/4 + 64)
	zw, _ := g.writers.Get().(*gzip.Writer)
	if zw == nil {
		zw, _ = gzip.NewWriterLevel(&buf, gzipLevel)
	} else {
		zw.Reset(&buf)
	}
	_, err := zw.Write(body)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	zw.Reset(nil)
	g.writers.Put(zw)
	if err != nil || buf.Len() >= len(body) {
		return nil, "", false
	}
	return buf.Bytes(), "gzip", true
}
