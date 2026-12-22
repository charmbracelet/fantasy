package chatcompletions

import "charm.land/fantasy/v2/internal/jsonw"

// appendRequest appends the JSON encoding of r to dst.
func appendRequest(dst []byte, r *Request) ([]byte, error) {
	e := enc{Enc: jsonw.Enc{B: dst}}
	e.request(r)
	return e.B, e.Err
}
