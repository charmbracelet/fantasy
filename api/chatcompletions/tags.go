package chatcompletions

import (
	"strings"

	"charm.land/fantasy/v2"
)

// Tags marks reasoning that a server writes inline in content instead of
// in reasoning_content: gpt-oss on Bedrock wraps each chunk in
// <reasoning>…</reasoning>; DeepSeek-R1 and Qwen behind vLLM, llama.cpp or
// Ollama write <think>…</think>. The zero value (no Close) is off.
type Tags struct {
	Open, Close string
	// StartInside means content begins inside reasoning without an Open
	// tag, as R1-style chat templates that put <think> in the prompt do.
	// An Open tag at the very start is still consumed.
	StartInside bool
}

// tagSplitter splits content deltas into reasoning and text. It holds
// back at most len(tag)-1 bytes that might begin a tag. After a Close tag
// it drops the conventional separator, at most two line breaks (LF or
// CRLF, the "\n\n" after </think>), and nothing else, so indentation and
// other whitespace in the answer survive.
//
// Parts keep source order: any non-content event (a tool call fragment,
// reasoning_content, a refusal) settles the splitter first, so a held-back
// prefix is emitted as literal content before it; a tag cannot span such
// an event.
type tagSplitter struct {
	Tags
	inside bool
	start  bool   // an Open tag may still be consumed at the start
	breaks int    // line breaks after a Close tag still to drop
	pend   string // a possible tag prefix, or a "\r" that may begin a dropped CRLF
}

// newTagSplitter returns nil when t is unset or has no Close tag, so the
// hot path pays one nil check.
func newTagSplitter(t *Tags) *tagSplitter {
	if t == nil || t.Close == "" {
		return nil
	}
	return &tagSplitter{Tags: *t, inside: t.StartInside, start: t.StartInside && t.Open != ""}
}

// split feeds one content delta to st as reasoning and text segments, in
// order; it reports false when the consumer stopped.
func (t *tagSplitter) split(delta string, st *stream) bool {
	data := delta
	if t.pend != "" {
		data, t.pend = t.pend+delta, ""
	}
	if t.start {
		switch {
		case strings.HasPrefix(data, t.Open):
			data = data[len(t.Open):]
		case strings.HasPrefix(t.Open, data):
			t.pend = data // could still become the Open tag
			return true
		}
		t.start = false
	}
	for data != "" {
		tag := t.Close
		if !t.inside {
			tag = t.Open
		}
		if tag == "" {
			break // Open is empty: nothing ever opens
		}
		if i := strings.Index(data, tag); i >= 0 {
			if !t.emit(st, data[:i], false) {
				return false
			}
			data = data[i+len(tag):]
			t.inside = !t.inside
			t.breaks = 0
			if !t.inside {
				t.breaks = 2
			}
			continue
		}
		// Hold back the longest suffix that is a proper prefix of tag.
		for k := min(len(data), len(tag)-1); k > 0; k-- {
			if strings.HasPrefix(tag, data[len(data)-k:]) {
				t.pend, data = data[len(data)-k:], data[:len(data)-k]
				break
			}
		}
		break
	}
	return t.emit(st, data, t.pend == "")
}

// settle runs before any non-content event: a held-back prefix can no
// longer become a tag, and the separator after a Close tag is only
// dropped when text comes next.
func (t *tagSplitter) settle(st *stream) bool {
	p := t.pend
	t.pend, t.start = "", false
	ok := t.emit(st, p, false)
	t.breaks = 0
	return ok
}

// emit sends s in the current state. Outside reasoning it first drops what
// is left of the separator; tail says s ends the delta with nothing held,
// so a trailing "\r" may wait for its "\n".
func (t *tagSplitter) emit(st *stream, s string, tail bool) bool {
	if !t.inside && t.breaks > 0 {
		for t.breaks > 0 {
			if strings.HasPrefix(s, "\n") {
				s = s[1:]
			} else if strings.HasPrefix(s, "\r\n") {
				s = s[2:]
			} else {
				break
			}
			t.breaks--
		}
		if tail && s == "\r" && t.breaks > 0 {
			t.pend = s
			return true
		}
		if s != "" {
			t.breaks = 0
		}
	}
	if s == "" {
		return true
	}
	kind := fantasy.PartText
	if t.inside {
		kind = fantasy.PartReasoning
	}
	return st.appendText(kind, s)
}
