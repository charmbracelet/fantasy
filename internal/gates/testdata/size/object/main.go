package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/object"
)

type reply struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func main() {
	c := chatcompletions.New(os.Args[1], os.Getenv("K"))
	res, err := object.Generate[reply](context.Background(), c, object.Call{
		Request: fantasy.Request{Model: os.Args[2], Messages: []fantasy.Message{fantasy.User(os.Args[3])}},
		Mode:    object.ModeAuto,
	})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	os.Stdout.Write(res.Raw)
}
