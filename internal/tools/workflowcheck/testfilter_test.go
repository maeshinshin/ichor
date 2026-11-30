package workflowcheck

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// notRunByTest are the only packages with tests that `make test` may skip.
var notRunByTest = []string{"/test/e2e"}

// TestMakeTestFilterKeepsEveryTestedPackage reads the package filter of the Makefile's test recipe and fails when it
// drops a package that has _test.go files (a loose `/e2e` once dropped test/harness/e2elabels).
func TestMakeTestFilterKeepsEveryTestedPackage(t *testing.T) {
	mk, err := os.ReadFile(repoRoot + "/Makefile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`go list \./\.\.\. \| grep -v '?([^' )]+)'?\)`).FindSubmatch(mk)
	if m == nil {
		t.Fatal("no `go list ./... | grep -v …` filter found in the Makefile test recipe")
	}
	filter := regexp.MustCompile(strings.ReplaceAll(string(m[1]), "$$", "$")) // make turns $$ into $
	cmd := exec.Command("go", "list", "-f", `{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}`, "./...")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for p := range strings.FieldsSeq(string(out)) {
		if filter.MatchString(p) && !strings.HasSuffix(p, notRunByTest[0]) {
			t.Errorf("the make test filter %q drops %s, which has tests", m[1], p)
		}
	}
}
