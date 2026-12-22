package generatecontent

import (
	"io"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/sse"
)

// StreamEncoder turns fantasy events into GenerateContentResponse chunks,
// the shape a gateway answers a streaming request with: one chunk per
// event that says something.
//
// A text delta is a chunk holding the text; the part's end writes what of
// its text was not streamed. A reasoning part is held until its end, when
// its Reasoning, and so its producer, is known, and goes out as one
// thought part (text with thought: true and its thoughtSignature) when
// this API made it and it has text or a signature; one with only a
// signature is the signature-only part the API sends ahead of the part
// it signs. A reasoning part another API made, or one with neither text
// nor signature, writes nothing. A tool call goes out at its end as one
// functionCall with its id, name and assembled arguments; a call marked
// Invalid (cut off by max tokens) carries its partial arguments, and the
// finish becomes MAX_TOKENS, which is how the client reads one back as
// Invalid. A provider part made by this API goes out as it came; another
// writes nothing. Usage goes in the first chunk written after it is
// reported and in the last one.
//
// EventFinish writes the last chunk: finishReason on an empty model turn
// (MAX_TOKENS for a cut-off reply, the API's own reason when the finish
// carries one), usageMetadata, modelVersion and responseId. EventKeepalive
// is an SSE comment (in SSE mode; the array framing has no room for one),
// written once EventStart has come: before it the comment is dropped, so a
// pre-output keepalive cannot commit the stream ahead of a failover. Fail
// writes the API's error envelope, {"error": {...}}, as one more chunk of
// the stream's framing, and closes it. An event that breaks the stream
// contract (EventStart twice, a part started or ended twice, a delta before
// its part's start or after its end, a delta of another kind than its part)
// is an invalid event, and it is sticky: Event then returns that error
// without writing, and only Fail still writes, ending the stream on the
// wire. EventFinish and Fail end the stream, and after either of them Event
// and Fail return an error without writing. A write that fails (a client
// gone) is returned and fails the stream.
type StreamEncoder struct {
	opts  EncodeOptions
	w     io.Writer
	sse   *sse.Writer
	id    string
	model string
	usage fantasy.Usage
	parts map[int]*streamPart
	// order lists the parts in part-start order, for flushing their held
	// runes at the finish.
	order []int
	// truncated marks a tool call cut off by max tokens.
	truncated bool
	// started marks EventStart seen: it comes first and once.
	started bool
	// state is the stream's terminal state, once EventFinish or Fail ended
	// it; broken holds the error of an invalid event (see invalid), which
	// Event returns until Fail writes the error chunk.
	state  servercodec.State
	broken error
	// arrayOpen marks the array's bracket written, with JSONArray.
	arrayOpen bool
	// chunkEnc builds every chunk's JSON: the encoder is kept, not made
	// per chunk, so its buffer and scratch are reused without allocating.
	chunkEnc enc
	flush    servercodec.Flusher
}

// streamPart is the encoder's state for one fantasy part.
type streamPart struct {
	kind fantasy.PartKind
	sent int // text bytes streamed
	// ended marks the part's end: deltas after it are an invalid event.
	ended bool
	// carry holds the leading bytes of a rune cut at the end of the part's
	// last delta, for its next delta to complete. Each part carries its own,
	// so interleaved parts never mix runes.
	carry servercodec.Carry
}

// NewStreamEncoder returns a server-side stream encoder writing to w.
func NewStreamEncoder(w io.Writer, opts EncodeOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, w: w, sse: sse.NewWriter(w), id: opts.ID, model: opts.Model, flush: servercodec.NewFlusher(w)}
	e.chunkEnc.B = make([]byte, 0, 256)
	e.id = servercodec.NewID("", e.id, true)
	return e
}

// start records the response's id and model. Nothing is written: the
// first chunk carries them, with a responseId generated when none was given.
func (e *StreamEncoder) start(info *fantasy.ResponseInfo) error {
	if e.started {
		return e.invalid("start event sent twice")
	}
	e.started = true
	if e.opts.ID == "" && info.ID != "" {
		e.id = info.ID
	}
	if e.opts.Model == "" && info.Model != "" {
		e.model = info.Model
	}
	return nil
}

// invalid breaks the stream on an event that breaks the stream contract and
// returns the error. It is sticky: Event refuses everything after it. Fail
// still writes, being how the broken stream ends on the wire.
func (e *StreamEncoder) invalid(msg string) error {
	e.broken = invalid("events", msg)
	return e.broken
}

// ended reports a stream that already ended, by a failure or its finish.
func (e *StreamEncoder) ended() error { return e.state.Err(API) }

// Event writes one fantasy event, or records usage for the next chunk.
func (e *StreamEncoder) Event(ev fantasy.Event) error {
	if e.broken != nil {
		return e.broken
	}
	if err := e.ended(); err != nil {
		return err
	}
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return e.invalid("start event has no response info")
		}
		return e.start(ev.Info)
	case fantasy.EventPartStart:
		return e.partStart(ev)
	case fantasy.EventPartEnd:
		return e.partEnd(ev)
	case fantasy.EventTextDelta:
		return e.textDelta(ev.Index, ev.Delta, fantasy.PartText)
	case fantasy.EventReasoningDelta:
		// Reasoning is held whole until its part's end; only the part's
		// existence and kind are checked here.
		return e.textDelta(ev.Index, "", fantasy.PartReasoning)
	case fantasy.EventToolInputDelta:
		// Arguments are assembled in the part and written at its end.
		_, err := e.openPart(ev.Index, fantasy.PartToolCall)
		return err
	case fantasy.EventUsage:
		if ev.Usage != nil {
			e.usage = e.usage.Merge(*ev.Usage)
		}
	case fantasy.EventKeepalive:
		if !e.opts.JSONArray && e.started {
			return e.wrote(e.sse.Comment("keepalive"))
		}
	case fantasy.EventFinish:
		return e.finish(ev)
	}
	return nil
}

// partStart records the part; nothing is written until the part says
// something.
func (e *StreamEncoder) partStart(ev fantasy.Event) error {
	p := ev.Part
	if p == nil {
		return e.invalid("part start event has no part")
	}
	if _, ok := e.parts[ev.Index]; ok {
		return e.invalid("part started twice")
	}
	switch p.Kind {
	case fantasy.PartText, fantasy.PartReasoning, fantasy.PartFile, fantasy.PartProvider:
	case fantasy.PartToolCall:
		if p.ToolCall == nil {
			return e.invalid("tool call part has no tool call")
		}
	default:
		return e.invalid("part kind " + p.Kind.String() + " has no Gemini part")
	}
	if e.parts == nil {
		e.parts = make(map[int]*streamPart)
	}
	e.parts[ev.Index] = &streamPart{kind: p.Kind}
	e.order = append(e.order, ev.Index)
	return nil
}

// partEnd writes what the part's end adds.
func (e *StreamEncoder) partEnd(ev fantasy.Event) error {
	p := ev.Part
	it := e.parts[ev.Index]
	if p == nil || it == nil {
		return e.invalid("part end event has no part, or came before its part start")
	}
	if it.ended {
		// The part was written at its first end: a second end would write
		// it again, a tool call twice.
		return e.invalid("part ended twice")
	}
	it.ended = true
	switch p.Kind {
	case fantasy.PartText:
		return e.flushFrom(ev.Index, p.Text)
	case fantasy.PartReasoning:
		// The Reasoning, and with it the producer, is known only now.
		if p.Reasoning == nil {
			return e.invalid("reasoning part has no reasoning")
		}
	case fantasy.PartToolCall:
		if p.ToolCall == nil {
			return e.invalid("tool call part has no tool call")
		}
	case fantasy.PartProvider:
		if p.Provider == nil {
			return e.invalid("provider part has no provider")
		}
	}
	// A reasoning or provider part is decided here, at the part's end:
	// replyPart writes it only when this API made it.
	err := e.partChunk(p)
	// The cut is recorded once the call's own chunk is out: it is what no
	// later part may follow (see chunk).
	if err == nil && p.Kind == fantasy.PartToolCall && p.ToolCall.Invalid {
		e.truncated = true
	}
	return err
}

// partChunk writes p as a chunk holding that one part, when it has
// something to write: a part of another producer, or one with nothing to
// say, writes nothing.
func (e *StreamEncoder) partChunk(p *fantasy.Part) error {
	var pe enc
	if !pe.replyPart(p) {
		return pe.Err // nil, or the error the part could not be written for
	}
	return e.chunk("", pe.B, "", "")
}

// openPart is the started, not yet ended part of a delta of kind, or the
// error of a delta that names no such part.
func (e *StreamEncoder) openPart(index int, kind fantasy.PartKind) (*streamPart, error) {
	it := e.parts[index]
	if it == nil {
		return nil, e.invalid("delta before its part start")
	}
	if it.ended {
		return nil, e.invalid("delta after its part end")
	}
	if it.kind != kind {
		return nil, e.invalid(kind.String() + " delta on a part that is not a " + kind.String() + " part")
	}
	return it, nil
}

// textDelta streams s as a text delta of part (a reasoning delta names
// its part and carries nothing to the wire). The tail of an incomplete
// rune is held on the part's own carry for its next delta to complete, so
// interleaved parts never mix their runes.
func (e *StreamEncoder) textDelta(part int, s string, kind fantasy.PartKind) error {
	it, err := e.openPart(part, kind)
	if err != nil {
		return err
	}
	if s == "" {
		return nil
	}
	head := it.carry.Push(s)
	if err := e.textChunk(head); err != nil {
		return err
	}
	it.sent += len(head)
	return nil
}

// flushFrom streams what of full has not been streamed yet. The complete
// text supplies the rest of a carried rune, so the partial bytes are
// dropped instead of being sent as a replacement and then again; when it
// does not, the held bytes go out as they are.
func (e *StreamEncoder) flushFrom(part int, full string) error {
	it := e.parts[part]
	if held := it.carry.Complete(full, it.sent); held != "" {
		if err := e.textChunk(held); err != nil {
			return err
		}
		it.sent += len(held)
	}
	if it.sent >= len(full) {
		return nil
	}
	err := e.textChunk(full[it.sent:])
	it.sent = len(full)
	return err
}

// flushHeld sends a part's held rune tail as it is; jsonw quotes an
// incomplete rune as U+FFFD, as it would have in the delta it came from.
func (e *StreamEncoder) flushHeld(it *streamPart) error {
	if it == nil {
		return nil
	}
	held := it.carry.Held()
	if held == "" {
		return nil
	}
	if err := e.textChunk(held); err != nil {
		return err
	}
	it.sent += len(held)
	return nil
}

// textChunk writes s as a text delta: one chunk holding a text part. It
// is the hot path of a stream, so nothing is allocated for it (see
// chunk).
func (e *StreamEncoder) textChunk(s string) error {
	if s == "" {
		return nil
	}
	return e.chunk(s, nil, "", "")
}

// finish writes the last chunk and closes the framing. A tool call cut
// off forces MAX_TOKENS, whatever the finish says.
func (e *StreamEncoder) finish(ev fantasy.Event) error {
	e.state = servercodec.Finished // sticky from here: a write that fails is not retried
	// Nothing may follow the cut call, a held half rune included.
	if !e.truncated {
		for _, i := range e.order {
			if err := e.flushHeld(e.parts[i]); err != nil {
				return err
			}
		}
	}
	if ev.Usage != nil {
		e.usage = e.usage.Merge(*ev.Usage)
	}
	raw, message := "", ""
	if ev.Info != nil {
		raw, message = ev.Info.FinishRaw, ev.Info.FinishMessage
	}
	if err := e.chunk("", nil, replyFinish(ev.Finish, raw, e.truncated), message); err != nil {
		return err
	}
	if !e.opts.JSONArray {
		return nil
	}
	return e.closeArray()
}

// Fail writes the API's error envelope as the stream's last chunk and
// closes the framing. The client reads an error object among the chunks as
// the error that ended the stream. It ends the stream: later calls return
// an error without writing.
func (e *StreamEncoder) Fail(err error) error {
	if ended := e.ended(); ended != nil {
		return ended
	}
	e.state = servercodec.Failed
	st := serverStatus(err)
	e.chunkEnc.B = e.chunkBuf()
	writeStatus(&e.chunkEnc, st)
	werr := e.wrote(e.writeChunk(e.chunkEnc.B))
	e.chunkEnc.B = e.chunkEnc.B[:0]
	if werr == nil && e.opts.JSONArray {
		werr = e.closeArray()
	}
	return werr
}

// closeArray closes the array of the non-SSE framing.
func (e *StreamEncoder) closeArray() error {
	if e.arrayOpen {
		e.chunkEnc.B = append(e.chunkEnc.B[:0], "\n]"...)
	} else {
		e.chunkEnc.B = append(e.chunkEnc.B[:0], "[]"...)
	}
	return e.wrote(writeBytes(e.w, e.chunkEnc.B))
}

// Flush flushes the underlying writer when it supports either Flush() or
// Flush() error. A failed flush ends the stream, as a failed write does.
func (e *StreamEncoder) Flush() error {
	err := e.flush.Flush()
	if err != nil {
		e.state = servercodec.Failed
	}
	return err
}

// chunk writes one GenerateContentResponse: a text part holding text
// when given, else the parts part encoded (a part's end), else none (the
// finish); with the finish reason when finish is set and the usage when
// any was reported. It is the hot path of a stream, so it allocates
// nothing: the JSON is built in the reused buffer, the usage goes by
// value, and the framing's separators are written from that buffer too.
// A part after a tool call cut off by max tokens is refused: the client
// reads a call as Invalid only when the finish reason follows it, so a
// later part would make it a call to run.
func (e *StreamEncoder) chunk(text string, part []byte, finish, finishMessage string) error {
	if e.truncated && (part != nil || text != "") {
		return e.invalid("a tool call cut off by max tokens must be the last part")
	}
	en := &e.chunkEnc
	en.B = append(e.chunkBuf(), replyHead...)
	var usage UsageMetadata
	if !e.usage.IsZero() {
		usage = serverUsage(e.usage)
	}
	switch {
	case text != "":
		o := en.Object(nil)
		o.StrAlways("text", text)
		o.End()
	case part != nil:
		en.B = append(en.B, part...)
	}
	en.replyTail(finish, finishMessage, usage, e.id, e.model)
	err := e.wrote(e.writeChunk(en.B))
	en.B = en.B[:0] // reused by the next chunk
	if en.Err != nil {
		return en.Err
	}
	return err
}

// chunkBuf starts the buffer of one chunk on the reused one, opened as
// the array framing's start or, between chunks, its separator. Under SSE
// the framing is written by the sse.Writer.
func (e *StreamEncoder) chunkBuf() []byte {
	b := e.chunkEnc.B[:0]
	if !e.opts.JSONArray {
		return b
	}
	if e.arrayOpen {
		return append(b, ",\n"...)
	}
	return append(b, "[\n"...)
}

// writeChunk writes one encoded chunk b in the stream's framing.
func (e *StreamEncoder) writeChunk(b []byte) error {
	if !e.opts.JSONArray {
		return e.sse.Event("", b)
	}
	err := writeBytes(e.w, b)
	if err == nil {
		e.arrayOpen = true
	}
	return err
}

// wrote flushes what was just written, so that a client gets every chunk as
// it is made, and records a failed write or flush as a failed stream. The
// sse.Writer flushes a plain Flush() writer itself; nothing else flushes one
// under the array framing.
func (e *StreamEncoder) wrote(err error) error {
	switch {
	case err != nil:
	case !e.opts.JSONArray:
		err = e.flush.AfterEvent()
	default:
		err = e.flush.Flush()
	}
	if err != nil {
		e.state = servercodec.Failed
	}
	return err
}

// writeBytes writes b whole to w.
func writeBytes(w io.Writer, b []byte) error {
	_, err := w.Write(b)
	return err
}
