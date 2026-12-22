package generatecontent

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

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

// TestDecodePairsMixedIDs: a response with an id answers that call, so one
// without an id before it takes the other call, not the same one.
func TestDecodePairsMixedIDs(t *testing.T) {
	const (
		bare  = `{"functionCall":{"name":"f","args":{}}}`
		given = `{"functionCall":{"id":"x","name":"f","args":{}}}`
		none  = `{"functionResponse":{"name":"f","response":{"output":"a"}}}`
		named = `{"functionResponse":{"id":"x","name":"f","response":{"output":"b"}}}`
	)
	for _, calls := range []string{given + "," + bare, bare + "," + given} {
		req, err := decodeReq([]byte(`{"contents":[{"role":"model","parts":[` + calls + `]},{"role":"user","parts":[` + none + `,` + named + `]}]}`))
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, m := range req.Messages {
			for _, p := range m.Parts {
				if p.ToolResult != nil {
					ids = append(ids, p.ToolResult.CallID)
				}
			}
		}
		if got := strings.Join(ids, ","); got != "call_1,x" {
			t.Errorf("calls %s: results answer %s, want call_1,x", calls, got)
		}
	}
}
