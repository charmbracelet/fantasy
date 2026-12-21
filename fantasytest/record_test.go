package fantasytest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type sendOpt func(*http.Request)

func send(t *testing.T, rt http.RoundTripper, method, url, contentType, body string, opts ...sendOpt) string {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	for _, o := range opts {
		o(req)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func header(k, v string) sendOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

// credentialHeaders are request headers Record must leave out, each with
// a value that names it.
var credentialHeaders = map[string]string{
	"Authorization":                   "H-AUTHZ-SECRET",
	"Proxy-Authorization":             "H-PROXYAUTHZ-SECRET",
	"X-Authorization":                 "H-XAUTHZ-SECRET",
	"Cf-Aig-Authorization":            "H-CFAIG-SECRET",
	"Authentication":                  "H-AUTHN-SECRET",
	"Apikey":                          "H-APIKEY-SECRET",
	"X-Apikey":                        "H-XAPIKEY-SECRET",
	"X-Api-Key":                       "H-XAPIKEY2-SECRET",
	"X-Api_key":                       "H-APIUNDERSCOREKEY-SECRET",
	"X-Goog-Api-Key":                  "H-GOOG-SECRET",
	"Ocp-Apim-Subscription-Key":       "H-OCP-SECRET",
	"X-Access-Token":                  "H-XACCESSTOKEN-SECRET",
	"X-Auth-Token":                    "H-XAUTHTOKEN-SECRET",
	"X-Custom-Token":                  "H-CUSTOMTOKEN-SECRET",
	"X-Csrftoken":                     "H-CSRF-SECRET",
	"X-Jwt-Assertion":                 "H-JWT-SECRET",
	"X-Goog-Authenticated-User-Email": "H-GOOGEMAIL-SECRET",
	"Session_id":                      "H-SESSIONUNDERSCORE-SECRET",
	"Bearer":                          "H-BEARER-SECRET",
	"Cookie":                          "H-COOKIE-SECRET",
	"X-Amz-Security-Token":            "H-AMZ-SECRET",
	"Chatgpt-Account-Id":              "H-CHATGPT-SECRET",
	"X-Client-Secret":                 "H-CLIENTSECRET-SECRET",
	"X-Apitoken":                      "H-APITOKEN-SECRET",
	"Accesskey":                       "H-ACCESSKEY-SECRET",
	"X-Sessiontoken":                  "H-SESSIONTOKEN-SECRET",
	"X-Usertoken":                     "H-USERTOKEN-SECRET",
	"X-Appkey":                        "H-APPKEY-SECRET",
	"X-Privatekey":                    "H-PRIVATEKEY-SECRET",
	"X-Licensekey":                    "H-LICENSEKEY-SECRET",
	"X-Refresh-Tokens":                "H-REFRESHTOKENS-SECRET",
	"X-Opaque":                        "H-OPAQUE-SECRET", // only IgnoreHeaders knows
}

func TestRecordScrubs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=R-COOKIE-SECRET")
		w.Header().Set("X-Amzn-Bedrock-Input-Token-Count", "12")
		w.Header().Set("X-Ratelimit-Token-Limit", "1000")
		w.Header().Set("Anthropic-Ratelimit-Tokens-Remaining", "99")
		w.Header().Set("Www-Authenticate", `Bearer realm="api"`)
		io.WriteString(w, `{"access_token":"R-ACCESS-SECRET","refresh_token":"R-REFRESH-SECRET","id_token":"R-ID-SECRET","account_id":"R-ACCOUNT-SECRET","safety_identifier":"R-USER-SECRET","code":"json-code-kept","ok":true}`)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "sub", "c.json")
	url := strings.Replace(srv.URL, "http://", "http://user:U-USERINFO-SECRET@", 1) + "/v1/models/x:generate?alt=sse&key=Q-KEY-SECRET&api-key=Q-APIKEY-SECRET&sig=Q-SIG-SECRET&access_token=Q-ACCESS-SECRET&sessiontoken=Q-SESSIONTOKEN-SECRET&code=Q-CODE-SECRET&tenant=Q-TENANT-SECRET"
	var opts []sendOpt
	for k, v := range credentialHeaders {
		opts = append(opts, func(r *http.Request) { r.Header[k] = []string{v} })
	}
	opts = append(opts, header("Idempotency-Key", "idem-1"))

	rec := &tb{TB: t}
	ropts := []Option{Redact("account_id", "tenant"), IgnoreHeaders("x-opaque")}
	rt := Record(rec, path, nil, ropts...)
	form := "grant_type=refresh_token&refresh_token=B-REFRESH-SECRET&client_secret=B-CLIENT-SECRET&scope=chat" +
		"&code=B-CODE-SECRET&code_verifier=B-VERIFIER-SECRET&device_code=B-DEVICE-SECRET&password=B-PASSWORD-SECRET" +
		"&assertion=B-ASSERTION-SECRET&client_assertion=B-CLIENTASSERTION-SECRET&subject_token=B-SUBJECT-SECRET&actor_token=B-ACTOR-SECRET"
	live := send(t, rt, "POST", url, "application/x-www-form-urlencoded", form, opts...)
	if !strings.Contains(live, "R-ACCESS-SECRET") {
		t.Fatalf("live response %s: the recorder must not change what the client sees", live)
	}
	send(t, rt, "POST", srv.URL, "application/json", `{"refresh_token":"J-REFRESH-SECRET","client_secret":"J-CLIENT-SECRET","api_key":"J-APIKEY-SECRET","password":"J-PASSWORD-SECRET","model":"m"}`)
	send(t, rt, "POST", srv.URL+"/token", "", "grant_type=refresh_token&refresh_token=F-REFRESH-SECRET")
	rec.done()
	raw, err := os.ReadFile(path)
	if err != nil || len(rec.errs) > 0 {
		t.Fatal(err, rec.errs)
	}
	if strings.Contains(string(raw), "SECRET") {
		for _, f := range strings.FieldsFunc(string(raw), func(r rune) bool { return !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ-", r) }) {
			if strings.HasSuffix(f, "-SECRET") {
				t.Errorf("cassette holds %s", f)
			}
		}
	}
	for _, keep := range []string{"X-Amzn-Bedrock-Input-Token-Count", "X-Ratelimit-Token-Limit", "Anthropic-Ratelimit-Tokens-Remaining", "Www-Authenticate", "Idempotency-Key", "alt=sse", "grant_type=refresh_token", "scope=chat", `\"model\":\"m\"`, "json-code-kept"} {
		if !strings.Contains(string(raw), keep) {
			t.Errorf("cassette lost %s", keep)
		}
	}

	// Replay scrubs what the client sends the same way, so the original
	// credentials match their redacted recording.
	rep := &tb{TB: t}
	rt = Replay(rep, path, ropts...)
	got := send(t, rt, "POST", url, "application/x-www-form-urlencoded", form, opts...)
	send(t, rt, "POST", srv.URL, "application/json", `{ "refresh_token": "OTHER", "client_secret": "x", "api_key": "y", "password": "z", "model": "m" }`)
	send(t, rt, "POST", srv.URL+"/token", "", "grant_type=refresh_token&refresh_token=OTHER")
	rep.done()
	if len(rep.errs) > 0 {
		t.Errorf("matching replay failed: %q", rep.errs)
	}
	if !strings.Contains(got, `"access_token":"redacted"`) || !strings.Contains(got, `"account_id":"redacted"`) {
		t.Errorf("replayed %s", got)
	}
}

func TestReplayMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	rec := &tb{TB: t}
	send(t, Record(rec, path, nil), "POST", srv.URL, "application/json", `{"q":1,"meta":{"run":"a"},"msgs":[{"id":"x","t":1}]}`, header("X-Trace", "1"))
	rec.done()

	rep := &tb{TB: t}
	rt := Replay(rep, path)
	send(t, rt, "POST", srv.URL+"/other", "application/json", `{"q":2,"meta":{"run":"b"},"msgs":[{"id":"y","t":1}]}`, header("X-Trace", "2"))
	if _, err := rt.RoundTrip(httptest.NewRequest("GET", srv.URL, nil)); err == nil {
		t.Error("a request past the cassette got a response")
	}
	rep.done()
	for _, want := range []string{"sent 2 requests, cassette has 1", "recorded POST", "$.q: got 2, want 1", "$.meta.run", "$.msgs[0].id", "headers"} {
		if !rep.failed(want) {
			t.Errorf("want %q in %q", want, rep.errs)
		}
	}

	rep = &tb{TB: t}
	rt = Replay(rep, path, IgnoreHeaders("X-Trace"), IgnoreFields("meta.run", "$.msgs[*].id"))
	send(t, rt, "POST", srv.URL, "application/json", `{"q":1,"meta":{"run":"b"},"msgs":[{"id":"y","t":1}]}`, header("X-Trace", "2"))
	rep.done()
	if len(rep.errs) > 0 {
		t.Errorf("ignored differences still fail: %q", rep.errs)
	}
}

func TestReplayFailsMissing(t *testing.T) {
	rep := &tb{TB: t}
	rep.run(func() { Replay(rep, filepath.Join(t.TempDir(), "none.json")) })
	if rep.skipped || !rep.failed("no cassette") {
		t.Errorf("missing cassette: skipped %v, failures %q", rep.skipped, rep.errs)
	}
}

func TestRecordKeepsCassetteOfFailedTest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte("good"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &tb{TB: t}
	send(t, Record(rec, path, nil), "POST", srv.URL, "application/json", `{}`)
	rec.Errorf("the scenario failed")
	rec.done()
	if b, _ := os.ReadFile(path); string(b) != "good" {
		t.Errorf("a failed test overwrote the cassette with %s", b)
	}
}

// A skipped test writes nothing, even after a real exchange, as the doc
// on Record says; whatever cassette exists stays as it was.
func TestRecordKeepsCassetteOfSkippedTest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"unsupported"}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &tb{TB: t}
	rt := Record(rec, path, http.DefaultTransport)
	req, _ := http.NewRequest("POST", srv.URL, strings.NewReader(`{}`))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	rec.skipped = true
	rec.done()
	if b, _ := os.ReadFile(path); string(b) != "old" {
		t.Errorf("a skipped test replaced the cassette with %s", b)
	}
	if len(rec.errs) > 0 || !rec.logged("skipped") {
		t.Errorf("skip: %q %q", rec.errs, rec.logs)
	}
}

func TestRecordSkipsSkippedTest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	rec := &tb{TB: t}
	Record(rec, path, nil)
	rec.skipped = true
	rec.done()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("a skipped test wrote a cassette (%v)", err)
	}
}

// A test that passes without sending a request has nothing to record, and
// must not replace an existing cassette with an empty one.
func TestRecordKeepsCassetteOfZeroRequestTest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte("good"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &tb{TB: t}
	Record(rec, path, nil)
	rec.done()
	if b, _ := os.ReadFile(path); string(b) != "good" {
		t.Errorf("a test with no requests overwrote the cassette with %s", b)
	}
	if len(rec.errs) > 0 || !rec.logged("no requests") {
		t.Errorf("zero requests: %q %q", rec.errs, rec.logs)
	}
}

// A header set straight on a request's map keeps the case it was given,
// while the recorder stores what http.Header.Set makes. Replay compares
// the two regardless of case.
func TestReplayHeaderCase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	rec := &tb{TB: t}
	raw := func(r *http.Request) { r.Header["x-request-id"] = []string{"raw-case"} }
	send(t, Record(rec, path, nil), "POST", srv.URL, "application/json", `{}`, raw)
	rec.done()
	for name, o := range map[string]sendOpt{
		"same raw case": raw,
		"canonical":     header("X-Request-Id", "raw-case"),
		"other case":    header("x-REQUEST-id", "raw-case"),
	} {
		rep := &tb{TB: t}
		send(t, Replay(rep, path), "POST", srv.URL, "application/json", `{}`, o)
		rep.done()
		if len(rep.errs) > 0 {
			t.Errorf("%s: replay failed: %q", name, rep.errs)
		}
	}
	rep := &tb{TB: t}
	send(t, Replay(rep, path), "POST", srv.URL, "application/json", `{}`, header("x-request-id", "other"))
	rep.done()
	if !rep.failed("headers") {
		t.Errorf("a differing header value passed: %q", rep.errs)
	}
}
