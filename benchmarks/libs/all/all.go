// Package all lists every library adapter, in report order: per wire API,
// fantasy v2, fantasy v1, the official SDK, then the net/http floor.
package all

import (
	bf "charm.land/fantasy/v2/internal/benchfixture"

	"charm.land/fantasy/v2/benchmarks/libs"
	"charm.land/fantasy/v2/benchmarks/libs/anthropicsdk"
	"charm.land/fantasy/v2/benchmarks/libs/bedrocksdk"
	"charm.land/fantasy/v2/benchmarks/libs/floor"
	"charm.land/fantasy/v2/benchmarks/libs/genai"
	"charm.land/fantasy/v2/benchmarks/libs/openaigo"
	v1anthropic "charm.land/fantasy/v2/benchmarks/libs/v1/anthropic"
	v1bedrock "charm.land/fantasy/v2/benchmarks/libs/v1/bedrock"
	v1google "charm.land/fantasy/v2/benchmarks/libs/v1/google"
	v1openai "charm.land/fantasy/v2/benchmarks/libs/v1/openai"
	v1compat "charm.land/fantasy/v2/benchmarks/libs/v1/openaicompat"
	v2 "charm.land/fantasy/v2/benchmarks/libs/v2"
	v2converse "charm.land/fantasy/v2/benchmarks/libs/v2/converse"
)

// Libs returns every library, floors included.
func Libs() []libs.Lib {
	return []libs.Lib{
		v2.Chat(), v1compat.Lib(), openaigo.Chat(), floor.Lib(bf.ChatCompletions),
		v2.Messages(), v1anthropic.Lib(), anthropicsdk.Lib(), floor.Lib(bf.Messages),
		v2.Responses(), v1openai.Lib(), openaigo.Responses(), floor.Lib(bf.Responses),
		v2.GenerateContent(), v1google.Lib(), genai.Lib(), floor.Lib(bf.GenerateContent),
		v2converse.Lib(), bedrocksdk.Lib(), floor.Lib(bf.Converse),
		v2.Invoke(), v1bedrock.Lib(), floor.Lib(bf.Invoke),
	}
}

// Agents returns the agent loops compared in sessions.
func Agents() []libs.AgentLib { return []libs.AgentLib{v2.Agent(), v1compat.Agent()} }

// Find returns the library whose Key (api=.../role=...) is key.
func Find(key string) (libs.Lib, bool) {
	for _, l := range Libs() {
		if l.Key() == key {
			return l, true
		}
	}
	return libs.Lib{}, false
}
