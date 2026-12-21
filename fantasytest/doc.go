// Package fantasytest helps test fantasy.Model implementations and the
// code built on them.
//
//   - Fake is a scripted Model for testing code that calls a model.
//   - Check and CheckStream verify that a Model's events follow the stream
//     contract documented on fantasy.Model.
//   - Record and Replay capture HTTP traffic to cassette files and play it
//     back offline, with credentials scrubbed. Set FANTASY_RECORD=1 to
//     record.
//   - Turn.Seq turns a scripted reply into the stream a Model would send,
//     for test models of your own.
//
// The provider conformance suite is its own package,
// fantasytest/conformance: it runs fantasy's scenario suite against a
// Target, the same suite every in-tree API and adapter passes.
//
// Import fantasytest only from _test.go files: it imports testing.
package fantasytest
