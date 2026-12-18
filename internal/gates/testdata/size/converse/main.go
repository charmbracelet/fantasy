package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
)

func main() {
	c := bedrock.NewConverse("", bedrock.APIKey(os.Getenv(bedrock.EnvAPIKey)))
	r, err := fantasy.Generate(context.Background(), c, &fantasy.Request{Model: os.Args[1], Messages: []fantasy.Message{fantasy.User(os.Args[2])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.WriteString(r.Text())
}
