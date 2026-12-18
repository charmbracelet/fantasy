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
}
