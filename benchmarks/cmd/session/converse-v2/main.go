// Command converse-v2 runs one session for fantasy v2 converse (SigV4) alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/v2/converse"
)

func main() { session.Main(lib.Lib()) }
