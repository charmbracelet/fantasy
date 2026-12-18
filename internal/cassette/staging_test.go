package cassette

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"charm.land/fantasy/v2/internal/testenv"
)

// hyperHost matches any Hyper deployment's host name.
var hyperHost = regexp.MustCompile(`hyper\.[a-z0-9-]+\.[a-z]{2,}`)

// TestNoStagingHosts fails if a testdata file names a Hyper deployment
// other than production, or the host in HYPER_URL and its domain. Staging
// hosts are internal; recordings must carry the production URL.
func TestNoStagingHosts(t *testing.T) {
	var needles []string
	if u, err := url.Parse(testenv.Lookup("HYPER_URL")); err == nil && u.Hostname() != "" && !strings.HasSuffix(u.Hostname(), "charm.land") {
		labels := strings.Split(u.Hostname(), ".")
		needles = append(needles, u.Hostname())
		if n := len(labels); n >= 2 && len(labels[n-2]) >= 5 {
			needles = append(needles, labels[n-2]) // the domain's own name, under any TLD
		}
	}
	err := filepath.WalkDir("../..", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && p != "../.." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.Contains(filepath.ToSlash(p), "/testdata/") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range hyperHost.FindAll(b, -1) {
			if string(m) != "hyper.charm.land" {
				t.Errorf("%s names a non-production Hyper host", p)
				break
			}
		}
		for i, n := range needles {
			if bytes.Contains(b, []byte(n)) {
				t.Errorf("%s contains part %d of HYPER_URL", p, i)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
