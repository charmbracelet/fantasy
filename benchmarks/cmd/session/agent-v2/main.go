// Command agent-v2 runs one session for the fantasy v2 agent alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/v2"
)

func main() { session.MainAgent(lib.Agent()) }
