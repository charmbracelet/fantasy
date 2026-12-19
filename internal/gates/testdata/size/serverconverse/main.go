package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/converse"
)

func main() {
	c := bedrock.NewConverse(os.Getenv("AWS_REGION"), nil)
	r, err := fantasy.Generate(context.Background(), c, &fantasy.Request{Model: os.Args[1], Messages: []fantasy.Message{fantasy.User(os.Args[2])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(r.Text())

	// The server-direction codec: decode a Converse request and answer with
	// Converse stream events.
	req, err := converse.DecodeRequest([]byte(os.Args[2]))
	if err != nil {
		body, status, _ := converse.EncodeError(err)
		_ = status
		os.Stdout.Write(body)
		return
	}
	_ = req
	e := converse.NewStreamEncoder(converse.StreamOptions{})
	start, _ := e.Start(fantasy.ResponseInfo{Model: os.Args[1]})
	os.Stdout.Write(start)
	evs, _ := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: r.Text()})
	for _, b := range evs {
		os.Stdout.Write(b)
	}
	done, _ := e.Finish(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	for _, b := range done {
		os.Stdout.Write(b)
	}
	resp, _ := converse.EncodeResponse(&fantasy.Response{})
	os.Stdout.Write(resp)
}
