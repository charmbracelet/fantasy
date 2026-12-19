package generatecontent

import (
	"testing"

	"charm.land/fantasy/v2"
)

// A malformed finish maps to FinishUnknown; finishMessage is the only
// explanation, so it must reach ResponseInfo.
func TestFinishMessageSurfaced(t *testing.T) {
	const msg = "Malformed function call: call:f{x:<ctrl46>}"
	chunk := `{"candidates":[{"content":{"role":"model"},"finishReason":"MALFORMED_FUNCTION_CALL","finishMessage":` + `"` + msg + `"` + `}],"usageMetadata":{"promptTokenCount":3,"totalTokenCount":3}}`
	for _, c := range []struct {
		name string
		s    server
	}{
		{"stream", server{body: sseBody(chunk)}},
		{"json object", server{ctype: "application/json", body: chunk}},
		{"json array", server{ctype: "application/json", body: "[" + chunk + "]"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := generate(t, client(t, &c.s), nil)
			if err != nil {
				t.Fatal(err)
			}
			if r.Finish != fantasy.FinishUnknown || r.Info.FinishRaw != "MALFORMED_FUNCTION_CALL" || r.Info.FinishMessage != msg {
				t.Fatalf("finish %v raw %q message %q", r.Finish, r.Info.FinishRaw, r.Info.FinishMessage)
			}
		})
	}
}

func TestFinishMessageAbsentOnStop(t *testing.T) {
	r, err := generate(t, client(t, &server{body: sseBody(`{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"STOP"}]}`)}), nil)
	if err != nil || r.Info.FinishMessage != "" {
		t.Fatalf("%v %+v", err, r.Info)
	}
}

// Some Google surfaces wrap the error body in an array.
func TestErrorBodyShapes(t *testing.T) {
	obj := `{"error":{"code":404,"message":"models/x is not found","status":"NOT_FOUND"}}`
	for _, body := range []string{obj, "[" + obj + "]", "[ " + obj + " ]"} {
		st := parseError([]byte(body))
		if st.Code != 404 || st.Message != "models/x is not found" || st.Status != "NOT_FOUND" {
			t.Errorf("parseError(%s) = %+v", body, st)
		}
		_, err := generate(t, client(t, &server{status: 404, ctype: "application/json", body: body}), nil)
		fe, ok := err.(*fantasy.Error)
		if !ok || fe.Kind != fantasy.ErrNotFound || fe.Code != "NOT_FOUND" || fe.Message != "models/x is not found" {
			t.Errorf("%s: %#v", body, err)
		}
	}
	for _, body := range []string{`[]`, `[1]`, `[{"error":`, `[{}]`, ``} {
		if st := parseError([]byte(body)); st.Code != 0 || st.Message != "" {
			t.Errorf("parseError(%s) = %+v", body, st)
		}
	}
}
