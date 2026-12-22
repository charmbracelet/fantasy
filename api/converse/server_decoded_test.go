package converse

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
)

// decodeReq is the request DecodeRequest reads from body for model.
func decodeReq(model string, body []byte) (*fantasy.Request, error) {
	d, err := DecodeRequest(model, body)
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
