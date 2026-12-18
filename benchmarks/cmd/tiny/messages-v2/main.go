// Command messages-v2 is a size program: one streaming call with fantasy v2 (messages).
package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/transport"
)

func main() {
	m := &messages.Client{Transport: transport.Client{BaseURL: os.Args[1], Auth: transport.Header("x-api-key", "x")}}
	req := &fantasy.Request{Model: "m", MaxTokens: 64, Messages: []fantasy.Message{fantasy.User("hi")}}
	for ev, err := range m.Stream(context.Background(), req) {
		if err != nil {
			panic(err)
		}
		if ev.Kind == fantasy.EventTextDelta {
			os.Stdout.WriteString(ev.Delta)
		}
	}
	os.Stdout.WriteString("\n")
}
