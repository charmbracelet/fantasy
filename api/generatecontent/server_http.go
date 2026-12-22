package generatecontent

import (
	"io"
	"iter"
	"net/http"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
)

// WriteStream answers a streaming request with stream, encoded by a
// StreamEncoder with opts, and returns the response it delivered, whose
// Usage is what to bill.
//
// Nothing is written until the model produces output, so an upstream that
// refuses the call (a 429, an overload), even after opening its stream, is
// answered by WriteError with a real status and Retry-After; WriteStream then
// returns nil and the error. The first output commits status 200 and
// Content-Type text/event-stream, or application/json with
// EncodeOptions.JSONArray.
//
// An error after that ends the stream with the API's error frame
// (StreamEncoder.Fail), and is returned with the response so far: the parts
// that ended and the usage reported. That includes a client that went away
// and a stream that ends without EventFinish (fantasy.ErrNoFinish). Either
// way the reply is complete: do not write to w again.
func WriteStream(w http.ResponseWriter, stream iter.Seq2[fantasy.Event, error], opts EncodeOptions) (*fantasy.Response, error) {
	contentType := servercodec.ContentTypeSSE
	if opts.JSONArray {
		contentType = servercodec.ContentTypeJSON
	}
	return servercodec.WriteStream(w, contentType, stream, func(w io.Writer) servercodec.Encoder { return NewStreamEncoder(w, opts) }, WriteError)
}

// WriteResponse answers a request that does not stream with resp, encoded by
// EncodeResponse. A response that cannot be encoded is answered by
// WriteError instead. It returns the encoding's error or the write's; the
// reply is complete either way.
func WriteResponse(w http.ResponseWriter, resp *fantasy.Response, opts EncodeOptions) error {
	body, err := EncodeResponse(resp, opts)
	if err != nil {
		WriteError(w, err)
		return err
	}
	return servercodec.WriteJSON(w, http.StatusOK, nil, body)
}

// WriteError answers a request with err as EncodeError encodes it: its
// status, its header (Retry-After) and the API's JSON error body. Use it for
// an error of DecodeRequest or of the upstream call, before anything else is
// written.
func WriteError(w http.ResponseWriter, err error) {
	status, header, body := EncodeError(err)
	_ = servercodec.WriteJSON(w, status, header, body) // a client that is gone needs no answer
}
