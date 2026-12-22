package wire

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/transport"
)

// AnnotateError completes an error that ends a stream with the response's
// headers and request id, as status errors carry them. An error that
// already names them keeps what it has.
func AnnotateError(err error, header http.Header) error {
	if fe, ok := err.(*fantasy.Error); ok && header != nil {
		if fe.Header == nil {
			fe.Header = header
		}
		if fe.RequestID == "" {
			fe.RequestID = transport.RequestID(header)
		}
	}
	return err
}

// Trailer returns the response's trailers, nil when it has none: an empty
// trailer map is not a trailer worth reporting.
func Trailer(resp *http.Response) http.Header {
	if resp != nil && len(resp.Trailer) > 0 {
		return resp.Trailer
	}
	return nil
}

// How much body, and time, DrainTrailer gives a server to end a reply it
// has already finished: longer when its header promised trailers.
const (
	drainMax      = 4 << 10
	drainWait     = 250 * time.Millisecond
	drainDeclared = 2 * time.Second
)

// DrainTrailer is Trailer for a stream that ended at an event rather than
// at the end of the body ([DONE], message_stop): net/http fills Trailer only
// once the body is read to io.EOF, so it reads what is left first. A server
// may hold the connection open after its last event, so the read is bounded
// in bytes and time: closing the body stops one still waiting, and a reply
// that did not end by then has no trailers. A custom http.RoundTripper's
// body must therefore unblock a pending Read on Close. The caller must read
// nothing more.
func DrainTrailer(resp *http.Response) http.Header {
	if resp == nil {
		return nil
	}
	wait := drainWait
	if len(resp.Trailer) > 0 { // the names, until the values arrive
		wait = drainDeclared
	}
	t := time.AfterFunc(wait, func() { _ = resp.Body.Close() })
	// One byte past the bound, so a rest of exactly drainMax reaches its end.
	_, err := io.CopyN(io.Discard, resp.Body, drainMax+1)
	if !t.Stop() || err != io.EOF {
		return nil // at most the declared names, without values
	}
	return Trailer(resp)
}

// FinishInfo fills *fin with the Info of EventFinish and returns it, or
// returns nil when there is nothing to report: no raw stop reason, no
// finish message, no trailers and no captured members. fin is the
// stream's own field, so finishing allocates nothing. extra is copied
// only with capture (Request.CaptureExtra).
func FinishInfo(fin *fantasy.ResponseInfo, raw, msg string, trailer http.Header, extra map[string]jsontext.Value, capture bool) *fantasy.ResponseInfo {
	if raw == "" && msg == "" && trailer == nil && len(extra) == 0 {
		return nil
	}
	if capture {
		*fin = fantasy.ResponseInfo{FinishRaw: raw, FinishMessage: msg, Trailer: trailer, Extra: jsonr.CloneInfo(extra)}
	} else {
		*fin = fantasy.ResponseInfo{FinishRaw: raw, FinishMessage: msg, Trailer: trailer}
	}
	return fin
}
