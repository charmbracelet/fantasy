// Package cassette exposes recorded-cassette replay to tests in modules
// outside the charm.land/fantasy/v2 path, such as v1compat's: Go's internal
// rule keeps them away from internal/cassette, the storage under
// fantasytest.Record and Replay. It re-exports that package's replay side;
// the files under testdata/cassettes are its format. Like fantasytest, it
// exists for _test.go files.
package cassette

import "charm.land/fantasy/v2/internal/cassette"

// Interaction is one recorded request and its response.
type Interaction = cassette.Interaction

// Replayer is an http.RoundTripper that answers requests with recorded
// responses, in order. Sent holds the bodies it received, for comparing
// against the recorded requests.
type Replayer = cassette.Replayer

// Load reads a cassette.
var Load = cassette.Load

// NewReplayer returns a Replayer over is.
var NewReplayer = cassette.NewReplayer

// BodyDiff lists the differences between two JSON documents by path;
// bodies that are not JSON are compared byte for byte. Values at the
// ignore paths are left out on both sides.
var BodyDiff = cassette.BodyDiff
