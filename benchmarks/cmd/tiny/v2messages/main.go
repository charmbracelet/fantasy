// Command v2messages makes one streaming call with fantasy v2.
package main

import (
	"context"
	"os"

	fantasy "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/transport"
)

func main() {
	m := &messages.Client{Client: transport.Client{BaseURL: os.Args[1], Auth: transport.Header("x-api-key", "x")}}
	for ev, err := range m.Stream(context.Background(), &fantasy.Request{Model: "m", MaxTokens: 64, Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if err != nil {
			panic(err)
		}
		os.Stdout.WriteString(ev.Delta)
	}
}
