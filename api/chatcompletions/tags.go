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
// back at most len(tag)-1 bytes that might begin a tag.
//
// After a Close tag it holds the conventional separator, at most two line
// breaks (LF or CRLF, the "\n\n" after </think>), and drops it only once
// more content follows: answer text, or an Open tag (so self-contained
// pairs merge). If the stream ends, or a non-content event comes first,
// the separator is literal text. Nothing else is trimmed, so indentation
// and other whitespace in the answer survive.
//
// Parts keep source order: any non-content event (a tool call fragment,
// reasoning_content, a refusal) settles the splitter first, so held-back
// bytes are emitted as literal content before it; a tag cannot span such
// an event.
type tagSplitter struct {
	Tags
	inside bool
	start  bool   // an Open tag may still be consumed at the start
	breaks int    // line breaks the separator after a Close tag may still take
	sep    string // the separator held so far
	pend   string // a possible tag prefix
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
			// A tag follows data[:i], which confirms a held separator.
			if !t.emit(st, data[:i], true) {
				return false
			}
			data = data[i+len(tag):]
			t.inside = !t.inside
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
	return t.emit(st, data, false)
}

// settle runs before any non-content event and at the end: held-back
// bytes can no longer become a tag, and a separator nothing followed is
// literal text.
func (t *tagSplitter) settle(st *stream) bool {
	p := t.pend
	t.pend, t.start = "", false
	if !t.emit(st, p, false) {
		return false
	}
	sep := t.sep
	t.sep, t.breaks = "", 0
	if strings.HasSuffix(sep, "\r") {
		sep = "\r" // a lone CR is text that follows the breaks, so they go
	}
	return sep == "" || st.appendText(fantasy.PartText, sep)
}

// emit sends s in the current state. Outside reasoning, after a Close tag,
// it first moves leading line breaks into the held separator; more says
// something follows s in this delta, which confirms the separator.
func (t *tagSplitter) emit(st *stream, s string, more bool) bool {
	if !t.inside && (t.breaks > 0 || t.sep != "") {
		for s != "" && t.breaks > 0 {
			cr := strings.HasSuffix(t.sep, "\r")
			if s[0] != '\n' && (cr || s[0] != '\r') {
				break
			}
			if s[0] == '\n' {
				t.breaks--
			}
			t.sep += s[:1]
			s = s[1:]
		}
		if s == "" && !more {
			return true // wait for what follows
		}
		// Content follows: drop the separator; a trailing lone CR is text.
		if strings.HasSuffix(t.sep, "\r") {
			s = "\r" + s
		}
		t.sep, t.breaks = "", 0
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
