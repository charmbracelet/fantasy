// Command generatecontent-sdk is a size program: one streaming call with
// google.golang.org/genai on the Gemini API.
package main

import (
	"context"
	"os"

	"google.golang.org/genai"
)

func main() {
	ctx := context.Background()
	c, err := genai.NewClient(ctx, &genai.ClientConfig{APIKey: "x", Backend: genai.BackendGeminiAPI, HTTPOptions: genai.HTTPOptions{BaseURL: os.Args[1] + "/"}})
	if err != nil {
		panic(err)
	}
	for resp, err := range c.Models.GenerateContentStream(ctx, "m", genai.Text("hi"), &genai.GenerateContentConfig{MaxOutputTokens: 64}) {
		if err != nil {
			panic(err)
		}
		os.Stdout.WriteString(resp.Text())
	}
	os.Stdout.WriteString("\n")
}
