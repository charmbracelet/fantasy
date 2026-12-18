// Command generatecontent-v2 is a size program: one streaming call with fantasy v2 (generatecontent).
package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/transport"
)

func main() {
	m := &generatecontent.Client{Transport: transport.Client{BaseURL: os.Args[1] + "/v1beta", Auth: transport.Header("x-goog-api-key", "x")}}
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
