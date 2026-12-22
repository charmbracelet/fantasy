package modelcatalog

import (
	"errors"
	"fmt"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/fantasy/v2/transport"
)

// Encoding reports the request encoding a provider declares, and whether
// it means anything at all (none or unset is not an encoding). An encoding
// this version does not know is still reported: it means something to the
// provider, and SetCompress can install a caller's compressor for it.
func Encoding(p catwalk.Provider) (string, bool) {
	switch p.RequestEncoding {
	case "", catwalk.RequestEncodingNone:
		return "", false
	}
	return string(p.RequestEncoding), true
}

// SetCompress sets gzip from the core when the provider declares it and
// installs a caller-supplied compressor for any other encoding, so brotli
// and shared dictionaries stay the caller's dependency. A declared
// encoding with no available compressor is reported, not ignored: sending
// the body plain would be a silent downgrade of what the provider asked
// for. A caller's compressor wins over the built-in one, so an encoding
// can be tuned (level, dictionary) without this package knowing how.
//
// A provider that declares no encoding, or one that declares an encoding
// the caller cannot supply a compressor for (which also returns the
// error), clears any compressor on the client, so a client shared across
// providers is never left encoding for a different one. Set a compressor
// of your own after this call, not before.
func SetCompress(p catwalk.Provider, t *transport.Client, custom map[string]transport.Compressor) error {
	enc, ok := Encoding(p)
	if !ok {
		if t != nil {
			t.Compress = nil
		}
		return nil
	}
	if t == nil {
		return errors.New("modelcatalog: SetCompress on a nil transport.Client")
	}
	if c := custom[enc]; c != nil {
		t.Compress = c
		return nil
	}
	if enc == string(catwalk.RequestEncodingGzip) {
		t.Compress = new(transport.Gzip)
		return nil
	}
	// A compressor left from another provider would encode for the wrong
	// one; the client is better off sending plain, and the caller has the
	// error to act on.
	t.Compress = nil
	return fmt.Errorf("modelcatalog: provider %q declares request encoding %q with no compressor; pass one in custom (brotli is charm.land/fantasy/v2/transport/brotli)", p.ID, enc)
}
