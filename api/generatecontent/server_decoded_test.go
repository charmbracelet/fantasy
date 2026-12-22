package generatecontent

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
)

// testModel is the path model of a decoded body, for tests where it does not
// matter: a family that takes no thinking level and validates no signature.
const testModel = "gemini-2.5-flash"

// decodeReq is the request DecodeRequest reads from body for testModel.
func decodeReq(body []byte) (*fantasy.Request, error) {
	d, err := DecodeRequest(testModel, body)
	if err != nil {
		return nil, err
	}
	return d.Request, nil
}

// extraOf is the Extra of r's own *Options, where a decoded request keeps
// the body members this package does not model.
func extraOf(r *fantasy.Request) map[string]jsontext.Value {
	if o, ok := fantasy.OptionFor[*Options](r); ok {
		return o.Extra
	}
	return nil
}
