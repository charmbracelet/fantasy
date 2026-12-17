package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

func main() {
	c := &chatcompletions.Client{Client: transport.Client{BaseURL: os.Args[1], Auth: transport.Bearer(os.Getenv("K"))}}
	text, err := fantasy.Text(context.Background(), c, &fantasy.Request{Model: os.Args[2], Messages: []fantasy.Message{fantasy.User(os.Args[3])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(text)
}
