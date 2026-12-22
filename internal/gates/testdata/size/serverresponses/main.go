package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/responses"
)

func main() {
	c := responses.New(os.Getenv("OPENAI_API_KEY"))
	r, err := fantasy.Generate(context.Background(), c, &fantasy.Request{Model: os.Args[1], Messages: []fantasy.Message{fantasy.User(os.Args[2])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(r.Text())

	// The server-direction codec: decode a Responses request and answer
	// with Responses events.
	d, err := responses.DecodeRequest([]byte(os.Args[2]))
	if err != nil {
		_, _, body := responses.EncodeError(err)
		os.Stdout.Write(body)
		return
	}
	_ = d
	opts := responses.EncodeOptions{}
	e := responses.NewStreamEncoder(os.Stdout, opts)
	_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: os.Args[1]}})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: r.Text()})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := responses.EncodeResponse(&fantasy.Response{}, opts)
	os.Stdout.Write(resp)
}
