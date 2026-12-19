package wire

import (
	"encoding/json/jsontext"
	"net/http"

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

// FinishInfo fills *fin with the Info of EventFinish and returns it, or
// returns nil when there is nothing to report: no raw stop reason, no
// finish message, no trailers and no captured members. fin is the
// stream's own field, so finishing allocates nothing. extra is copied
// only with capture (Options.CaptureExtra).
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
