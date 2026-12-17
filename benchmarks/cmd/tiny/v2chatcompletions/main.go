// Command v2chatcompletions makes one streaming call with fantasy v2.
package main

import (
	"context"
	"os"

	fantasy "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

func main() {
	m := &chatcompletions.Client{Client: transport.Client{BaseURL: os.Args[1] + "/v1", Auth: transport.Bearer("x")}}
	for ev, err := range m.Stream(context.Background(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if err != nil {
			panic(err)
		}
		os.Stdout.WriteString(ev.Delta)
	}
}
