package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
)

func main() {
	c := messages.New(os.Getenv("ANTHROPIC_API_KEY"))
	text, err := fantasy.Text(context.Background(), c, &fantasy.Request{Model: os.Args[1], Messages: []fantasy.Message{fantasy.User(os.Args[2])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(text)

	// The server-direction codec: decode a Messages request and answer with
	// Messages events.
	d, err := messages.DecodeRequest([]byte(os.Args[2]))
	if err != nil {
		_, _, body := messages.EncodeError(err)
		os.Stdout.Write(body)
		return
	}
	_ = d
	opts := messages.EncodeOptions{}
	e := messages.NewStreamEncoder(os.Stdout, opts)
	_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: os.Args[2]}})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: text})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := messages.EncodeResponse(&fantasy.Response{}, opts)
	os.Stdout.Write(resp)
}
