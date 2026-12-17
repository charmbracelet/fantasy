// Package fantasy is a small, fast library for talking to language models.
//
// The root package holds the provider-neutral types: Message and Part for
// conversations, Request for a call, Event for a stream, and Model for
// anything that can answer. Wire APIs live in api/*, adapters for hosted
// providers in adapters/*, and the tool-running loop in agent.
package fantasy
