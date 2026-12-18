// Command generatecontent-sdk runs one session for google genai alone (see package session).
package main

import (
	"charm.land/fantasy/v2/benchmarks/session"

	lib "charm.land/fantasy/v2/benchmarks/libs/genai"
)

func main() { session.Main(lib.Lib()) }
