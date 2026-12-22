// Package jsonref holds reference-decoding helpers for the differential
// fuzzers, so they compare a hand decoder with encoding/json/v2 without
// each test carrying the rules.
package jsonref

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"math/big"
)

// ErrFraction marks a document holding a number that is not a whole
// number. Only whole numbers may be rewritten.
var ErrFraction = errors.New("jsonref: fractional number")

// WholeNumbers rewrites every number in data to its integer spelling. It
// returns ErrFraction when a number is not a whole one.
func WholeNumbers(data []byte) ([]byte, error) {
	var out bytes.Buffer
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	enc := jsontext.NewEncoder(&out)
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			// The encoder ends its output with a newline.
			return bytes.TrimSpace(out.Bytes()), nil
		}
		if err != nil {
			return nil, err
		}
		if tok.Kind() != '0' {
			if err := enc.WriteToken(tok); err != nil {
				return nil, err
			}
			continue
		}
		r, ok := new(big.Rat).SetString(tok.String())
		if !ok || !r.IsInt() {
			return nil, ErrFraction
		}
		if err := enc.WriteValue(jsontext.Value(r.Num().String())); err != nil {
			return nil, err
		}
	}
}
