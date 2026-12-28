package review

import "strings"

// ConfigSource is the commit the repository's own review settings
// (.codereview.yaml and the guideline files) were read from.
type ConfigSource struct {
	// Branch is the PR's target branch.
	Branch string `json:"branch,omitempty"`
	SHA    string `json:"sha"`
	// Fallback says why SHA is the PR's base commit and not the head of
	// Branch ("" when it is the head).
	Fallback string `json:"fallback,omitempty"`
}

// String is e.g. "main@abc1234".
func (s *ConfigSource) String() string {
	if s.Fallback != "" {
		return "base commit " + short(s.SHA)
	}
	return s.Branch + "@" + short(s.SHA)
}

// markdown is the source for the review details. A branch name can hold
// backticks.
func (s *ConfigSource) markdown() string {
	out := "from `" + strings.ReplaceAll(s.String(), "`", "'") + "`"
	if s.Fallback != "" {
		out += " (" + s.Fallback + ")"
	}
	return out
}
