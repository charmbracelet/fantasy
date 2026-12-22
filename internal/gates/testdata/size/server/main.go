package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
)

func main() {
	c := chatcompletions.New(os.Args[1], os.Getenv("K"))
	text, err := fantasy.Text(context.Background(), c, &fantasy.Request{Model: os.Args[2], Messages: []fantasy.Message{fantasy.User(os.Args[3])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(text)

	// The server-direction codec: decode an OpenAI-shaped request and
	// answer with OpenAI-shaped chunks.
	d, err := chatcompletions.DecodeRequest([]byte(os.Args[3]))
	if err != nil {
		_, _, body := chatcompletions.EncodeError(err)
		os.Stdout.Write(body)
		return
	}
	_ = d
	opts := chatcompletions.EncodeOptions{Usage: chatcompletions.UsageTrailing}
	e := chatcompletions.NewStreamEncoder(os.Stdout, opts)
	_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: os.Args[2]}})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: text})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := chatcompletions.EncodeResponse(&fantasy.Response{}, opts)
	os.Stdout.Write(resp)
}
