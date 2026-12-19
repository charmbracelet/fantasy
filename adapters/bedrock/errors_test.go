package bedrock

import (
	"encoding/json/v2"
	"slices"
	"testing"

	"charm.land/fantasy/v2"
)

func TestParseAWSError(t *testing.T) {
	for _, c := range []struct {
		in   string
		want awsError
	}{
		{`{"message":"m","__type":"com.amazon#ThrottlingException"}`, awsError{Message: "m", Type: "com.amazon#ThrottlingException"}},
		{`{"Message":"M","Code":"ValidationException","extra":{"a":[1,{"message":"no"}]},"n":5}`, awsError{Message: "M", Code: "ValidationException"}},
		{`{"MESSAGE":"x","code":null}`, awsError{Message: "x"}},
		{`{"mEs-Sa_Ge":"dash","C_O-D_E":"c"}`, awsError{Message: "dash", Code: "c"}},
		{`{"meſſage":"long s"}`, awsError{Message: "long s"}}, // ſ folds to S, as in v2
		{`{"Ｍessage":"fullwidth"}`, awsError{}},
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
	for _, in := range []string{`["a","b\u0022"]`, `null`, `[]`, `"x"`, `[1]`, `["a",null]`,
		`["a"] ["b"]`, `["a"]junk`, `null junk`, `["a"]   `, `[`, ``} {
		checkStringArray(t, []byte(in))
	}
}

// checkStringArray compares stringArray with json.Unmarshal into []string,
// which this package used before.
func checkStringArray(t *testing.T, in []byte) {
	t.Helper()
	var want []string
	wantErr := json.Unmarshal(in, &want)
	got, err := stringArray(in)
	if (wantErr == nil) != (err == nil) {
		t.Fatalf("%q: err %v, json.Unmarshal err %v", in, err, wantErr)
	}
	if err != nil {
		return
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%q: got %q, want %q", in, got, want)
	}
}

func FuzzStringArray(f *testing.F) {
	for _, s := range []string{`["a","b"]`, `null`, `["a"] ["b"]`, `["\u00e9"]`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) { checkStringArray(t, in) })
}

// TestExceptionKindStreamForms: the in-stream (lower-camel) names classify
// like the HTTP ones.
func TestExceptionKindStreamForms(t *testing.T) {
	for _, c := range []struct {
		code, msg string
		want      fantasy.ErrorKind
	}{
		{"modelErrorException", "The model returned an error", fantasy.ErrTransient},
		{"ModelErrorException", "", fantasy.ErrTransient},
		{"validationException", "input length and max_tokens exceed context limit: 1 + 2 > 3", fantasy.ErrContextOverflow},
		{"validationException", "prompt is too long: 210000 tokens > 200000 maximum", fantasy.ErrContextOverflow},
		{"validationException", "bad field", fantasy.ErrInvalidRequest},
	} {
		if got := exceptionKind(c.code, c.msg); got != c.want {
			t.Errorf("%s %q: %v, want %v", c.code, c.msg, got, c.want)
		}
	}
}
