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
	// more Compress before Post falls back to the plain body; return it
	// only for a signal that the server rejected the encoding before doing
	// any work (e.g. a dictionary miss), never for a generic 400.
	Observe(req *http.Request, body []byte, resp *http.Response) (retry bool)
}

// Gzip compresses bodies of at least MinCompressSize with gzip level 6.
// The zero value is ready and safe for concurrent use.
type Gzip struct {
	writers sync.Pool
}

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
