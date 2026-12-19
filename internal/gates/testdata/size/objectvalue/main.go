package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/object"
)

func main() {
	c := chatcompletions.New(os.Args[1], os.Getenv("K"))
	res, err := object.GenerateValue(context.Background(), c, object.Call{
		Request: fantasy.Request{Model: os.Args[2], Messages: []fantasy.Message{fantasy.User(os.Args[3])}},
		Schema:  []byte(os.Args[4]),
		Mode:    object.ModeAuto,
	})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.Write(res.Raw)
}
