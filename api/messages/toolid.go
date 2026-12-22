package messages

import (
	"strconv"

	"charm.land/fantasy/v2"
)

// maxToolID is the longest tool-call ID conversion makes up. The API
// documents no limit; this one is Converse's, for the same models.
const maxToolID = 64

// toolIDs rewrites the tool-call IDs of one request that the API would
// reject, such as Kimi's functions.add:0 when a request falls back to this
// API. The zero value with msgs set is ready to use, and does nothing until
// it meets such an ID.
type toolIDs struct {
	msgs []fantasy.Message
	// sent maps a rejected ID to the one sent for it, and every ID on the
	// wire, valid or made up, to itself. The two never share a key.
	sent map[string]string
}

// id returns the ID to send for id: id itself when the API takes it (or it
// is empty), and otherwise its valid characters and a hash of the whole. The
// hash, rather than a count, keeps the ID the same as the conversation
// grows, so a cached prompt prefix still matches.
func (t *toolIDs) id(id string) string {
	if validToolID(id) {
		return id
	}
	if s, ok := t.sent[id]; ok {
		return s
	}
	if t.sent == nil {
		t.sent = map[string]string{}
		for i := range t.msgs {
			t.note(t.msgs[i].Parts)
		}
	}
	h := uint64(14695981039346656037) // FNV-1a
	for i := range len(id) {
		h = (h ^ uint64(id[i])) * 1099511628211
	}
	b := []byte(id[:min(len(id), maxToolID-14)]) // "_" and a uint64 in base 36
	for i, c := range b {
		if !toolIDByte(c) {
			b[i] = '_'
		}
	}
	b = append(b, '_')
	for ; ; h++ { // past a hash another ID already has
		s := string(strconv.AppendUint(b, h, 36))
		if _, taken := t.sent[s]; !taken {
			t.sent[id], t.sent[s] = s, s
			return s
		}
	}
}

// note records the valid IDs in parts, which go out as they are.
func (t *toolIDs) note(parts []fantasy.Part) {
	for i := range parts {
		p := &parts[i]
		if p.ToolCall != nil && validToolID(p.ToolCall.ID) {
			t.sent[p.ToolCall.ID] = p.ToolCall.ID
		}
		if r := p.ToolResult; r != nil {
			if validToolID(r.CallID) {
				t.sent[r.CallID] = r.CallID
			}
			t.note(r.Parts)
		}
	}
}

// validToolID reports whether the API takes id, whose pattern is
// ^[a-zA-Z0-9_-]+$. An empty ID passes: there is nothing to rewrite.
func validToolID(id string) bool {
	for i := range len(id) {
		if !toolIDByte(id[i]) {
			return false
		}
	}
	return true
}

func toolIDByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-'
}
