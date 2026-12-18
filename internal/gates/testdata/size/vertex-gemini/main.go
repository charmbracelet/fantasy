package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/vertex"
)

func main() {
	c := vertex.NewGenerateContent(os.Getenv("VERTEXAI_PROJECT"), os.Getenv("VERTEXAI_LOCATION"), vertex.TokenAuth(func(context.Context) (string, error) { return os.Getenv("VERTEX_TOKEN"), nil }))
	r, err := fantasy.Generate(context.Background(), c, &fantasy.Request{Model: os.Args[1], Messages: []fantasy.Message{fantasy.User(os.Args[2])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(r.Text())
}
