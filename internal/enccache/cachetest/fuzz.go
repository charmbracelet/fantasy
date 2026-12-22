package cachetest

import (
	"bytes"
	"encoding/json/jsontext"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// Encoder is one api package under test. Convert turns a fantasy request
// into the package's wire request (a pointer); Encode encodes a wire
// request with an optional cache and returns a copy of the body.
type Encoder struct {
	API     string
	Model   fantasy.Model // for NewEncodeCache
	Convert func(*fantasy.Request) (any, error)
	Encode  func(wire any, ec *fantasy.EncodeCache) ([]byte, error)
}

// Diff drives a conversation from data and, at every request, checks
// that encoding with a cache that has seen all earlier requests gives
// the bytes (or the error) of encoding without one. Between requests the
// conversation grows and is edited the ways callers edit it: appended
// steps, moved cache hints, rewritten text, byte slices changed in place,
// deleted and truncated history, a different model, other tools. The
// wire request is sometimes edited in place too, as Adapter.Prepare may,
// and sometimes reused for the next request instead of converted anew.
func Diff(t *testing.T, data []byte, e Encoder) {
	g := NewGen(data, e.API)
	ec := fantasy.NewEncodeCache(e.Model)
	if ec == nil {
		t.Fatalf("%T cannot use an EncodeCache", e.Model)
	}
	var w any
	for step := 0; g.More(); step++ {
		if w == nil || g.Intn(8) != 0 {
			req := g.Step()
			nw, err := e.Convert(req)
			if err != nil {
				g.Reject()
				continue
			}
			w = nw
		}
		if g.Intn(6) == 0 {
			Mutate(w, g)
		}
		got, gerr := e.Encode(w, ec)
		want, werr := e.Encode(w, nil)
		if (gerr == nil) != (werr == nil) || gerr != nil && gerr.Error() != werr.Error() {
			t.Fatalf("step %d: cached error %v, uncached %v", step, gerr, werr)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("step %d: cached body differs from uncached:\n got %.2000s\nwant %.2000s", step, got, want)
		}
	}
}

// Seeds are starting inputs for the fuzzers: long, mostly growing
// conversations and a few edit-heavy ones.
func Seeds() [][]byte {
	var seeds [][]byte
	for s := range 6 {
		b := make([]byte, 0, 600)
		x := uint32(s*7919 + 1)
		for range 600 {
			x = x*1664525 + 1013904223
			b = append(b, byte(x>>24))
		}
		seeds = append(seeds, b)
	}
	grow := bytes.Repeat([]byte{0, 1, 2, 3, 0, 4, 5, 6, 7, 1, 2}, 40)
	return append(seeds, grow)
}

// Gen turns fuzz input into a conversation that changes between requests.
type Gen struct {
	data []byte
	api  string
	req  fantasy.Request
	prev fantasy.Request
	n    int
}

// NewGen returns a generator reading data, with producers for api.
func NewGen(data []byte, api string) *Gen {
	g := &Gen{data: data, api: api}
	g.req = fantasy.Request{Model: "m1", MaxTokens: 100, System: []fantasy.Part{fantasy.TextPart("be brief")}}
	g.req.Tools = []fantasy.ToolSpec{g.tool(), g.tool()}
	return g
}

// More reports whether input is left.
func (g *Gen) More() bool { return len(g.data) > 0 }

func (g *Gen) byte() byte {
	if len(g.data) == 0 {
		return 0
	}
	b := g.data[0]
	g.data = g.data[1:]
	return b
}

// Intn returns a number in [0, n) from the input.
func (g *Gen) Intn(n int) int { return int(g.byte()) % n }

func (g *Gen) str() string {
	pool := [...]string{"", "hello", "a \"quoted\" \\ line\n\ttab", "héllo ☃ 𝄞", "bad \xff utf8", "<b>&amp;</b>", "\u2028\x00\x1f"}
	switch i := g.Intn(len(pool) + 2); {
	case i < len(pool):
		return pool[i]
	case i == len(pool):
		return strings.Repeat("long text with \"escapes\"\n", 1+g.Intn(200))
	default:
		g.n++
		return "s" + strconv.Itoa(g.n)
	}
}

func (g *Gen) id() string {
	g.n++
	return "call_" + strconv.Itoa(g.n)
}

func (g *Gen) json() jsontext.Value {
	switch g.Intn(6) {
	case 0:
		return jsontext.Value(`{"path":"/a\u00e9","n":[1,2.50]}`)
	case 1:
		return jsontext.Value(` { "x" : "y" } `)
	case 2:
		return jsontext.Value(`"not an object"`)
	case 3:
		return nil
	case 4:
		return jsontext.Value(`{"q":"` + g.str() + `"}`)
	}
	return jsontext.Value(`{}`)
}

func (g *Gen) producer() string {
	return [...]string{fantasy.ProducerOf(g.api, "m1"), fantasy.ProducerOf(g.api, "m2"), "other:m1", "", fantasy.ProducerOf(g.api, "m1") + "#tag"}[g.Intn(5)]
}

func (g *Gen) cache() *fantasy.CacheHint {
	switch g.Intn(4) {
	case 0:
		return &fantasy.CacheHint{}
	case 1:
		return &fantasy.CacheHint{TTL: time.Hour}
	}
	return nil
}

func (g *Gen) file() *fantasy.File {
	switch g.Intn(5) {
	case 0:
		return &fantasy.File{MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G', byte(g.n)}} //nolint:gosec // any byte will do
	case 1:
		return &fantasy.File{MediaType: "image/jpeg", URL: "https://example.com/a.jpg"}
	case 2:
		return &fantasy.File{MediaType: "application/pdf", Name: "doc", Data: []byte("%PDF-1.4")}
	case 3:
		return &fantasy.File{MediaType: "text/plain", Data: []byte(g.str())}
	}
	return &fantasy.File{MediaType: "audio/wav", Data: []byte("RIFF")}
}

func (g *Gen) part(role fantasy.Role) fantasy.Part {
	var p fantasy.Part
	switch role {
	case fantasy.RoleAssistant:
		switch g.Intn(6) {
		case 0, 1:
			p = fantasy.TextPart(g.str())
		case 2:
			r := &fantasy.Reasoning{Text: g.str(), Producer: g.producer()}
			if g.Intn(2) == 0 {
				r.Signature = []byte("sig" + strconv.Itoa(g.Intn(4)))
			}
			if g.Intn(4) == 0 {
				r.Encrypted = []byte("enc")
			}
			if g.Intn(2) == 0 {
				r.ID = "rs_" + strconv.Itoa(g.Intn(4))
			}
			p = fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: r}
		case 3, 4:
			c := fantasy.ToolCall{ID: g.id(), Name: "view", Input: g.json()}
			if g.Intn(6) == 0 {
				c.Input, c.Invalid = jsontext.Value(`"{\"trunc`+`"`), true
			}
			p = fantasy.ToolCallPart(c)
		default:
			p = fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: g.producer(), Type: "server_tool_use", Data: jsontext.Value(`{"type":"server_tool_use","id":"x"}`)}}
		}
	case fantasy.RoleTool:
		r := fantasy.ToolResult{CallID: "call_" + strconv.Itoa(g.Intn(g.n+1)), Name: "view", IsError: g.Intn(5) == 0}
		for range 1 + g.Intn(3) {
			if g.Intn(4) == 0 {
				r.Parts = append(r.Parts, fantasy.Part{Kind: fantasy.PartFile, File: g.file()})
			} else {
				r.Parts = append(r.Parts, fantasy.TextPart(g.str()))
			}
		}
		p = fantasy.ToolResultPart(r)
	default:
		switch g.Intn(5) {
		case 0:
			p = fantasy.Part{Kind: fantasy.PartFile, File: g.file()}
		case 1:
			p = fantasy.Part{} // unknown kind
		default:
			p = fantasy.TextPart(g.str())
		}
	}
	p.Cache = g.cache()
	return p
}

func (g *Gen) message() fantasy.Message {
	role := [...]fantasy.Role{fantasy.RoleUser, fantasy.RoleAssistant, fantasy.RoleAssistant, fantasy.RoleTool, fantasy.RoleTool, 0}[g.Intn(6)]
	m := fantasy.Message{Role: role}
	for range 1 + g.Intn(3) {
		m.Parts = append(m.Parts, g.part(role))
	}
	return m
}

func (g *Gen) tool() fantasy.ToolSpec {
	t := fantasy.ToolSpec{Name: "t" + strconv.Itoa(g.Intn(5)), Description: g.str(), Schema: jsontext.Value(`{"type":"object","properties":{"p":{"type":"string"}}}`), Cache: g.cache()}
	if g.Intn(4) == 0 {
		t.Extra = map[string]jsontext.Value{"strict": jsontext.Value("true")}
	}
	return t
}

// someBytes returns a byte slice in the conversation to edit in place:
// tool input, signatures, file data, schemas or Extra values.
func (g *Gen) someBytes() []byte {
	var all [][]byte
	for _, t := range g.req.Tools {
		all = append(all, t.Schema)
		for _, v := range t.Extra {
			all = append(all, v)
		}
	}
	for _, m := range g.req.Messages {
		for _, p := range m.Parts {
			switch {
			case p.ToolCall != nil:
				all = append(all, p.ToolCall.Input)
			case p.Reasoning != nil:
				all = append(all, p.Reasoning.Signature, p.Reasoning.Encrypted)
			case p.File != nil:
				all = append(all, p.File.Data)
			case p.Provider != nil:
				all = append(all, p.Provider.Data)
			}
		}
	}
	all = slices.DeleteFunc(all, func(b []byte) bool { return len(b) == 0 })
	if len(all) == 0 {
		return nil
	}
	return all[g.Intn(len(all))]
}

// Step edits the conversation once or a few times and returns the next
// request. Parts and byte slices are shared with earlier requests, as an
// app's history is.
func (g *Gen) Step() *fantasy.Request {
	g.prev = *g.req.Clone()
	r := &g.req
	for range 1 + g.Intn(2) {
		ms := r.Messages
		switch op := g.Intn(20) - 4; {
		case op < 6: // the common case: the agent appends
			r.Messages = append(r.Messages, g.message())
		case op == 6 && len(ms) > 0: // a cache breakpoint moves
			m := &ms[g.Intn(len(ms))]
			if len(m.Parts) > 0 {
				m.Parts[g.Intn(len(m.Parts))].Cache = g.cache()
			}
		case op == 7 && len(ms) > 0: // text rewritten
			m := &ms[g.Intn(len(ms))]
			for i := range m.Parts {
				if m.Parts[i].Kind == fantasy.PartText {
					m.Parts[i].Text = g.str()
				}
			}
		case op == 8: // bytes edited in place
			if b := g.someBytes(); b != nil {
				b[g.Intn(len(b))] ^= 1 << g.Intn(8)
			}
		case op == 9 && len(ms) > 0:
			i := g.Intn(len(ms))
			r.Messages = slices.Delete(slices.Clone(ms), i, i+1)
		case op == 10 && len(ms) > 0 && g.Intn(4) == 0: // compaction
			r.Messages = slices.Clone(ms[:g.Intn(len(ms))])
		case op == 11:
			r.Model = [...]string{"m1", "m2", "gemini-3-pro-preview", "gemini-2.5-flash"}[g.Intn(4)]
		case op == 12:
			switch g.Intn(3) {
			case 0:
				r.Tools = append(slices.Clone(r.Tools), g.tool())
			case 1:
				if len(r.Tools) > 0 {
					r.Tools = slices.Clone(r.Tools[:len(r.Tools)-1])
				}
			default:
				if len(r.Tools) > 0 {
					r.Tools = slices.Clone(r.Tools)
					r.Tools[g.Intn(len(r.Tools))].Cache = g.cache()
				}
			}
		case op == 13:
			r.System = []fantasy.Part{{Kind: fantasy.PartText, Text: g.str(), Cache: g.cache()}}
		case op == 14 && len(ms) > 1: // a message inserted mid-history
			i := g.Intn(len(ms))
			r.Messages = slices.Insert(slices.Clone(ms), i, g.message())
		}
	}
	return r.Clone()
}

// Reject undoes the last Step's message, tool and system edits, for a
// request the package cannot convert; bytes edited in place stay.
func (g *Gen) Reject() { g.req = g.prev }

// Mutate makes one change in place somewhere in the wire request v, a
// pointer, as an Adapter.Prepare might: a string, number or flag, a byte
// in a slice, an Extra member, or a pointer, slice or map set to nil.
func Mutate(v any, g *Gen) {
	rv := reflect.ValueOf(v).Elem()
	w := walker{k: -1}
	w.walk(rv, "")
	if w.count > 0 {
		nth(rv, (g.Intn(256)<<8|g.Intn(256))%w.count, false)
	}
}
