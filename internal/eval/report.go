package eval

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
)

// ReadReport reads a report written with --format json.
func ReadReport(path string) (*Report, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Report
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(r.Models) == 0 {
		return nil, fmt.Errorf("%s: not an eval report (no models)", path)
	}
	return &r, nil
}

// WriteJSON writes the full report, per-case runs included.
func WriteJSON(w io.Writer, r *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func pct(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }

func perRun(total, runs int) string {
	if runs == 0 {
		return "-"
	}
	n := float64(total) / float64(runs)
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", n/1000)
	}
	return fmt.Sprintf("%.0f", n)
}

func structured(m *ModelResult) string {
	s := m.StructuredOutput
	if s == "" {
		s = "?"
	}
	if m.VerifyStructured != "" && m.VerifyStructured != m.StructuredOutput {
		s += " (verify: " + m.VerifyStructured + ")"
	}
	return s
}

// WriteText writes a summary table and, per model, the missed issues and
// false positives.
func WriteText(w io.Writer, r *Report) error {
	_, _ = fmt.Fprintf(w, "codereview eval %s: %d cases × %d run(s), profile %s, line slack %d\n\n",
		r.Version, r.Cases, r.Runs, orDash(r.Profile), r.LineSlack)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "MODEL\tRECALL\tPRECISION\tF1\tFOUND\tFP\tCLEAN FP\tTOKENS IN/OUT PER RUN\tMEDIAN\tCALLS\tERRORS\tJSON FAIL\tPARTIAL\tSTRUCTURED")
	for _, m := range r.Models {
		runs := len(m.Runs)
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%.2f\t%d/%d\t%d\t%d\t%s/%s\t%.1fs\t%d\t%d\t%d\t%d\t%s\n",
			m.Model, pct(m.Recall), pct(m.Precision), m.F1, m.Found, m.Expected, m.FalsePositives, m.CleanFalsePositives,
			perRun(m.InputTokens, runs), perRun(m.OutputTokens, runs), m.MedianSeconds,
			m.Calls, m.CallErrors+m.FailedRuns, m.JSONFailures, m.PartialRuns, structured(m))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, m := range r.Models {
		if runs := len(m.Runs); m.CachedInputTokens > 0 || m.CacheWriteInputTokens > 0 {
			_, _ = fmt.Fprintf(w, "%s prompt cache per run: %s read, %s written\n", m.Model, perRun(m.CachedInputTokens, runs), perRun(m.CacheWriteInputTokens, runs))
		}
	}
	for _, m := range r.Models {
		_, _ = fmt.Fprintf(w, "\n%s\n", m.Model)
		for _, run := range m.Runs {
			tag := run.Case
			if r.Runs > 1 {
				tag += fmt.Sprintf(" (run %d)", run.Run)
			}
			if run.Error != "" {
				_, _ = fmt.Fprintf(w, "  ✗ %s: failed: %s\n", tag, run.Error)
				continue
			}
			mark := "✓"
			if len(run.Score.Missed) > 0 || len(run.Score.FalsePositives) > 0 {
				mark = "•"
			}
			_, _ = fmt.Fprintf(w, "  %s %s: found %d/%d, %d false positive(s), %.1fs\n",
				mark, tag, len(run.Score.Found), run.Score.Expected, len(run.Score.FalsePositives), run.Seconds)
			if len(run.Score.Missed) > 0 {
				_, _ = fmt.Fprintf(w, "      missed: %s\n", strings.Join(run.Score.Missed, ", "))
			}
			for _, fp := range run.Score.FalsePositives {
				_, _ = fmt.Fprintf(w, "      false positive: %s:%d-%d [%s/%s] %s\n", fp.Path, fp.StartLine, fp.EndLine, fp.Severity, fp.Category, fp.Title)
			}
			for _, e := range run.Errors {
				_, _ = fmt.Fprintf(w, "      error: %s\n", e)
			}
		}
	}
	return nil
}

// WriteMarkdown writes the tested-models table (docs/tested-models.md)
// for one or more reports.
func WriteMarkdown(w io.Writer, reports ...*Report) error {
	var b strings.Builder
	b.WriteString("| Model | Structured output | Recall | Precision | F1 | False positives on clean diffs | Tokens in/out per case | Median time per case | JSON failures | Partial runs | Cases × runs | Version | Date |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range reports {
		for _, m := range r.Models {
			runs := len(m.Runs)
			model := "`" + m.Model + "`"
			if m.Verifier != "" && m.Verifier != m.Model {
				model += " (verify: `" + m.Verifier + "`)"
			}
			_, _ = fmt.Fprintf(&b, "| %s | %s | %s (%d/%d) | %s | %.2f | %d in %d runs | %s / %s | %.1fs | %d | %d | %d × %d | %s | %s |\n",
				model, structured(m), pct(m.Recall), m.Found, m.Expected, pct(m.Precision), m.F1,
				m.CleanFalsePositives, m.CleanRuns, perRun(m.InputTokens, runs), perRun(m.OutputTokens, runs),
				m.MedianSeconds, m.JSONFailures, m.PartialRuns+m.FailedRuns, r.Cases, r.Runs, r.Version, r.Date.Format("2006-01-02"))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
