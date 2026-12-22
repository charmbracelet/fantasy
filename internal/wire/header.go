package wire

import "net/http"

// MergeHeader copies each of srcs into dst in order, a later source's
// values replacing an earlier one's per key, and returns dst. Keys are
// canonicalized. Values are clipped to their length because a source is
// usually a Client.Header shared by concurrent requests: an Add or append
// on dst must allocate rather than write into the source's backing array.
func MergeHeader(dst http.Header, srcs ...http.Header) http.Header {
	for _, src := range srcs {
		for k, v := range src {
			dst[http.CanonicalHeaderKey(k)] = v[:len(v):len(v)]
		}
	}
	return dst
}
