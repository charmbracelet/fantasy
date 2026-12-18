// Command converse-sdk runs one session for aws-sdk-go-v2 bedrockruntime alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/bedrocksdk"
)

func main() { session.Main(lib.Lib()) }
