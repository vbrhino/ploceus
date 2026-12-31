package runs

import (
	"fmt"
	"path"
	"strings"
)

const mostReportPatterns = 50

// Reports checks the patterns of the reports of a run: it refuses those that could leave the folder or can't be read.
func Reports(patterns []string) error {
	if len(patterns) > mostReportPatterns {
		return fmt.Errorf("%d patterns, more than %d", len(patterns), mostReportPatterns)
	}
	for _, p := range patterns {
		if err := reportPattern(p); err != nil {
			return err
		}
	}
	return nil
}

func reportPattern(p string) error {
	switch {
	case p == "":
		return fmt.Errorf("%q: an empty pattern", p)
	case path.IsAbs(p):
		return fmt.Errorf("%q: an absolute pattern", p)
	case strings.Contains(p, "\\"):
		return fmt.Errorf("%q: a pattern with a backslash", p)
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." {
			return fmt.Errorf("%q: a pattern with a .. part", p)
		}
		if _, err := path.Match(part, ""); err != nil {
			return fmt.Errorf("%q: %w", p, err)
		}
	}
	return nil
}
