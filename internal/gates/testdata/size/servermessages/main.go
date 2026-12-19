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
	req, err := messages.DecodeRequest([]byte(os.Args[2]))
	if err != nil {
		body, status, _ := messages.EncodeError(err)
		_ = status
		os.Stdout.Write(body)
		return
	}
	_ = req
	e := messages.NewStreamEncoder(os.Stdout, messages.StreamOptions{Usage: true})
	_ = e.Start(fantasy.ResponseInfo{Model: os.Args[2]})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: text})
	_ = e.Finish(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := messages.EncodeResponse(&fantasy.Response{})
	os.Stdout.Write(resp)
}
