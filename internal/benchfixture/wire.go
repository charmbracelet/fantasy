package benchfixture

import (
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"strconv"
	"strings"
)

// Events renders s as api's wire events, from recorded templates.
func (s Spec) Events() []Event {
	switch s.API {
	case ChatCompletions:
		return s.chat()
	case Messages, Invoke:
		return s.messages()
	case Responses:
		return s.responses()
	case GenerateContent:
		return s.generate()
	case Converse:
		return s.converse()
	}
	panic("benchfixture: unknown API " + s.API)
}

// Frames is s on the wire, one element per event, so a server can flush
// after each (the trickle variant).
func (s Spec) Frames() [][]byte {
	evs := s.Events()
	out := make([][]byte, 0, len(evs)+1)
	for i, e := range evs {
		switch s.API {
		case ChatCompletions:
			out = append(out, []byte("data: "+e.Data+"\n\n"))
		case Messages, Responses:
			out = append(out, []byte("event: "+e.Name+"\ndata: "+e.Data+"\n\n"))
		case GenerateContent:
			out = append(out, []byte("data: "+e.Data+"\r\n\r\n"))
		case Converse:
			out = append(out, Frame(e.Name, e.Data))
		case Invoke:
			pads := record(Invoke).Pools["pad"]
			out = append(out, Frame("chunk", `{"bytes":"`+base64.StdEncoding.EncodeToString([]byte(e.Data))+`","p":"`+pads[i%len(pads)]+`"}`))
		}
	}
	if s.API == ChatCompletions {
		out = append(out, []byte("data: [DONE]\n\n"))
	}
	return out
}

// Body is s on the wire.
func (s Spec) Body() []byte {
	var n int
	frames := s.Frames()
	for _, f := range frames {
		n += len(f)
	}
	b := make([]byte, 0, n)
	for _, f := range frames {
		b = append(b, f...)
	}
	return b
}

// ContentType is the response Content-Type for api.
func ContentType(api string) string {
	if api == Converse || api == Invoke {
		return "application/vnd.amazon.eventstream"
	}
	return "text/event-stream"
}

// Frame encodes one AWS eventstream message with the headers Bedrock
// sends.
func Frame(eventType, payload string) []byte {
	var h []byte
	for _, kv := range [...][2]string{{":event-type", eventType}, {":content-type", "application/json"}, {":message-type", "event"}} {
		h = append(h, byte(len(kv[0]))) //nolint:gosec // fixture frames are tiny
		h = append(h, kv[0]...)
		h = append(h, 7)
		h = binary.BigEndian.AppendUint16(h, uint16(len(kv[1]))) //nolint:gosec // fixture frames are tiny
		h = append(h, kv[1]...)
	}
	total := 12 + len(h) + len(payload) + 4
	b := make([]byte, 0, total)
	b = binary.BigEndian.AppendUint32(b, uint32(total))  //nolint:gosec // fixture frames are tiny
	b = binary.BigEndian.AppendUint32(b, uint32(len(h))) //nolint:gosec // fixture frames are tiny
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
	b = append(b, h...)
	b = append(b, payload...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
}

func itoa(i int) string { return strconv.Itoa(i) }

func (s Spec) chat() []Event {
	r := record(ChatCompletions)
	evs := []Event{r.tmpl("head", 0)}
	for i, d := range s.Reasoning {
		evs = append(evs, fill(r.tmpl("reasoning", i), phDelta, quote(d)))
	}
	for i, d := range s.Text {
		evs = append(evs, fill(r.tmpl("text", i), phDelta, quote(d)))
	}
	for ci, c := range s.Calls {
		idx := itoa(ci)
		evs = append(evs, fill(r.tmpl("tool_start", ci), phIndex, idx, phID, c.ID, phName, c.Name))
		for i, f := range c.Frags {
			evs = append(evs, fill(r.tmpl("tool_args", i), phIndex, idx, phDelta, quote(f)))
		}
	}
	if len(s.Calls) > 0 {
		evs = append(evs, r.tmpl("finish_tool", 0))
	} else {
		evs = append(evs, r.tmpl("finish_stop", 0))
	}
	return append(evs, r.tmpl("usage", 0))
}

func (s Spec) messages() []Event {
	r := record(Messages)
	evs := []Event{r.tmpl("message_start", 0), r.tmpl("ping", 0)}
	idx := 0
	block := func(start Event, kind string, deltas []string, extra ...Event) {
		i := itoa(idx)
		evs = append(evs, fill(start, phIndex, i))
		for j, d := range deltas {
			evs = append(evs, fill(r.tmpl(kind, j), phIndex, i, phDelta, quote(d)))
		}
		for _, e := range extra {
			evs = append(evs, fill(e, phIndex, i))
		}
		evs = append(evs, fill(r.tmpl("stop", idx), phIndex, i))
		idx++
	}
	if len(s.Reasoning) > 0 {
		block(r.tmpl("start_thinking", 0), "thinking", s.Reasoning, r.tmpl("signature", 0))
	}
	if len(s.Text) > 0 {
		block(r.tmpl("start_text", 0), "text", s.Text)
	}
	for _, c := range s.Calls {
		block(fill(r.tmpl("start_tool", 0), phID, c.ID, phName, c.Name), "args", c.Frags)
	}
	if len(s.Calls) > 0 {
		evs = append(evs, r.tmpl("delta_tool", 0))
	} else {
		evs = append(evs, r.tmpl("delta_end", 0))
	}
	return append(evs, r.tmpl("message_stop", 0))
}

func (s Spec) responses() []Event {
	r := record(Responses)
	var evs []Event
	seq, out := 0, 0
	add := func(kind string, n int, pairs ...string) {
		pairs = append(pairs, phSeq, itoa(seq), phIndex, itoa(out))
		evs = append(evs, fill(r.tmpl(kind, n), pairs...))
		seq++
	}
	add("created", 0)
	add("in_progress", 0)
	if len(s.Reasoning) > 0 {
		item, full := "rs_"+itoa(out)+strings.Repeat("0", 40), quote(strings.Join(s.Reasoning, ""))
		add("rs_added", 0, phItem, item)
		add("sum_part_added", 0, phItem, item)
		for i, d := range s.Reasoning {
			add("sum_delta", i, phItem, item, phDelta, quote(d))
		}
		add("sum_text_done", 0, phItem, item, phFull, full)
		add("sum_part_done", 0, phItem, item, phFull, full)
		add("rs_done", 0, phItem, item, phFull, full)
		out++
	}
	if len(s.Text) > 0 {
		item, full := "msg_"+itoa(out)+strings.Repeat("0", 40), quote(strings.Join(s.Text, ""))
		add("msg_added", 0, phItem, item)
		add("part_added", 0, phItem, item)
		for i, d := range s.Text {
			add("text_delta", i, phItem, item, phDelta, quote(d))
		}
		add("text_done", 0, phItem, item, phFull, full)
		add("part_done", 0, phItem, item, phFull, full)
		add("msg_done", 0, phItem, item, phFull, full)
		out++
	}
	for _, c := range s.Calls {
		item, full := "fc_"+itoa(out)+strings.Repeat("0", 40), quote(strings.Join(c.Frags, ""))
		add("fc_added", 0, phItem, item, phID, c.ID, phName, c.Name)
		for i, f := range c.Frags {
			add("args_delta", i, phItem, item, phDelta, quote(f))
		}
		add("args_done", 0, phItem, item, phFull, full)
		add("fc_done", 0, phItem, item, phID, c.ID, phName, c.Name, phFull, full)
		out++
	}
	add("completed", 0)
	return evs
}

func (s Spec) generate() []Event {
	r := record(GenerateContent)
	var evs []Event
	for i, d := range s.Reasoning {
		evs = append(evs, fill(r.tmpl("thought", i), phDelta, quote(d)))
	}
	for i, d := range s.Text {
		evs = append(evs, fill(r.tmpl("text", i), phDelta, quote(d)))
	}
	for _, c := range s.Calls {
		evs = append(evs, fill(r.tmpl("call", 0), phName, c.Name, phID, c.ID, phArgs, strings.Join(c.Frags, "")))
	}
	return append(evs, r.tmpl("finish", 0))
}

func (s Spec) converse() []Event {
	r := record(Converse)
	evs := []Event{r.tmpl("start", 0)}
	idx := 0
	block := func(start *Event, kind string, deltas []string, extra ...Event) {
		i := itoa(idx)
		if start != nil {
			evs = append(evs, fill(*start, phIndex, i))
		}
		for j, d := range deltas {
			evs = append(evs, fill(r.tmpl(kind, j), phIndex, i, phDelta, quote(d)))
		}
		for _, e := range extra {
			evs = append(evs, fill(e, phIndex, i))
		}
		evs = append(evs, fill(r.tmpl("stop", idx), phIndex, i))
		idx++
	}
	if len(s.Reasoning) > 0 {
		block(nil, "reasoning", s.Reasoning, r.tmpl("signature", 0))
	}
	if len(s.Text) > 0 {
		block(nil, "text", s.Text)
	}
	for _, c := range s.Calls {
		start := fill(r.tmpl("tool_start", 0), phID, c.ID, phName, c.Name)
		block(&start, "args", c.Frags)
	}
	if len(s.Calls) > 0 {
		evs = append(evs, r.tmpl("stop_tool", 0))
	} else {
		evs = append(evs, r.tmpl("stop_end", 0))
	}
	return append(evs, r.tmpl("metadata", 0))
}
