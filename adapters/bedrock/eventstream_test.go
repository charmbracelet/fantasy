package bedrock

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"charm.land/fantasy/v2"
)

type hdr struct {
	name string
	typ  byte
	val  []byte // raw value; length prefix added for bytes and strings
}

func str(name, v string) hdr { return hdr{name, typeString, []byte(v)} }

// frame encodes one eventstream message with valid lengths and CRCs.
func frame(headers []hdr, payload []byte) []byte {
	var h []byte
	for _, x := range headers {
		h = append(h, byte(len(x.name)))
		h = append(h, x.name...)
		h = append(h, x.typ)
		if x.typ == typeBytes || x.typ == typeString {
			h = binary.BigEndian.AppendUint16(h, uint16(len(x.val)))
		}
		h = append(h, x.val...)
	}
	return rawFrame(h, payload)
}

func rawFrame(h, payload []byte) []byte {
	total := preludeLen + len(h) + len(payload) + 4
	b := binary.BigEndian.AppendUint32(nil, uint32(total))
	b = binary.BigEndian.AppendUint32(b, uint32(len(h)))
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
	b = append(append(b, h...), payload...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
}

func chunkFrame(event string) []byte {
	payload := `{"bytes":"` + base64.StdEncoding.EncodeToString([]byte(event)) + `","p":"abcdefgh"}`
	return frame([]hdr{str(":event-type", "chunk"), str(":content-type", "application/json"), str(":message-type", "event")}, []byte(payload))
}

func exceptionFrame(typ, payload string) []byte {
	return frame([]hdr{str(":exception-type", typ), str(":content-type", "application/json"), str(":message-type", "exception")}, []byte(payload))
}

func drain(d *Decoder) (events, types []string) {
	for d.Next() {
		events = append(events, string(d.Data()))
		types = append(types, string(d.Event()))
	}
	return
}

func TestDecoderChunks(t *testing.T) {
	ev := []string{
		`{"type":"message_start","message":{"id":"m"}}`,
		`{"index":0,"type":"content_block_delta","delta":{"type":"text_delta","text":"Olá 👋"}}`,
		`{"type":"message_stop"}`,
	}
	var stream []byte
	stream = append(stream, chunkFrame(ev[0])...)
	stream = append(stream, frame([]hdr{str(":event-type", "initial-response"), str(":message-type", "event")}, []byte("{}"))...)
	stream = append(stream, chunkFrame(ev[1])...)
	stream = append(stream, chunkFrame(ev[2])...)
	for name, r := range map[string]io.Reader{
		"whole":   bytes.NewReader(stream),
		"onebyte": iotest.OneByteReader(bytes.NewReader(stream)),
		"halves":  iotest.HalfReader(bytes.NewReader(stream)),
	} {
		t.Run(name, func(t *testing.T) {
			d := NewDecoder(r)
			got, types := drain(d)
			if err := d.Err(); err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, "\n") != strings.Join(ev, "\n") {
				t.Fatalf("got %q", got)
			}
			if want := []string{"message_start", "", "message_stop"}; strings.Join(types, ",") != strings.Join(want, ",") {
				t.Fatalf("types %q", types)
			}
		})
	}
}

func TestDecoderEscapedBase64(t *testing.T) {
	// Some JSON encoders escape '/' in strings.
	ev := []byte{0xff, 0xff, 0xfe} // base64 "///+"
	payload := `{"p":"x","bytes":"\/\/\/+"}`
	d := NewDecoder(bytes.NewReader(frame([]hdr{str(":message-type", "event"), str(":event-type", "chunk")}, []byte(payload))))
	if !d.Next() || !bytes.Equal(d.Data(), ev) {
		t.Fatalf("got %q err %v", d.Data(), d.Err())
	}
}

func TestDecoderAllHeaderTypes(t *testing.T) {
	// Every header type must parse even though only strings are read.
	hs := []hdr{
		{"t", typeTrue, nil}, {"f", typeFalse, nil},
		{"b", typeByte, []byte{0xcf}}, {"s", typeInt16, []byte{0, 42}},
		{"i", typeInt32, []byte{0, 0, 0xa0, 0x0c}}, {"l", typeInt64, []byte{0, 0, 0, 0, 2, 0x87, 0x57, 0xb2}},
		{"buf", typeBytes, []byte("I'm a little teapot!")}, {"ts", typeTimestamp, []byte{0, 0, 0, 0, 0, 0x84, 0x5f, 0xed}},
		{"u", typeUUID, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}},
		str(":message-type", "event"), str(":event-type", "chunk"),
	}
	d := NewDecoder(bytes.NewReader(frame(hs, []byte(`{"bytes":"e30="}`))))
	if !d.Next() || string(d.Data()) != "{}" {
		t.Fatalf("got %q err %v", d.Data(), d.Err())
	}
	if len(d.f.headers) != len(hs) {
		t.Fatalf("parsed %d headers", len(d.f.headers))
	}
	if d.Next() || d.Err() != nil {
		t.Fatalf("want clean end, got %v", d.Err())
	}
}

func TestDecoderErrors(t *testing.T) {
	good := chunkFrame(`{"type":"ping"}`)
	flip := func(i int) []byte { b := bytes.Clone(good); b[i] ^= 1; return b }
	huge := binary.BigEndian.AppendUint32(nil, MaxMessage+1)
	huge = binary.BigEndian.AppendUint32(huge, 0)
	huge = binary.BigEndian.AppendUint32(huge, crc32.ChecksumIEEE(huge))
	hlenBig := binary.BigEndian.AppendUint32(nil, 20)
	hlenBig = binary.BigEndian.AppendUint32(hlenBig, 5)
	hlenBig = binary.BigEndian.AppendUint32(hlenBig, crc32.ChecksumIEEE(hlenBig))

	tests := []struct {
		name  string
		in    []byte
		kind  fantasy.ErrorKind
		cause error
		code  string
		msg   string
	}{
		{"prelude crc", flip(2), fantasy.ErrTransient, ErrPreludeCRC, "", ""},
		{"message crc", flip(len(good) - 10), fantasy.ErrTransient, ErrMessageCRC, "", ""},
		{"truncated prelude", good[:7], fantasy.ErrTransient, io.ErrUnexpectedEOF, "", ""},
		{"truncated body", good[:len(good)-1], fantasy.ErrTransient, io.ErrUnexpectedEOF, "", ""},
		{"huge length", huge, fantasy.ErrTransient, ErrFrame, "", ""},
		{"headers longer than message", hlenBig, fantasy.ErrTransient, ErrFrame, "", ""},
		{"too short", rawFrame(nil, nil)[:12], fantasy.ErrTransient, io.ErrUnexpectedEOF, "", ""},
		{"bad header type", rawFrame([]byte{1, 'x', 42}, nil), fantasy.ErrTransient, ErrFrame, "", ""},
		{"header overruns", rawFrame([]byte{1, 'x', typeString, 0, 9, 'a'}, nil), fantasy.ErrTransient, ErrFrame, "", ""},
		{"no message type", frame(nil, []byte("{}")), fantasy.ErrTransient, ErrFrame, "", "eventstream message without :message-type"},
		{"bad base64", frame([]hdr{str(":message-type", "event"), str(":event-type", "chunk")}, []byte(`{"bytes":"!!"}`)), fantasy.ErrTransient, nil, "", "bad chunk payload"},
		{"no bytes member", frame([]hdr{str(":message-type", "event"), str(":event-type", "chunk")}, []byte(`{"p":"x"}`)), fantasy.ErrTransient, ErrFrame, "", "bad chunk payload"},
		{"throttling", exceptionFrame("throttlingException", `{"message":"Too many requests, please wait before trying again."}`), fantasy.ErrRateLimit, nil, "throttlingException", "Too many requests, please wait before trying again."},
		{"model stream error", exceptionFrame("modelStreamErrorException", `{"message":"boom","originalStatusCode":500}`), fantasy.ErrTransient, nil, "modelStreamErrorException", "boom"},
		{"service unavailable", exceptionFrame("serviceUnavailableException", `{"Message":"try later"}`), fantasy.ErrOverloaded, nil, "serviceUnavailableException", "try later"},
		{"validation", exceptionFrame("validationException", `{"message":"bad"}`), fantasy.ErrInvalidRequest, nil, "validationException", "bad"},
		{"too long", exceptionFrame("validationException", `{"message":"Input is too long for requested model."}`), fantasy.ErrContextOverflow, nil, "validationException", "Input is too long for requested model."},
		{"access denied", exceptionFrame("accessDeniedException", `{}`), fantasy.ErrAuth, nil, "accessDeniedException", ""},
		{"type from payload", exceptionFrame("", `{"__type":"ThrottlingException","message":"m"}`), fantasy.ErrRateLimit, nil, "ThrottlingException", "m"},
		{"error message", frame([]hdr{str(":message-type", "error"), str(":error-code", "InternalFailure"), str(":error-message", "oops")}, nil), fantasy.ErrTransient, nil, "InternalFailure", "oops"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A good chunk first proves errors arrive after earlier events.
			d := NewDecoder(bytes.NewReader(append(bytes.Clone(good), tt.in...)))
			got, _ := drain(d)
			if len(got) != 1 {
				t.Fatalf("got %d events before error", len(got))
			}
			fe, ok := errors.AsType[*fantasy.Error](d.Err())
			if !ok {
				t.Fatalf("err %T %v", d.Err(), d.Err())
			}
			if fe.Kind != tt.kind || fe.Code != tt.code || fe.Message != tt.msg {
				t.Fatalf("got kind %v code %q msg %q", fe.Kind, fe.Code, fe.Message)
			}
			if tt.cause != nil && !errors.Is(fe, tt.cause) {
				t.Fatalf("cause %v, want %v", fe.Cause, tt.cause)
			}
			if d.Next() {
				t.Fatal("Next after error")
			}
		})
	}
}

func TestDecoderReadError(t *testing.T) {
	d := NewDecoder(io.MultiReader(bytes.NewReader(chunkFrame(`{}`)), iotest.ErrReader(io.ErrClosedPipe)))
	drain(d)
	if fantasy.KindOf(d.Err()) != fantasy.ErrTransient || !errors.Is(d.Err(), io.ErrClosedPipe) {
		t.Fatal(d.Err())
	}
}

// TestDecoderCassettes decodes the v1 Bedrock recordings and compares with
// golden events produced by an independent Python decoder.
func TestDecoderCassettes(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.eventstream")
	if len(files) == 0 {
		t.Fatal("no cassettes")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			gold, err := os.Open(strings.TrimSuffix(f, ".eventstream") + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			defer gold.Close()
			want := bufio.NewScanner(gold)
			want.Buffer(nil, 1<<20)
			d := NewDecoder(bytes.NewReader(raw))
			n := 0
			for d.Next() {
				if !want.Scan() {
					t.Fatalf("extra event %s", d.Data())
				}
				if !bytes.Equal(d.Data(), want.Bytes()) {
					t.Fatalf("event %d:\n got %s\nwant %s", n, d.Data(), want.Bytes())
				}
				if !bytes.Contains(d.Data(), append(append([]byte(`"type":"`), d.Event()...), '"')) || len(d.Event()) == 0 {
					t.Fatalf("event type %q for %s", d.Event(), d.Data())
				}
				n++
			}
			if err := d.Err(); err != nil {
				t.Fatal(err)
			}
			if want.Scan() {
				t.Fatalf("missing event %s", want.Bytes())
			}
		})
	}
}

func FuzzDecoder(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.eventstream")
	for _, p := range files {
		b, _ := os.ReadFile(p)
		f.Add(b)
	}
	addAWSSeeds(f)
	f.Add(chunkFrame(`{"type":"x"}`))
	f.Add(exceptionFrame("throttlingException", `{"message":"m"}`))
	f.Add(rawFrame(nil, nil))
	addAWSSeeds(f)
	f.Fuzz(func(t *testing.T, b []byte) {
		d := NewDecoder(bytes.NewReader(b))
		n := 0
		for d.Next() {
			n += len(d.Data())
			_ = d.Event()
		}
		if err := d.Err(); err != nil {
			if _, ok := errors.AsType[*fantasy.Error](err); !ok {
				t.Fatalf("non-fantasy error %T", err)
			}
		}
		if n > len(b) {
			t.Fatalf("decoded %d bytes from %d", n, len(b))
		}
	})
}

// FuzzFrame builds frames with valid CRCs so the fuzzer reaches header and
// payload parsing, which random bytes almost never do.
func FuzzFrame(f *testing.F) {
	ok := frame([]hdr{str(":message-type", "event"), str(":event-type", "chunk")}, nil)
	h := ok[preludeLen : len(ok)-4]
	f.Add(h, []byte(`{"bytes":"e30="}`))
	f.Add(h, []byte(`{"bytes":"\/\/\/+","p":{"x":[1]}}`))
	f.Add(frame([]hdr{str(":message-type", "exception"), str(":exception-type", "throttlingException")}, nil)[preludeLen:], []byte(`{"message":"m"}`))
	f.Add([]byte{1, 'x', typeUUID}, []byte{})
	f.Fuzz(func(t *testing.T, h, payload []byte) {
		if len(h)+len(payload) > 1<<16 {
			return
		}
		in := append(rawFrame(h, payload), rawFrame(h, payload)...)
		d := NewDecoder(bytes.NewReader(in))
		for d.Next() {
			if len(d.Data()) > len(payload) {
				t.Fatalf("data %d longer than payload %d", len(d.Data()), len(payload))
			}
		}
		if err := d.Err(); err != nil {
			if _, ok := errors.AsType[*fantasy.Error](err); !ok {
				t.Fatalf("non-fantasy error %T", err)
			}
		}
	})
}

func BenchmarkDecoder(b *testing.B) {
	const n = 5000
	var stream []byte
	stream = append(stream, chunkFrame(`{"type":"message_start","message":{"model":"claude-haiku-4-5-20251001","id":"msg_bdrk_01","type":"message","role":"assistant","content":[],"usage":{"input_tokens":16,"output_tokens":5}}}`)...)
	for range n - 2 {
		stream = append(stream, chunkFrame(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello there, a few words of text"}}`)...)
	}
	stream = append(stream, chunkFrame(`{"type":"message_stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":16,"outputTokenCount":18}}`)...)
	r := bytes.NewReader(stream)
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	for b.Loop() {
		r.Reset(stream)
		d := NewDecoder(r)
		got := 0
		for d.Next() {
			got++
		}
		if got != n || d.Err() != nil {
			b.Fatal(got, d.Err())
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/event")
}

// BenchmarkStream is the whole client path over a 5000-delta eventstream:
// transport, decoder and the messages event machine.
func BenchmarkStream(b *testing.B) {
	const n = 5000
	var body []byte
	body = append(body, chunkFrame(`{"type":"message_start","message":{"model":"claude-haiku-4-5-20251001","id":"msg_bdrk_01","type":"message","role":"assistant","content":[],"usage":{"input_tokens":16,"output_tokens":5}}}`)...)
	body = append(body, chunkFrame(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)...)
	for range n {
		body = append(body, chunkFrame(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello there, a few words of text"}}`)...)
	}
	body = append(body, chunkFrame(`{"type":"content_block_stop","index":0}`)...)
	body = append(body, chunkFrame(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5000}}`)...)
	body = append(body, chunkFrame(`{"type":"message_stop"}`)...)
	c := New("us-east-1", APIKey("k"))
	c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}
	req := &fantasy.Request{Model: "us.anthropic.claude-haiku-4-5-20251001-v1:0", MaxTokens: 10, Messages: []fantasy.Message{fantasy.User("hi")}}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		deltas := 0
		for ev, err := range c.Stream(context.Background(), req) {
			if err != nil {
				b.Fatal(err)
			}
			if ev.Kind == fantasy.EventTextDelta {
				deltas++
			}
		}
		if deltas != n {
			b.Fatal(deltas)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/delta")
}

// FuzzChunk checks the fast chunk path against the general JSON path.
func FuzzChunk(f *testing.F) {
	f.Add([]byte(`{"bytes":"eyJ0eXBlIjoicGluZyJ9","p":"abcdefgh"}`))
	f.Add([]byte(`{"bytes":"e30="}`))
	f.Add([]byte(`{"bytes":"e30=","p":"a\"b"}`))
	f.Add([]byte(`{"bytes":"\/\/\/+","p":"x"}`))
	f.Add([]byte(`{"bytes":"e30=","p":"x","q":1}`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		src, ok := fastChunk(payload)
		if !ok {
			return
		}
		var fast, slow Decoder
		ferr := fast.decode64(src)
		// Force the general path by hiding the fast-path prefix shape.
		serr := slow.chunk(append([]byte(" "), payload...))
		if (ferr == nil) != (serr == nil) {
			t.Fatalf("fast err %v, slow err %v for %q", ferr, serr, payload)
		}
		if ferr == nil && !bytes.Equal(fast.data, slow.data) {
			t.Fatalf("fast %q, slow %q", fast.data, slow.data)
		}
	})
}
