package generatecontent

import (
	"errors"
	"io"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
)

// StreamOptions configures a server-side stream encoder.
type StreamOptions struct {
	// AltSSE frames each chunk as an SSE `data: {...}` event, the wire
	// shape of streamGenerateContent?alt=sse. Off, the chunks are the
	// elements of the JSON array streamGenerateContent answers without
	// alt=sse, written as they come: `[`, then `{...}` chunks separated by
	// commas, then `]`.
	AltSSE bool
	// ID is the responseId every chunk reports. It overrides the id of
	// Start's info and the generated one.
	ID string
	// Model is the modelVersion every chunk reports. It overrides the
	// model of Start's info.
	Model string
}

// errStreamFinished is returned by a finished or failed stream.
var errStreamFinished = errors.New("generatecontent: stream already finished")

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
// Finish writes the last chunk: finishReason on an empty model turn
// (MAX_TOKENS for a cut-off reply, the API's own reason when the finish
// carries one), usageMetadata, modelVersion and responseId. EventKeepalive
// is an SSE comment (in SSE mode; the array framing has no room for one).
// Fail writes the API's error envelope, {"error": {...}}, as one more
// chunk of the stream's framing, and closes it. An event that breaks the
// stream contract (Start twice, a part started or ended twice, a delta
// before its part's start or after its end, a delta of another kind than
// its part) is an invalid event: it fails the stream. Finish and Fail end
// the stream too, and after any of them Start, Event, Finish and Fail
// return an error without writing. A write that fails (a client gone) is
// returned and fails the stream.
type StreamEncoder struct {
	opts  StreamOptions
	w     io.Writer
	sse   *sse.Writer
	id    string
	model string
	usage fantasy.Usage
	parts map[int]*streamPart
	// truncated marks a tool call cut off by max tokens.
	truncated bool
	// started marks Start called: EventStart comes first and once.
	started  bool
	finished bool
	failed   bool
	// failed is also set by an invalid event (see invalid): the stream
	// contract ends the stream on an error, so nothing more is written.
	// array framing, when not AltSSE.
	arrayOpen bool
	// pending holds the bytes of an incomplete UTF-8 sequence between
	// deltas of one part.
	pendingKind byte
	pendingPart int
	pending     []byte
	// chunkEnc builds every chunk's JSON: the encoder is kept, not made
	// per chunk, so its buffer and scratch are reused without allocating.
	chunkEnc enc
	flusher  interface{ Flush() }
	flushErr interface{ Flush() error }
}

// streamPart is the encoder's state for one fantasy part.
type streamPart struct {
	kind fantasy.PartKind
	sent int // text bytes streamed
	// ended marks the part's end: deltas after it are an invalid event.
	ended bool
}

// NewStreamEncoder returns a server-side stream encoder over w. A nil ID
// is taken from Start's info, or generated.
func NewStreamEncoder(w io.Writer, opts StreamOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, w: w, sse: sse.NewWriter(w), id: opts.ID, model: opts.Model}
	e.chunkEnc.B = make([]byte, 0, 256)
	e.flusher, _ = w.(interface{ Flush() })
	e.flushErr, _ = w.(interface{ Flush() error })
	return e
}

// Start records the response's id and model. Nothing is written: the
// first chunk carries them, with a responseId generated when none was given.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) error {
	if e.failed || e.finished {
		return errStreamFinished
	}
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

// invalid fails the stream on an event that breaks the stream contract
// and returns the error: the failure is sticky, as after Fail.
func (e *StreamEncoder) invalid(msg string) error {
	e.failed = true
	return invalid("events", msg)
}

// Event writes one fantasy event, or records usage for the next chunk.
func (e *StreamEncoder) Event(ev fantasy.Event) error {
	if e.failed || e.finished {
		return errStreamFinished
	}
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return e.invalid("start event has no response info")
		}
		return e.Start(*ev.Info)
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
		if e.opts.AltSSE {
			return e.wrote(e.sse.Comment("keepalive"))
		}
	case fantasy.EventFinish:
		return e.Finish(ev)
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
// rune is held for the next delta of the same part.
func (e *StreamEncoder) textDelta(part int, s string, kind fantasy.PartKind) error {
	if _, err := e.openPart(part, kind); err != nil {
		return err
	}
	if s == "" {
		return nil
	}
	if e.pendingKind != 0 && (e.pendingKind != pendingText || e.pendingPart != part) {
		if err := e.flushPending(); err != nil {
			return err
		}
	}
	if e.pendingKind == pendingText && e.pendingPart == part {
		s = string(e.pending) + s
		e.pendingKind, e.pending = 0, e.pending[:0]
	}
	head, tail := splitUTF8Tail(s)
	if tail != "" {
		e.pendingKind, e.pendingPart = pendingText, part
		e.pending = append(e.pending, tail...)
	}
	if err := e.textChunk(head); err != nil {
		return err
	}
	e.parts[part].sent += len(head)
	return nil
}

const pendingText byte = 1

// flushFrom streams what of full has not been streamed yet. The complete
// text supplies the rest of a carried rune, so the partial bytes are
// dropped instead of being sent as a replacement and then again.
func (e *StreamEncoder) flushFrom(part int, full string) error {
	it := e.parts[part]
	if e.pendingKind != 0 {
		if e.pendingKind == pendingText && e.pendingPart == part && len(full) > it.sent {
			e.pendingKind, e.pending = 0, e.pending[:0] // completed by full
		} else if err := e.flushPending(); err != nil {
			return err
		}
	}
	if it.sent >= len(full) {
		return nil
	}
	err := e.textChunk(full[it.sent:])
	it.sent = len(full)
	return err
}

// flushPending sends held bytes as they are; jsonw quotes an incomplete
// rune as U+FFFD, as it would have in the delta it came from.
func (e *StreamEncoder) flushPending() error {
	if e.pendingKind == 0 {
		return nil
	}
	part, s := e.pendingPart, string(e.pending)
	e.pendingKind, e.pending = 0, e.pending[:0]
	if err := e.textChunk(s); err != nil {
		return err
	}
	if it := e.parts[part]; it != nil {
		it.sent += len(s)
	}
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

// Finish writes the last chunk and closes the framing. A tool call cut
// off forces MAX_TOKENS, whatever the finish says.
func (e *StreamEncoder) Finish(ev fantasy.Event) error {
	if e.failed || e.finished {
		return errStreamFinished
	}
	if err := e.flushPending(); err != nil {
		return err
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
	e.finished = true
	if e.opts.AltSSE {
		return nil
	}
	return e.closeArray()
}

// Fail writes the API's error envelope as the stream's last chunk and
// closes the framing. The client reads an error object among the chunks as
// the error that ended the stream. It ends the stream: later calls return
// an error without writing.
func (e *StreamEncoder) Fail(err error) error {
	if e.failed || e.finished {
		return errStreamFinished
	}
	st := serverStatus(err)
	e.pendingKind, e.pending = 0, e.pending[:0]
	e.chunkEnc.B = e.chunkBuf()
	writeStatus(&e.chunkEnc, st)
	werr := e.wrote(e.writeChunk(e.chunkEnc.B))
	e.chunkEnc.B = e.chunkEnc.B[:0]
	if werr == nil && !e.opts.AltSSE {
		werr = e.closeArray()
	}
	e.failed = true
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
// Flush() error.
func (e *StreamEncoder) Flush() error {
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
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
	if part != nil && e.truncated {
		return e.invalid("a tool call cut off by max tokens must be the last part")
	}
	if e.id == "" {
		e.id = newResponseID()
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
	if e.opts.AltSSE {
		return b
	}
	if e.arrayOpen {
		return append(b, ",\n"...)
	}
	return append(b, "[\n"...)
}

// writeChunk writes one encoded chunk b in the stream's framing.
func (e *StreamEncoder) writeChunk(b []byte) error {
	if e.opts.AltSSE {
		return e.sse.Event("", b)
	}
	err := writeBytes(e.w, b)
	if err == nil {
		e.arrayOpen = true
	}
	return err
}

// wrote records a failed write as a failed stream.
func (e *StreamEncoder) wrote(err error) error {
	if err != nil {
		e.failed = true
	}
	return err
}

// writeBytes writes b whole to w.
func writeBytes(w io.Writer, b []byte) error {
	_, err := w.Write(b)
	return err
}
