// Command invoke-v1 runs one session for fantasy v1 bedrock (invoke) alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/v1/bedrock"
)

func main() { session.Main(lib.Lib()) }
