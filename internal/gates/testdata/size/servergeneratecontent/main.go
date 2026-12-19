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
	req, err := generatecontent.DecodeRequest([]byte(os.Args[2]))
	if err != nil {
		body, status, _ := generatecontent.EncodeError(err)
		_ = status
		os.Stdout.Write(body)
		return
	}
	_ = req
	e := generatecontent.NewStreamEncoder(os.Stdout, generatecontent.StreamOptions{AltSSE: true})
	_ = e.Start(fantasy.ResponseInfo{Model: os.Args[1]})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: r.Text()})
	_ = e.Finish(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp, _ := generatecontent.EncodeResponse(&fantasy.Response{})
	os.Stdout.Write(resp)
}
