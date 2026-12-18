// Command responses-v1 runs one session for fantasy v1 openai (responses) alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/v1/openai"
)

func main() { session.Main(lib.Lib()) }
