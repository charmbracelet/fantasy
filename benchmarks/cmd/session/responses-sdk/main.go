// Command responses-sdk runs one session for openai-go responses alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/openaigo"
)

func main() { session.Main(lib.Responses()) }
