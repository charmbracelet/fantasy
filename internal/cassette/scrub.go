package cassette

import (
	"bytes"
	"encoding/json/jsontext"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// knownSecretHeaders are credential headers whose names the heuristics
// in secretName would miss.
var knownSecretHeaders = [...]string{
	"cookie", "set-cookie", "anthropic-organization-id", "openai-organization",
	"openai-project", "chatgpt-account-id",
}

// notSecret are names the heuristics would drop that carry no
// credential and that tests read.
var notSecret = [...]string{"www-authenticate", "idempotency-key", "x-amzn-requestid"}

// DefaultRedact names the body members (JSON, or form fields) and query
// parameters a Recorder redacts by default: the ChatGPT backend echoes
// the user's id as safety_identifier, and OAuth and token exchanges
// carry the rest. Form bodies also redact code (formCode), which is too
// common a JSON member name to redact everywhere.
var DefaultRedact = [...]string{
	"safety_identifier", "access_token", "refresh_token", "id_token", "client_secret",
	"assertion", "client_assertion", "subject_token", "actor_token", "password",
	"code_verifier", "device_code", "api_key",
}

// formCode is the OAuth authorization code field of form bodies and
// query strings.
const formCode = "code"

// Scrub returns h without credential headers or the headers in drop, as
// recordings store it.
func Scrub(h http.Header, drop ...string) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, v := range h {
		if secret(k) || slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			continue
		}
		out[k] = v
	}
	return out
}

// secret reports whether a header or query parameter name carries a
// credential.
func secret(name string) bool {
	l := strings.ToLower(name)
	if slices.Contains(notSecret[:], l) {
		return false
	}
	if slices.Contains(knownSecretHeaders[:], l) || strings.HasPrefix(l, "x-amz-") {
		return true
	}
	return secretName(l)
}

// secretName guesses from a lowercase name, since every server names its
// own credential headers. Substrings catch run-together names
// (X-Apikey, X-Csrftoken); segments catch generic words that are only
// credentials on their own (X-Api_key, Session_id), except token counts
// and limits (X-Ratelimit-Token-Limit).
func secretName(l string) bool {
	flat := strings.NewReplacer("-", "", "_", "", ".", "").Replace(l)
	for _, s := range [...]string{"auth", "apikey", "jwt", "bearer", "csrf", "xsrf", "secret", "passw"} {
		if strings.Contains(flat, s) {
			return true
		}
	}
	segs := strings.FieldsFunc(l, func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	counts := slices.ContainsFunc(segs, func(s string) bool {
		switch s {
		case "count", "limit", "remaining", "reset", "used", "usage", "ratelimit":
			return true
		}
		return false
	})
	for _, s := range segs {
		switch {
		case slices.Contains([]string{"session", "sessionid", "cookie", "signature", "sig", "credential", "credentials", "assertion"}, s):
			return true
		case strings.HasSuffix(s, "key"), strings.HasSuffix(s, "keys"): // X-Appkey, X-Privatekey
			return true
		case strings.HasSuffix(s, "token"), strings.HasSuffix(s, "tokens"): // X-Apitoken, X-Refresh-Tokens
			if !counts {
				return true
			}
		}
	}
	return false
}

// ScrubURL returns raw without userinfo and with the value of every
// credential-named query parameter (key, api-key, sig, sessiontoken,
// code, ...) or parameter in redact replaced by "redacted". Other
// parameters keep their order and encoding, so replay can compare
// scrubbed URLs as strings.
func ScrubURL(raw string, redact ...string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.User = nil
	if u.RawQuery != "" {
		params := strings.Split(u.RawQuery, "&")
		for i, p := range params {
			k, _, _ := strings.Cut(p, "=")
			name, err := url.QueryUnescape(k)
			if err != nil {
				name = k
			}
			if secret(name) || strings.EqualFold(name, formCode) || slices.Contains(redact, name) {
				params[i] = k + "=redacted"
			}
		}
		u.RawQuery = strings.Join(params, "&")
	}
	return u.String()
}

// RedactBody redacts names in a text body: form fields when contentType
// says URL-encoded form or the body has a form's shape (clients often
// omit the header), JSON members otherwise (see Redact).
func RedactBody(b []byte, contentType string, names []string) []byte {
	if len(names) == 0 {
		return b
	}
	if strings.Contains(strings.ToLower(contentType), "x-www-form-urlencoded") || isForm(b) {
		return redactForm(b, append(slices.Clip(names), formCode))
	}
	return Redact(b, names)
}

// isForm reports whether b looks like a=1&b=2: no whitespace, which SSE
// and pretty JSON have, and an = in every field.
func isForm(b []byte) bool {
	if len(b) == 0 || bytes.ContainsAny(b, " \t\r\n{}[]\"") {
		return false
	}
	for f := range bytes.SplitSeq(b, []byte("&")) {
		if !bytes.Contains(f, []byte("=")) {
			return false
		}
	}
	return true
}

func redactForm(b []byte, names []string) []byte {
	fields := bytes.Split(b, []byte("&"))
	for i, f := range fields {
		k, _, _ := bytes.Cut(f, []byte("="))
		name, err := url.QueryUnescape(string(k))
		if err != nil {
			name = string(k)
		}
		if slices.Contains(names, name) {
			fields[i] = append(bytes.Clone(k), "=redacted"...)
		}
	}
	return bytes.Join(fields, []byte("&"))
}

// Redact returns b with the string value of every member named in names
// replaced by "redacted". Names are compared decoded, so an escaped key
// ("safety\u005fidentifier") matches too. b is one JSON value or SSE
// framing around one JSON value per line; anything else is left alone.
func Redact(b []byte, names []string) []byte {
	if len(names) == 0 {
		return b
	}
	if jsontext.Value(b).IsValid(jsontext.AllowDuplicateNames(true)) {
		return redactValue(b, names)
	}
	var out []byte
	for line := range bytes.SplitAfterSeq(b, []byte("\n")) {
		body := bytes.TrimRight(line, "\r\n")
		if i := bytes.IndexAny(body, "{["); i >= 0 && jsontext.Value(body[i:]).IsValid(jsontext.AllowDuplicateNames(true)) {
			out = append(out, line[:i]...)
			out = append(out, redactValue(body[i:], names)...)
			out = append(out, line[len(body):]...)
			continue
		}
		out = append(out, line...)
	}
	return out
}

// redactValue redacts one valid JSON value, splicing at the offsets the
// decoder reports so everything else keeps its bytes.
func redactValue(v []byte, names []string) []byte {
	d := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	var out []byte
	last := 0
	for {
		k := d.PeekKind()
		if k == 0 {
			break
		}
		if depth := d.StackDepth(); depth > 0 && k == '"' {
			if kind, n := d.StackIndex(depth); kind == '{' && n%2 == 0 {
				t, err := d.ReadToken()
				if err != nil {
					return v
				}
				if slices.Contains(names, t.String()) && d.PeekKind() == '"' {
					val, err := d.ReadValue()
					if err != nil {
						return v
					}
					end := int(d.InputOffset())
					out = append(append(out, v[last:end-len(val)]...), `"redacted"`...)
					last = end
				}
				continue
			}
		}
		var err error
		if k == '{' || k == '[' || k == '}' || k == ']' {
			_, err = d.ReadToken()
		} else {
			_, err = d.ReadValue()
		}
		if err != nil {
			return v
		}
	}
	if out == nil {
		return v
	}
	return append(out, v[last:]...)
}
