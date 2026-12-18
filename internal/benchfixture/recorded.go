package benchfixture

import (
	_ "embed"
	"encoding/json/v2"
	"strings"
	"sync"
)

// recorded.json is generated from testdata/cassettes by
// `go test ./internal/benchfixture -run TestRecorded -update`; see
// gen_test.go for which cassettes feed which template.
//
//go:embed recorded.json
var recordedJSON []byte

// Placeholders the generator puts in templates. JSON text never contains
// a raw NUL, so they cannot collide with recorded bytes.
const (
	phDelta = "\x00D\x01" // a delta string, JSON-escaped, without quotes
	phFull  = "\x00F\x01" // the whole text of the part, JSON-escaped
	phIndex = "\x00I\x01" // block, tool or output index
	phID    = "\x00C\x01" // tool call id
	phName  = "\x00N\x01" // tool name
	phItem  = "\x00T\x01" // Responses item id
	phSeq   = "\x00S\x01" // Responses sequence_number
	phArgs  = "\x00A\x01" // a JSON object (generateContent functionCall args)
)

// Event is one recorded wire event: Name is the SSE event field or the
// eventstream :event-type (empty for data-only SSE), Data its payload.
type Event struct{ Name, Data string }

// apiRecord is what the generator keeps per wire API.
type apiRecord struct {
	// Templates maps a kind (e.g. "text", "tool_start") to recorded
	// events with placeholders; builders cycle through them.
	Templates map[string][]Event `json:"templates"`
	// Pools maps "text", "reasoning" and "args" to every recorded delta
	// string of that kind, in recording order.
	Pools map[string][]string `json:"pools"`
	// Sources lists the cassettes each kind came from, for provenance.
	Sources map[string][]string `json:"sources"`
}

var (
	recordedOnce sync.Once
	recordedAPIs map[string]*apiRecord
)

func record(api string) *apiRecord {
	recordedOnce.Do(func() {
		if err := json.Unmarshal(recordedJSON, &recordedAPIs); err != nil {
			panic("benchfixture: recorded.json: " + err.Error())
		}
	})
	r := recordedAPIs[api]
	if r == nil {
		panic("benchfixture: no recorded templates for " + api)
	}
	return r
}

func (r *apiRecord) tmpl(kind string, i int) Event {
	ts := r.Templates[kind]
	if len(ts) == 0 {
		panic("benchfixture: no template " + kind)
	}
	return ts[i%len(ts)]
}

// fill replaces placeholders in e; pairs are placeholder, value.
// It scans for the fixed 3-byte placeholders instead of building a
// strings.Replacer per event (the old code built one per frame, which
// dominated allocation in the session harness).
func fill(e Event, pairs ...string) Event {
	if strings.IndexByte(e.Data, 0) < 0 {
		return e
	}
	var b strings.Builder
	b.Grow(len(e.Data) + 16)
	s := e.Data
	for i := 0; i < len(s); {
		j := strings.IndexByte(s[i:], 0)
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		j += i
		b.WriteString(s[i:j])
		if j+3 <= len(s) {
			if k := matchKey(s[j:j+3], pairs); k >= 0 {
				b.WriteString(pairs[k+1])
				i = j + 3
				continue
			}
		}
		b.WriteByte(0)
		i = j + 1
	}
	e.Data = b.String()
	return e
}

// matchKey returns the pair index of placeholder key, or -1.
func matchKey(key string, pairs []string) int {
	for k := 0; k+1 < len(pairs); k += 2 {
		if pairs[k] == key {
			return k
		}
	}
	return -1
}
