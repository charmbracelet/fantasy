package bedrock

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/eventstream"
)

// The vectors in testdata/aws are aws-sdk-go-v2's eventstream test suite
// (aws/protocol/eventstream/testdata, Apache-2.0).

type awsVector struct {
	TotalLength   uint32 `json:"total_length"`
	HeadersLength uint32 `json:"headers_length"`
	Headers       []struct {
		Name  string         `json:"name"`
		Type  byte           `json:"type"`
		Value jsontext.Value `json:"value"`
	} `json:"headers"`
	Payload []byte `json:"payload"` // base64 in the JSON
}

// rawValue encodes a decoded vector header value as it appears on the wire.
func rawValue(t *testing.T, typ byte, v jsontext.Value) []byte {
	var n int64
	switch typ {
	case eventstream.TypeTrue, eventstream.TypeFalse:
		return nil
	case eventstream.TypeBytes, eventstream.TypeString, eventstream.TypeUUID:
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			t.Fatal(err)
		}
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if err := json.Unmarshal(v, &n); err != nil {
		t.Fatal(err)
	}
	switch typ {
	case eventstream.TypeByte:
		return []byte{byte(n)}
	case eventstream.TypeInt16:
		return binary.BigEndian.AppendUint16(nil, uint16(n))
	case eventstream.TypeInt32:
		return binary.BigEndian.AppendUint32(nil, uint32(n))
	}
	return binary.BigEndian.AppendUint64(nil, uint64(n))
}

func TestAWSVectorsPositive(t *testing.T) {
	files, _ := filepath.Glob("testdata/aws/encoded/positive/*")
	if len(files) != 5 {
		t.Fatalf("found %d vectors", len(files))
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			enc, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			dec, err := os.ReadFile(filepath.Join("testdata/aws/decoded/positive", filepath.Base(f)))
			if err != nil {
				t.Fatal(err)
			}
			var want awsVector
			if err := json.Unmarshal(dec, &want); err != nil {
				t.Fatal(err)
			}
			if int(want.TotalLength) != len(enc) || binary.BigEndian.Uint32(enc[4:]) != want.HeadersLength {
				t.Fatalf("vector lengths disagree")
			}
			fr := eventstream.Reader{R: bytes.NewReader(enc)}
			if !fr.Next() {
				t.Fatal(fr.Err)
			}
			if !bytes.Equal(fr.Payload, want.Payload) {
				t.Fatalf("payload %q, want %q", fr.Payload, want.Payload)
			}
			if len(fr.Headers) != len(want.Headers) {
				t.Fatalf("%d headers, want %d", len(fr.Headers), len(want.Headers))
			}
			for i, h := range want.Headers {
				got := fr.Headers[i]
				if string(got.Name) != h.Name || got.Type != h.Type || !bytes.Equal(got.Value, rawValue(t, h.Type, h.Value)) {
					t.Errorf("header %d: got %s/%d/% x, want %s/%d/%s", i, got.Name, got.Type, got.Value, h.Name, h.Type, h.Value)
				}
			}
			if fr.Next() || fr.Err == nil {
				t.Fatal("want EOF after one message")
			}
		})
	}
}

func TestAWSVectorsNegative(t *testing.T) {
	want := map[string]error{
		"corrupted_header_len": eventstream.ErrPreludeCRC,
		"corrupted_headers":    eventstream.ErrMessageCRC,
		"corrupted_length":     eventstream.ErrPreludeCRC,
		"corrupted_payload":    eventstream.ErrMessageCRC,
	}
	for name, sentinel := range want {
		t.Run(name, func(t *testing.T) {
			enc, err := os.ReadFile(filepath.Join("testdata/aws/encoded/negative", name))
			if err != nil {
				t.Fatal(err)
			}
			// The decoded file holds the expected error text.
			msg, _ := os.ReadFile(filepath.Join("testdata/aws/decoded/negative", name))
			d := newDecoder(bytes.NewReader(enc), messages.API)
			if d.Next() {
				t.Fatal("decoded a corrupt message")
			}
			if !errors.Is(d.Err(), sentinel) {
				t.Fatalf("got %v, want %v (%s)", d.Err(), sentinel, msg)
			}
		})
	}
}

// addAWSSeeds feeds the AWS vectors to a fuzz target.
func addAWSSeeds(f *testing.F) {
	files, _ := filepath.Glob("testdata/aws/encoded/*/*")
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
}
