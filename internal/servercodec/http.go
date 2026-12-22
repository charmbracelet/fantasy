package servercodec

import (
	"encoding/json/jsontext"
	"io"
	"iter"
	"maps"
	"net/http"
	"slices"

	"charm.land/fantasy/v2"
)

// The content types of the api packages' replies.
const (
	ContentTypeJSON = "application/json"
	ContentTypeSSE  = "text/event-stream"
)

// Encoder is what WriteStream needs of an api package's StreamEncoder.
type Encoder interface {
	Event(fantasy.Event) error
	Fail(error) error
}

// WriteStream answers an HTTP request with stream, encoded by the encoder
// newEnc makes for w. Like fantasy.WithRetry it holds EventStart and the
// merged EventUsage back until the first output, so nothing is committed
// while the upstream can still refuse the call: an error before then goes to
// writeErr, which answers with a real status, and WriteStream returns nil
// and the error. A second EventStart before output replaces the first and
// drops its usage, as in fantasy.Accumulator. EventKeepalive is dropped
// until output, since writing one would commit the 200. A second EventStart
// after output restarts the parts of the response returned, not its usage,
// since the upstream bills what it already reported. The client cannot take
// back what it was sent, so an encoder refuses a part that starts again
// (Contract).
//
// The first output commits status 200 with contentType. An error after that,
// of the stream or of the encoder, ends the reply through Encoder.Fail. A
// stream that ends without EventFinish fails with fantasy.ErrNoFinish, before
// output or after. The response returned once output began is what the
// stream delivered, complete or not, for the caller to bill.
func WriteStream(w http.ResponseWriter, contentType string, stream iter.Seq2[fantasy.Event, error], newEnc func(io.Writer) Encoder, writeErr func(http.ResponseWriter, error)) (*fantasy.Response, error) {
	var (
		enc Encoder // nil until the first output
		h   held
		acc fantasy.Accumulator
		// banked is the usage of responses a later EventStart replaced.
		banked  fantasy.Usage
		started bool
	)
	send := func(ev fantasy.Event) error {
		if ev.Kind == fantasy.EventStart {
			if started {
				banked = banked.Add(acc.Response().Usage)
			}
			started = true
		}
		// Counted even when the write fails: the upstream produced it.
		acc.Add(ev)
		return enc.Event(ev)
	}
	billed := func() *fantasy.Response {
		resp := acc.Response()
		resp.Usage = banked.Add(resp.Usage)
		return resp
	}
	fail := func(err error) (*fantasy.Response, error) {
		if enc == nil {
			writeErr(w, err)
			return nil, err
		}
		// Its own error is a client that is gone or an encoder that already
		// ended; err is what the caller has to know.
		_ = enc.Fail(err)
		return billed(), err
	}
	for ev, err := range stream {
		if err != nil {
			return fail(err)
		}
		if enc == nil {
			if h.hold(ev) {
				continue
			}
			header := w.Header()
			header.Set("Content-Type", contentType)
			if contentType == ContentTypeSSE {
				header.Set("Cache-Control", "no-cache")
			}
			w.WriteHeader(http.StatusOK)
			enc = newEnc(w)
			if err := h.flush(send); err != nil {
				return fail(err)
			}
		}
		if err := send(ev); err != nil {
			return fail(err)
		}
	}
	if !acc.Finished() {
		return fail(fantasy.ErrNoFinish)
	}
	return billed(), nil
}

// held is what a stream sent before its first output. Usage is merged into a
// copy, so nothing the model yielded is aliased after it moved on.
type held struct {
	start    fantasy.Event
	usage    fantasy.Usage
	hasStart bool
	hasUsage bool
}

// hold keeps ev if it carries no output, and reports whether it did.
func (h *held) hold(ev fantasy.Event) bool {
	switch ev.Kind {
	case fantasy.EventStart:
		*h = held{start: ev, hasStart: true}
	case fantasy.EventUsage:
		if ev.Usage != nil {
			h.usage, h.hasUsage = h.usage.Merge(*ev.Usage), true
		}
	case fantasy.EventKeepalive:
	default:
		return false
	}
	return true
}

func (h *held) flush(send func(fantasy.Event) error) error {
	if h.hasStart {
		if err := send(h.start); err != nil {
			return err
		}
	}
	if h.hasUsage {
		u := h.usage
		return send(fantasy.Event{Kind: fantasy.EventUsage, Usage: &u})
	}
	return nil
}

// WriteJSON answers with status and a JSON body. header's members replace
// those w already has.
func WriteJSON(w http.ResponseWriter, status int, header http.Header, body []byte) error {
	h := w.Header()
	maps.Copy(h, header)
	h.Set("Content-Type", ContentTypeJSON)
	w.WriteHeader(status)
	_, err := w.Write(body)
	return err
}

// ExtraKeys returns the sorted names in an Options.Extra, nil when it holds
// none.
func ExtraKeys(extra map[string]jsontext.Value) []string {
	return slices.Sorted(maps.Keys(extra))
}

// DropExtra deletes every member of an Options.Extra not named in allow. An
// Extra left empty becomes nil.
func DropExtra(extra *map[string]jsontext.Value, allow []string) {
	maps.DeleteFunc(*extra, func(name string, _ jsontext.Value) bool { return !slices.Contains(allow, name) })
	if len(*extra) == 0 {
		*extra = nil
	}
}
