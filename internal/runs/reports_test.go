package runs

import (
	"fmt"
	"strings"
	"testing"
)

// Catches: a pattern that leaves the folder or can't be read being accepted, or one that is fine refused.
func TestReportsRefusesBadPatterns(t *testing.T) {
	if err := Reports([]string{"**/target/surefire-reports", "a/*.xml", "a/b?.xml", "[ab]/x", "**/**/x"}); err != nil {
		t.Fatal(err)
	}
	valid := make([]string, mostReportPatterns)
	for i := range valid {
		valid[i] = "x"
	}
	if err := Reports(valid); err != nil {
		t.Fatal(err)
	}
	if err := Reports(append(valid, "x")); err == nil {
		t.Error("more than the limit of patterns was accepted")
	}
	for _, bad := range []string{"", "/x", "a/../b", "..", `a\b`, "a[", "**/["} {
		err := Reports([]string{bad})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", bad)) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
