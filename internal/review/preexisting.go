package review

import "github.com/divmora/code-review-bot/pkg/diff"

// A problem the change didn't cause (it renamed a variable in an old raw
// query, say) is worth a comment, but the author's score shouldn't pay for
// it. The verifier says when that is so; replacesCode checks that it can be.

// replacesCode reports whether the finding's lines replace earlier ones: a
// block of changes with both removed lines and an added line of the finding.
// Without that nothing in the diff shows the problem is old.
func replacesCode(f *diff.File, fd Finding) bool {
	if f == nil || f.Status == diff.Added || fd.removal {
		return false
	}
	start := fd.StartLine
	if start <= 0 {
		start = fd.EndLine
	}
	for _, h := range f.Hunks {
		removed, hit := false, false
		for _, l := range h.Lines {
			switch l.Kind {
			case diff.Context:
				removed, hit = false, false
			case diff.Del:
				removed = true
			case diff.Add:
				hit = hit || l.NewNo >= start && l.NewNo <= fd.EndLine
			}
			if removed && hit {
				return true
			}
		}
	}
	return false
}

func preexistingNote(f Finding) string {
	if f.Preexisting {
		return " (there before this change)"
	}
	return ""
}
