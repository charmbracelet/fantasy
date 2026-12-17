package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

func main() {
	c := &transport.Client{BaseURL: os.Args[1], Auth: transport.Bearer(os.Getenv("K"))}
	resp, err := c.Post(context.Background(), "x", "/", []byte(os.Args[2]), nil, nil)
	if err != nil {
		os.Exit(int(fantasy.KindOf(err)))
	}
	r := sse.NewReader(resp.Body)
	for r.Next() {
		os.Stdout.Write(r.Data())
	}
}
