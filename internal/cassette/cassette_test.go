package cassette

import (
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
