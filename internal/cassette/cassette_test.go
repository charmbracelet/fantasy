package cassette

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAll(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/cassettes/*/*/*.json")
	if len(files) < 100 {
		t.Fatalf("found %d cassettes", len(files))
	}
	streams := 0
	for _, f := range files {
		is, err := Load(f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for i := range is {
			if is[i].IsStream() {
				streams++
			}
		}
	}
	if streams == 0 {
		t.Fatal("no streaming interactions found")
	}
}

func TestBinaryBodies(t *testing.T) {
	is, err := Load("../../testdata/cassettes/TestBedrockBasicAuth/simple_streaming.json")
	if err != nil {
		t.Skip(err)
	}
	b := is[0].ResponseBody()
	if len(b) < 16 || b[0] != 0 {
		t.Fatalf("eventstream body looks wrong: % x", b[:min(16, len(b))])
	}
}

// TestNoSecrets fails if a recorded cassette contains something that looks
// like a credential.
func TestNoSecrets(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/cassettes/*/*/*.json")
	more, _ := filepath.Glob("../../testdata/cassettes/*/*.json")
	for _, f := range append(files, more...) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range []string{"sk-ant-api", "sk-proj-", "AKIA", `"Authorization"`, `"X-Api-Key"`} {
			if bytes.Contains(b, []byte(needle)) {
				t.Errorf("%s contains %q", f, needle)
			}
		}
	}
}
