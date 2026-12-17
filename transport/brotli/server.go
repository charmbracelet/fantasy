package brotli

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	brrr "github.com/molecule-man/go-brrr"
)

// Errors DecodeRequests reports through Options.Error.
var (
	ErrNotDecodable          = errors.New("request body is not a decodable stream")
	ErrTooLarge              = errors.New("request body expands too far")
	ErrDictionaryUnavailable = errors.New("compression dictionary unavailable")
	ErrDictionaryMismatch    = errors.New("dcb dictionary hash does not match Available-Dictionary")
	ErrDigestMismatch        = errors.New("decoded body does not match Repr-Digest")
)

// Options tune DecodeRequests. The zero value is usable.
type Options struct {
	// MaxBody caps a decoded body; 0 means 64 MiB.
	MaxBody int64
	// MaxRatio caps decoded bytes per wire byte once RatioFloor bytes are
	// decoded; 0 means 100 (conversation JSON runs 3:1 to 10:1, bombs
	// thousands). For dcb the dictionary's length is allowed on top.
	MaxRatio int64
	// RatioFloor is decoded bytes before MaxRatio applies; 0 means 64 KiB.
	RatioFloor int64
	// Scope partitions dictionaries, e.g. by authenticated account; it runs
	// after any auth middleware placed before DecodeRequests. nil means one
	// shared scope.
	Scope func(*http.Request) string
	// Error writes a rejection in the server's own envelope; nil means
	// http.Error. The miss signal header is already set when it runs.
	Error func(w http.ResponseWriter, r *http.Request, status int, err error)
}

// DecodeRequests decodes gzip, br and dcb request bodies before next sees
// them, and keeps bodies marked Store-As-Dictionary in store (which may be
// nil to disable dictionaries) once next answers 2xx. Other encodings pass
// through untouched.
func DecodeRequests(next http.Handler, store DictStore, opts Options) http.Handler {
	if opts.MaxBody <= 0 {
		opts.MaxBody = 64 << 20
	}
	if opts.MaxRatio <= 0 {
		opts.MaxRatio = 100
	}
	if opts.RatioFloor <= 0 {
		opts.RatioFloor = 64 << 10
	}
	if opts.Error == nil {
		opts.Error = func(w http.ResponseWriter, _ *http.Request, status int, err error) {
			http.Error(w, err.Error(), status)
		}
	}
	return &decoder{next: next, store: store, opts: opts}
}

type decoder struct {
	next  http.Handler
	store DictStore
	opts  Options
	gz    sync.Pool
}

func (d *decoder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	enc, ok := encoding(r)
	keep := d.store != nil && r.Header.Get(HeaderStore) == "?1"
	if !ok || (enc == "" && !keep) || r.Body == nil || r.Body == http.NoBody {
		d.next.ServeHTTP(w, r)
		return
	}
	var scope string
	if d.opts.Scope != nil {
		scope = d.opts.Scope(r)
	}
	body, err := d.decode(r, enc, scope)
	var hash [sha256.Size]byte
	if err == nil {
		if want, ok := parseDigest(r.Header.Get(HeaderDigest)); ok {
			if hash = sha256.Sum256(body); hash != want {
				err = ErrDigestMismatch
			}
		} else if keep {
			hash = sha256.Sum256(body)
		}
	}
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, ErrTooLarge):
			status = http.StatusRequestEntityTooLarge
		case errors.Is(err, ErrDictionaryUnavailable):
			w.Header().Set(HeaderUnavailable, "?1")
		}
		d.opts.Error(w, r, status, err)
		return
	}
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	r.Header.Del("Content-Encoding")
	r.Header.Del(HeaderAvailable)
	if keep {
		ack := sfBytes(hash[:])
		if t, ok := d.store.(interface{ TTL() time.Duration }); ok {
			ack += ";ttl=" + strconv.Itoa(int(t.TTL().Seconds()))
		}
		sw := &storingWriter{ResponseWriter: w, store: d.store, key: DictKey{scope, hash}, body: body, ack: ack}
		d.next.ServeHTTP(sw, r)
		// A handler that writes nothing gets an implicit 200.
		if !sw.wroteHeader {
			sw.WriteHeader(http.StatusOK)
		}
		return
	}
	d.next.ServeHTTP(w, r)
}

// encoding returns the single encoding r's body carries, or false for
// encodings (and chains) this middleware leaves alone.
func encoding(r *http.Request) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	switch v {
	case "", "identity":
		return "", true
	case "gzip", "br", "dcb":
		return v, true
	}
	return "", false
}

func (d *decoder) decode(r *http.Request, enc, scope string) ([]byte, error) {
	src := &countingReader{r: r.Body}
	var rd io.Reader = src
	var dictLen int64
	switch enc {
	case "gzip":
		zr, _ := d.gz.Get().(*gzip.Reader)
		var err error
		if zr == nil {
			zr, err = gzip.NewReader(src)
		} else {
			err = zr.Reset(src)
		}
		if err != nil {
			return nil, ErrNotDecodable
		}
		defer d.gz.Put(zr)
		// One member per body; anything after it is corruption.
		zr.Multistream(false)
		rd = zr
	case "br":
		rd = brrr.NewReader(src)
	case "dcb":
		var hdr [dcbHeaderLen]byte
		if _, err := io.ReadFull(src, hdr[:]); err != nil || string(hdr[:4]) != dcbMagic {
			return nil, ErrNotDecodable
		}
		key := DictKey{Scope: scope, Hash: [sha256.Size]byte(hdr[4:])}
		if v := r.Header.Get(HeaderAvailable); v != "" {
			if h, _, err := parseSFHash(v); err != nil || h != key.Hash {
				return nil, ErrDictionaryMismatch
			}
		}
		var dict []byte
		ok := false
		if d.store != nil {
			dict, ok = d.store.Get(key)
		}
		if !ok {
			return nil, ErrDictionaryUnavailable
		}
		br, err := brrr.NewReaderOptions(src, brrr.ReaderOptions{Dictionaries: [][]byte{dict}})
		if err != nil {
			return nil, ErrNotDecodable
		}
		rd, dictLen = br, int64(len(dict))
	}
	// Size for the common case: a dcb body is its dictionary plus a little.
	size := dictLen + 64<<10
	if r.ContentLength > 0 {
		size += min(r.ContentLength*4, d.opts.MaxBody)
	}
	buf := make([]byte, 0, min(size, d.opts.MaxBody+1))
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := rd.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		inflated := int64(len(buf))
		if inflated > d.opts.MaxBody ||
			(inflated > d.opts.RatioFloor && inflated > dictLen+src.n*d.opts.MaxRatio) {
			return nil, ErrTooLarge
		}
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			if enc == "" {
				return nil, err
			}
			return nil, errors.Join(ErrNotDecodable, err)
		}
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// storingWriter stores the body when the handler commits to a 2xx, before
// the client can see it, so the client's next request finds it.
type storingWriter struct {
	http.ResponseWriter
	store       DictStore
	key         DictKey
	body        []byte
	ack         string
	wroteHeader bool
}

func (s *storingWriter) WriteHeader(status int) {
	if !s.wroteHeader && status >= 200 {
		s.wroteHeader = true
		if status < 300 {
			s.store.Put(s.key, s.body)
			s.Header().Set(HeaderStored, s.ack)
		}
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *storingWriter) Write(p []byte) (int, error) {
	if !s.wroteHeader {
		s.WriteHeader(http.StatusOK)
	}
	return s.ResponseWriter.Write(p)
}

// Flush keeps streaming handlers that assert http.Flusher working.
func (s *storingWriter) Flush() {
	if !s.wroteHeader {
		s.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(s.ResponseWriter).Flush()
}

func (s *storingWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
