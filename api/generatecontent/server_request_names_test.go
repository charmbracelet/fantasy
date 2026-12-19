package generatecontent

import (
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestServerRequestMemberNames guards the member names the request decoder
// keys by or reports after it has read the member's value: a jsontext
// member name is only valid until the decoder's next read, so with and
// member copy it first. A long value before the member grew the decoder's
// buffer, which is what corrupts a name kept as the decoder's own bytes:
// a data member and an unmodeled member must still be told apart, a
// provider part must keep its type, a kept member its key, and a rejection
// must name the member.
func TestServerRequestMemberNames(t *testing.T) {
	for _, n := range []int{10, 5000, 70000} {
		pad := strings.Repeat("p", n)
		sig := strings.Repeat("A", (n+3)/4*4) // base64 of about n bytes
		if _, err := DecodeRequest([]byte(`{"contents":[{"role":"model","parts":[{"thoughtSignature":"` + sig + `"},{"fileData":{"mimeType":"a/b","fileUri":"u"}}]}]}`)); err != nil {
			t.Errorf("n=%d: %v", n, err)
			continue
		}
		for name, tc := range map[string]struct{ body, param string }{
			"content member":          {`{"contents":[{"role":"user","parts":[{"text":"` + pad + `"}],"anUnknownContentMember":"v"}]}`, "contents[0].anUnknownContentMember"},
			"call member":             {`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{},"anUnknownCallMember":"` + pad + `"}}]}]}`, "contents[0].parts[0].functionCall.anUnknownCallMember"},
			"response member":         {`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"x"},"anUnknownResponseMember":"` + pad + `"}}]}]}`, "contents[0].parts[0].functionResponse.anUnknownResponseMember"},
			"part member beside data": {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"a/b","data":"YQ=="},"videoMetadata":{"fps":1,"x":"` + pad + `"}}]}]}`, "contents[0].parts[0].videoMetadata"},
		} {
			_, err := DecodeRequest([]byte(tc.body))
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != tc.param {
				t.Errorf("n=%d %s: error %v, want ErrInvalidRequest at %q", n, name, err, tc.param)
			}
		}
		bodies := map[string]string{
			"provider part type":   `{"contents":[{"role":"model","parts":[{"executableCode":{"code":"` + pad + `"},"language":"PYTHON"}]}]}`,
			"built-in tool member": `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","description":"` + pad + `"}]},{"googleSearch":{"x":"` + pad + `"}}]}`,
			"declaration member":   `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","description":"` + pad + `","someExtraMember":"v"}]}]}`,
		}
		for name, body := range bodies {
			r, err := DecodeRequest([]byte(body))
			if err != nil {
				t.Errorf("n=%d %s: %v", n, name, err)
				continue
			}
			if strings.HasPrefix(name, "provider") {
				if p := r.Messages[0].Parts[0]; p.Provider == nil || p.Provider.Type != "executableCode" {
					t.Errorf("n=%d: Provider.Type %q", n, p.Provider.Type)
				}
			} else {
				want := `"someExtraMember":"v"`
				if strings.HasPrefix(name, "built-in") {
					want = `"googleSearch":{"x":"`
				}
				if out := string(encodeWire(t, r)); !strings.Contains(out, want) {
					t.Errorf("n=%d %s: member name corrupted: %s…%s", n, name, out[:min(len(out), 80)], out[max(0, len(out)-60):])
				}
			}
		}
	}
}
