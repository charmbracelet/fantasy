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
// back at most len(tag)-1 bytes that might begin a tag, and drops the
// whitespace between a Close tag and what follows it (the "\n\n" after
// </think>), so self-contained pairs in consecutive chunks merge into one
// reasoning part.
type tagSplitter struct {
	Tags
	inside bool
	start  bool // an Open tag may still be consumed at the start
	trim   bool // drop whitespace before the next text
	pend   string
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
			if !t.emit(st, data[:i]) {
				return false
			}
			data = data[i+len(tag):]
			t.inside = !t.inside
			t.trim = t.trim || !t.inside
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
	return t.emit(st, data)
}

// flush ends the stream: a held-back partial tag was literal content.
func (t *tagSplitter) flush(st *stream) bool {
	p := t.pend
	t.pend, t.start = "", false
	return t.emit(st, p)
}

func (t *tagSplitter) emit(st *stream, s string) bool {
	if !t.inside && t.trim {
		s = strings.TrimLeft(s, " \t\r\n")
		if s == "" {
			return true
		}
		t.trim = false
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
