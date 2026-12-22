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
	d, err := converse.DecodeRequest(os.Args[1], []byte(os.Args[2]))
	if err != nil {
		_, _, body := converse.EncodeError(err)
		os.Stdout.Write(body)
		return
	}
	_ = d
	opts := converse.EncodeOptions{}
	e := converse.NewStreamEncoder(os.Stdout, opts)
	_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: os.Args[1]}})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: r.Text()})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := converse.EncodeResponse(&fantasy.Response{}, opts)
	os.Stdout.Write(resp)
}
