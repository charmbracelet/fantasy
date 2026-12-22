package brotli

import (
	"bufio"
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
	ErrBadDigest             = errors.New("Repr-Digest is malformed or lacks sha-256")
)

// Options tune DecodeRequests. The zero value is usable.
type Options struct {
	// MaxBody caps a decoded body; 0 means 64 MiB.
	MaxBody int64
	// MaxRatio caps decoded bytes per wire byte once RatioFloor bytes are
	// decoded; 0 means 100 (conversation JSON runs 3:1 to 10:1, bombs
	// thousands). For dcb, DictRatio times the dictionary's length is
	// allowed on top.
	MaxRatio int64
	// DictRatio is how many dictionary lengths a dcb body may decode to
	// beyond MaxRatio's allowance; 0 means 4. Content copied from the
	// dictionary costs almost no wire bytes: an agent re-reading files it
	// has already seen sends a body of up to twice the dictionary for a
	// few hundred bytes, which is the dictionary working, not a bomb. The
	// dictionary is the caller's own earlier body, so the amplification it
	// buys is bounded by what they already sent, and MaxBody caps it all.
	DictRatio int64
	// RatioFloor is decoded bytes before MaxRatio applies; 0 means 64 KiB.
	RatioFloor int64
	// Scope names the trust domain (the authenticated account) a request's
	// dictionaries belong to; it runs after any auth middleware placed
	// before DecodeRequests. It is required with a store. "" disables
	// dictionaries for that request: dcb is answered as a miss and nothing
	// is stored.
	Scope func(*http.Request) string
	// Error writes a rejection in the server's own envelope; nil means
	// http.Error. The miss signal header is already set when it runs.
	Error func(w http.ResponseWriter, r *http.Request, status int, err error)
}

// DecodeRequests decodes gzip, br and dcb request bodies before next sees
// them, and keeps bodies marked Store-As-Dictionary in store (which may be
// nil to disable dictionaries) once next answers 2xx. Other encodings pass
// through untouched, so the handler must answer 415 for them (clients
// resend uncompressed only on 415). It panics if store is set without
// opts.Scope.
func DecodeRequests(next http.Handler, store DictStore, opts Options) http.Handler {
	if store != nil && opts.Scope == nil {
		panic("brotli: DecodeRequests with a DictStore needs Options.Scope")
	}
	if opts.MaxBody <= 0 {
		opts.MaxBody = 64 << 20
	}
	if opts.DictRatio <= 0 {
		opts.DictRatio = 4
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
	if !ok || r.Body == nil || r.Body == http.NoBody {
		d.next.ServeHTTP(w, r)
		return
	}
	var scope string
	if d.store != nil {
		scope = d.opts.Scope(r)
	}
	// Without a scope there are no dictionaries for this request.
	dicts := d.store != nil && scope != ""
	keep := dicts && r.Header.Get(HeaderStore) == "?1"
	if enc == "" && !keep {
		d.next.ServeHTTP(w, r)
		return
	}
	body, err := d.decode(r, enc, scope, dicts)
	var hash [sha256.Size]byte
	if err == nil {
		if v := r.Header.Get(HeaderDigest); v != "" {
			want, ok := parseDigest(v)
			switch {
			case !ok:
				err = ErrBadDigest
			case sha256.Sum256(body) != want:
				err = ErrDigestMismatch
			}
			hash = want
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
	_ = r.Body.Close() // already read in full
	if keep {
		body = exact(body) // one right-sized copy serves the handler and the store
	}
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
	// Repeated lines mean the same as one comma-separated line (RFC 9110
	// 5.3): join them, for next too, so a chain is never read as its first
	// coding.
	if v := r.Header.Values("Content-Encoding"); len(v) > 1 {
		r.Header.Set("Content-Encoding", strings.Join(v, ", "))
	}
	v := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	switch v {
	case "", "identity":
		return "", true
	case "gzip", "br", "dcb":
		return v, true
	}
	return "", false
}

// maxCompressedOverhead is how many compressed bytes beyond MaxBody a
// body may carry before it is refused: enough for framing and codec
// overhead, small enough that a stream expanding to nothing cannot make
// the server read it forever.
const maxCompressedOverhead = 64 << 10

func (d *decoder) decode(r *http.Request, enc, scope string, dicts bool) ([]byte, error) {
	src := &countingReader{r: r.Body, max: d.opts.MaxBody + maxCompressedOverhead}
	// gzip reads a ByteReader without buffering past its member, which
	// lets us see trailing bytes; brotli gets the same view.
	in := bufio.NewReaderSize(src, 16<<10)
	var rd io.Reader = in
	var dictLen int64
	switch enc {
	case "gzip":
		zr, _ := d.gz.Get().(*gzip.Reader)
		var err error
		if zr == nil {
			zr, err = gzip.NewReader(in)
		} else {
			err = zr.Reset(in)
		}
		if err != nil {
			return nil, ErrNotDecodable
		}
		defer d.gz.Put(zr)
		zr.Multistream(false)
		rd = zr
	case "br":
		rd = brrr.NewReader(in)
	case "dcb":
		var hdr [dcbHeaderLen]byte
		if _, err := io.ReadFull(in, hdr[:]); err != nil || string(hdr[:4]) != dcbMagic {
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
		if dicts {
			dict, ok = d.store.Get(key)
		}
		if !ok {
			return nil, ErrDictionaryUnavailable
		}
		br, err := brrr.NewReaderOptions(in, brrr.ReaderOptions{Dictionaries: [][]byte{dict}})
		if err != nil {
			return nil, ErrNotDecodable
		}
		rd, dictLen = br, int64(len(dict))*d.opts.DictRatio
	}
	// Grow only with decoded output: Content-Length and dictionary size
	// are the client's claims, not evidence.
	buf := make([]byte, 0, 32<<10)
	for {
		if len(buf) == cap(buf) {
			grown := make([]byte, len(buf), min(2*int64(cap(buf)), d.opts.MaxBody+1))
			copy(grown, buf)
			buf = grown
		}
		n, err := rd.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		inflated := int64(len(buf))
		if inflated > d.opts.MaxBody ||
			(inflated > d.opts.RatioFloor && inflated > dictLen+src.n*d.opts.MaxRatio) {
			return nil, ErrTooLarge
		}
		if err == io.EOF {
			// One stream per body; trailing members or garbage are corruption.
			if enc != "" {
				if _, err := in.ReadByte(); err != io.EOF {
					return nil, ErrNotDecodable
				}
			}
			return buf, nil
		}
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return nil, ErrTooLarge
			}
			if enc == "" {
				return nil, err
			}
			return nil, errors.Join(ErrNotDecodable, err)
		}
	}
}

// exact returns b in a slice of its own length, so a stored dictionary
// retains no slack from decoding.
func exact(b []byte) []byte {
	if cap(b) == len(b) {
		return b
	}
	c := make([]byte, len(b))
	copy(c, b)
	return c
}

type countingReader struct {
	r   io.Reader
	n   int64
	max int64 // >0: compressed input cap
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.max > 0 && c.n > c.max {
		return 0, ErrTooLarge
	}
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
		if status < 300 && s.store.Put(s.key, s.body) {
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
