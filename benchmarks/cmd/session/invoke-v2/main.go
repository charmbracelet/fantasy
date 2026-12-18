// Command invoke-v2 runs one session for fantasy v2 bedrock (invoke) alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/v2"
)

func main() { session.Main(lib.Invoke()) }
