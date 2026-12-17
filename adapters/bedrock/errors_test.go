package bedrock

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
)

func TestParseAWSError(t *testing.T) {
	for _, c := range []struct {
		in   string
		want awsError
	}{
		{`{"message":"m","__type":"com.amazon#ThrottlingException"}`, awsError{Message: "m", Type: "com.amazon#ThrottlingException"}},
		{`{"Message":"M","Code":"ValidationException","extra":{"a":[1,{"message":"no"}]},"n":5}`, awsError{Message: "M", Code: "ValidationException"}},
		{`{"MESSAGE":"x","code":null}`, awsError{Message: "x"}},
		{`<html>bad gateway</html>`, awsError{}},
		{`[1]`, awsError{}},
	} {
		if got := parseAWSError([]byte(c.in)); got != c.want {
			t.Errorf("%s: %+v", c.in, got)
		}
	}
}

// FuzzParseAWSError checks the hand decoder against reflective v2 with
// case-insensitive names, the form this package used before.
func FuzzParseAWSError(f *testing.F) {
	f.Add([]byte(`{"message":"m","__type":"x#Y","code":"c"}`))
	f.Add([]byte(`{"Message":"m","x":{"message":"n"},"Code":"c"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		var ref struct {
			Message string `json:"message,case:ignore"`
			Type    string `json:"__type"`
			Code    string `json:"code,case:ignore"`
		}
		if json.Unmarshal(b, &ref) != nil {
			return
		}
		got := parseAWSError(b)
		if got.Message != ref.Message || got.Type != ref.Type || got.Code != ref.Code {
			t.Fatalf("%s: got %+v, want %+v", b, got, ref)
		}
	})
}

func TestStringArray(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
		ok   bool
	}{
		{`["a","b\u0022"]`, []string{"a", `b"`}, true},
		{`null`, nil, true},
		{`[]`, nil, true},
		{`"x"`, nil, false},
		{`[1]`, nil, false},
	} {
		got, err := stringArray(jsontext.Value(c.in))
		if (err == nil) != c.ok || len(got) != len(c.want) {
			t.Errorf("%s: %q %v", c.in, got, err)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: %q", c.in, got)
			}
		}
	}
}
