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
	req, err := chatcompletions.DecodeRequest([]byte(os.Args[3]))
	if err != nil {
		body, status, _ := chatcompletions.EncodeError(err)
		_ = status
		os.Stdout.Write(body)
		return
	}
	_ = req
	e := chatcompletions.NewStreamEncoder(os.Stdout, chatcompletions.StreamOptions{Usage: true})
	_ = e.Start(fantasy.ResponseInfo{Model: os.Args[2]})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: text})
	_ = e.Finish(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := chatcompletions.EncodeResponse(&fantasy.Response{})
	os.Stdout.Write(resp)
}
