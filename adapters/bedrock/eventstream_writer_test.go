package bedrock

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
)

// TestEventStreamWriterExceptionClassified: the Converse stream reader (the
// decoder converseEvents builds) classifies an exception the writer framed
// by its :exception-type.
func TestEventStreamWriterExceptionClassified(t *testing.T) {
	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	if err := w.WriteException("throttlingException", []byte(`{"message":"Too many requests, please wait before trying again."}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	d := converseEvents(&http.Response{Body: io.NopCloser(bytes.NewReader(wire.Bytes()))}).(*decoder)
	if d.Next() {
		t.Fatalf("exception frame decoded as event %q", d.Event())
	}
	fe, ok := errors.AsType[*fantasy.Error](d.Err())
	if !ok || fe.Kind != fantasy.ErrRateLimit || fe.Code != "throttlingException" ||
		fe.API != converse.API || fe.Message != "Too many requests, please wait before trying again." {
		t.Fatalf("exception read back as %#v", d.Err())
	}
}

// TestEventStreamWriterExceptionAfterEvent: an exception can follow events
// in one stream, and the reader yields the events before it.
func TestEventStreamWriterExceptionAfterEvent(t *testing.T) {
	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	if err := w.Write("messageStart", []byte(`{"role":"assistant"}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteException("validationException", []byte(`{"message":"bad"}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	d := newDecoder(bytes.NewReader(wire.Bytes()), converse.API)
	d.raw = true
	var events []string
	for d.Next() {
		events = append(events, string(d.Event()))
	}
	if strings.Join(events, ",") != "messageStart" {
		t.Fatalf("events %q", events)
	}
	fe, ok := errors.AsType[*fantasy.Error](d.Err())
	if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Code != "validationException" {
		t.Fatalf("exception read back as %v", d.Err())
	}
}

// TestEventStreamWriterDocumented: the type is this package's own, so go
// doc lists its methods; an alias of an internal type showed none.
func TestEventStreamWriterDocumented(t *testing.T) {
	typ := reflect.TypeFor[*EventStreamWriter]()
	if pkg := typ.Elem().PkgPath(); pkg != "charm.land/fantasy/v2/adapters/bedrock" {
		t.Errorf("EventStreamWriter is declared in %s", pkg)
	}
	for _, name := range []string{"Write", "WriteException", "Flush"} {
		if _, ok := typ.MethodByName(name); !ok {
			t.Errorf("no method %s", name)
		}
	}
}
