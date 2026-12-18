// Command messages-sdk runs one session for anthropic-sdk-go alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/anthropicsdk"
)

func main() { session.Main(lib.Lib()) }
