// Command agent-v1 runs one session for the fantasy v1 agent alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/v1/openaicompat"
)

func main() { session.MainAgent(lib.Agent()) }
