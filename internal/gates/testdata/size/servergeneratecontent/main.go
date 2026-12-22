package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/generatecontent"
)

func main() {
	c := generatecontent.New(os.Getenv("GEMINI_API_KEY"))
	r, err := fantasy.Generate(context.Background(), c, &fantasy.Request{Model: os.Args[1], Messages: []fantasy.Message{fantasy.User(os.Args[2])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(r.Text())

	// The server-direction codec: decode a generateContent request and
	// answer with generateContent chunks.
	d, err := generatecontent.DecodeRequest(os.Args[1], []byte(os.Args[2]))
	if err != nil {
		_, _, body := generatecontent.EncodeError(err)
		os.Stdout.Write(body)
		return
	}
	_ = d
	opts := generatecontent.EncodeOptions{}
	e := generatecontent.NewStreamEncoder(os.Stdout, opts)
	_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: os.Args[1]}})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: r.Text()})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := generatecontent.EncodeResponse(&fantasy.Response{}, opts)
	os.Stdout.Write(resp)
}
