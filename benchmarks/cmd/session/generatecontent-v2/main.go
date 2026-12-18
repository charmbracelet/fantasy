// Command generatecontent-v2 runs one session for fantasy v2 generatecontent alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/v2"
)

func main() { session.Main(lib.GenerateContent()) }
