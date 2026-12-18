// Command converse-v2 is a size program: one streaming call with fantasy
// v2's Converse client, SigV4-signed by adapters/bedrock/awsauth.
package main

import (
	"context"
	"os"

	"github.com/aws/aws-sdk-go-v2/credentials"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/adapters/bedrock/awsauth"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/transport"
)

func main() {
	auth := awsauth.NewSigV4(credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", ""), "us-east-1")
	m := &converse.Client{Transport: transport.Client{BaseURL: os.Args[1], Auth: auth}, Adapter: bedrock.ConverseAdapter()}
	req := &fantasy.Request{Model: "us.anthropic.claude-haiku-4-5-20251001-v1:0", MaxTokens: 64, Messages: []fantasy.Message{fantasy.User("hi")}}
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
