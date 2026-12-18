package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/hyper"
)

func main() {
	c := hyper.New(os.Getenv("K"))
	r, err := fantasy.Generate(context.Background(), c, &fantasy.Request{Model: os.Args[1], Messages: []fantasy.Message{fantasy.User(os.Args[2])}})
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	if route, ok := hyper.Prism(r.Info); ok {
		os.Stderr.WriteString(route.ModelID + "\n")
	}
	os.Stdout.WriteString(r.Text())
}
