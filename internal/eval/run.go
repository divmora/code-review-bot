package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/internal/version"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// Model is one model under test.
type Model struct {
	Name   string     // as given: a profile or provider:model
	Review llm.Client // review model
	Verify llm.Client // verification model; nil uses Review
}

// Options configure a run.
type Options struct {
	Limits    config.Review     // review limits (batching, verify, passes, ...)
	Repo      config.RepoConfig // repository settings (profile, thresholds)
	Runs      int               // runs per case (LLM output varies); default 1
	LineSlack int               // lines either side of a known issue that still match
	// Concurrency is how many cases run at once per model; default 4.
	Concurrency int
	Logger      *slog.Logger
}

// Report is the result of an eval run.
type Report struct {
	Version   string         `json:"version"`
	Date      time.Time      `json:"date"`
	Profile   string         `json:"profile"`
	Runs      int            `json:"runs"`
	LineSlack int            `json:"line_slack"`
	Cases     int            `json:"cases"`
	Models    []*ModelResult `json:"models"`
}

// ModelResult aggregates one model's runs over every case.
type ModelResult struct {
	Model    string `json:"model"`
	Verifier string `json:"verifier,omitempty"`
	// StructuredOutput is how the client asked for JSON at the end of the
	// run: json_schema, json_object, forced_tool or prompt. For Bedrock,
	// "prompt" means the model rejected forced tool use.
	StructuredOutput string `json:"structured_output,omitempty"`
	VerifyStructured string `json:"verify_structured_output,omitempty"`

	Expected       int     `json:"expected"`
	Found          int     `json:"found"`
	Findings       int     `json:"findings"`
	TruePositives  int     `json:"true_positives"`
	FalsePositives int     `json:"false_positives"`
	Duplicates     int     `json:"duplicates"`
	Acceptable     int     `json:"acceptable"`
	WrongCategory  int     `json:"wrong_category"`
	Recall         float64 `json:"recall"`
	Precision      float64 `json:"precision"`
	F1             float64 `json:"f1"`
	// CleanRuns and CleanFalsePositives cover the cases with no expected
	// issues: findings there are all false positives.
	CleanRuns           int `json:"clean_runs"`
	CleanFalsePositives int `json:"clean_false_positives"`
	// SeverityMix counts the findings by severity (questions apart) over
	// all runs, to spot a model that inflates severities (issue #70).
	SeverityMix map[string]int `json:"severity_mix"`

	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	CachedInputTokens int `json:"cached_input_tokens"`
	// CacheWriteInputTokens is the part of InputTokens written to the
	// provider's prompt cache (issue #86).
	CacheWriteInputTokens int `json:"cache_write_input_tokens"`
	// Calls counts LLM requests (review and verify; retries not counted).
	Calls int `json:"calls"`
	// CallErrors counts requests that failed after retries.
	CallErrors int `json:"call_errors"`
	// JSONFailures counts responses without a usable JSON object.
	JSONFailures int `json:"json_failures"`
	// PartialRuns counts runs where some review batch failed.
	PartialRuns int `json:"partial_runs"`
	// FailedRuns counts runs where nothing could be reviewed.
	FailedRuns int `json:"failed_runs"`
	// VerifyErrors counts runs whose verification pass failed.
	VerifyErrors int `json:"verify_errors"`

	Seconds       float64 `json:"seconds"`        // sum of run times
	MedianSeconds float64 `json:"median_seconds"` // per run

	Runs []*CaseRun `json:"runs"`
}

// CaseRun is one review of one case.
type CaseRun struct {
	Case    string    `json:"case"`
	Run     int       `json:"run"`
	Score   Score     `json:"score"`
	Usage   llm.Usage `json:"usage"`
	Seconds float64   `json:"seconds"`
	// SeverityMix counts this run's findings by severity.
	SeverityMix map[string]int `json:"severity_mix,omitempty"`
	Errors      []string       `json:"errors,omitempty"` // failed batches, verify error
	Error       string         `json:"error,omitempty"`  // the run failed

	partial, verifyErr bool
}

// Run evaluates each model on every case.
func Run(ctx context.Context, models []Model, cases []*Case, opt Options) (*Report, error) {
	if len(cases) == 0 {
		return nil, errors.New("no eval cases")
	}
	opt.Runs = max(opt.Runs, 1)
	opt.Concurrency = max(opt.Concurrency, 1)
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	rep := &Report{
		Version: version.Version, Date: time.Now().UTC().Truncate(time.Second),
		Profile: string(opt.Repo.Profile), Runs: opt.Runs, LineSlack: opt.LineSlack, Cases: len(cases),
	}
	for _, m := range models {
		mr, err := runModel(ctx, m, cases, opt)
		if err != nil {
			return nil, err
		}
		rep.Models = append(rep.Models, mr)
	}
	return rep, nil
}

func runModel(ctx context.Context, m Model, cases []*Case, opt Options) (*ModelResult, error) {
	rc := &counting{Client: m.Review}
	var vc *counting
	if m.Verify != nil {
		vc = &counting{Client: m.Verify}
	}
	eng := &review.Engine{LLM: rc, Limits: opt.Limits, Logger: opt.Logger.With("model", m.Name), FindingsOnly: true}
	if vc != nil {
		eng.VerifyLLM = vc
	}
	mr := &ModelResult{Model: m.Name}
	if vc != nil {
		mr.Verifier = m.Verify.Name()
	}

	type job struct {
		c   *Case
		run int
	}
	var jobs []job
	for run := 1; run <= opt.Runs; run++ {
		for _, c := range cases {
			jobs = append(jobs, job{c, run})
		}
	}
	runs := make([]*CaseRun, len(jobs))
	sem := make(chan struct{}, opt.Concurrency)
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			runs[i] = runCase(ctx, eng, j.c, j.run, opt)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opt.Logger.Info("eval done", "model", m.Name, "runs", len(runs))

	var secs []float64
	byName := map[string]*Case{}
	for _, c := range cases {
		byName[c.Name] = c
	}
	for _, r := range runs {
		mr.Runs = append(mr.Runs, r)
		secs = append(secs, r.Seconds)
		mr.Seconds += r.Seconds
		mr.InputTokens += r.Usage.InputTokens
		mr.OutputTokens += r.Usage.OutputTokens
		mr.CachedInputTokens += r.Usage.CachedInputTokens
		mr.CacheWriteInputTokens += r.Usage.CacheWriteInputTokens
		if r.Error != "" {
			mr.FailedRuns++
			// A failed run finds nothing: its expected issues count as missed.
			mr.Expected += r.Score.Expected
			continue
		}
		if r.partial {
			mr.PartialRuns++
		}
		if r.verifyErr {
			mr.VerifyErrors++
		}
		if mr.SeverityMix == nil {
			mr.SeverityMix = map[string]int{}
		}
		for k, v := range r.SeverityMix {
			mr.SeverityMix[k] += v
		}
		s := r.Score
		mr.Expected += s.Expected
		mr.Found += len(s.Found)
		mr.Findings += s.Findings
		mr.TruePositives += s.TruePositives
		mr.FalsePositives += len(s.FalsePositives)
		mr.Duplicates += s.Duplicates
		mr.Acceptable += s.Acceptable
		mr.WrongCategory += s.WrongCategory
		if byName[r.Case].Clean() {
			mr.CleanRuns++
			mr.CleanFalsePositives += len(s.FalsePositives)
		}
	}
	for _, c := range []*counting{rc, vc} {
		if c == nil {
			continue
		}
		mr.Calls += int(c.calls.Load())
		mr.CallErrors += int(c.errors.Load())
		mr.JSONFailures += int(c.jsonFails.Load())
	}
	mr.StructuredOutput = llm.StructuredMode(m.Review)
	if m.Verify != nil {
		mr.VerifyStructured = llm.StructuredMode(m.Verify)
	}
	mr.Recall = ratio(mr.Found, mr.Expected)
	mr.Precision = ratio(mr.TruePositives, mr.TruePositives+mr.FalsePositives)
	if mr.Recall+mr.Precision > 0 {
		mr.F1 = round3(2 * mr.Recall * mr.Precision / (mr.Recall + mr.Precision))
	}
	mr.Seconds = round3(mr.Seconds)
	mr.MedianSeconds = round3(median(secs))
	return mr, nil
}

func runCase(ctx context.Context, eng *review.Engine, c *Case, run int, opt Options) *CaseRun {
	r := &CaseRun{Case: c.Name, Run: run, Score: Score{Expected: len(c.Expect)}}
	start := time.Now()
	in := review.Input{
		PR: &vcs.PR{
			Title: c.Title, Body: c.Description,
			BaseBranch: "main", HeadBranch: "eval/" + c.Name,
		},
		Files:   c.Files,
		Repo:    opt.Repo,
		Content: func(_ context.Context, p string) ([]byte, error) { return c.Content(p) },
	}
	for _, m := range c.Commits {
		in.Commits = append(in.Commits, vcs.Commit{Message: m})
	}
	if len(c.Full) > 0 {
		// files/ stands in for the repository: cross-file context comes
		// from the files the diff doesn't touch.
		in.Search, in.SearchSource = review.MapSearch(c.Full), "case files"
	}
	res, err := eng.Run(ctx, in)
	r.Seconds = round3(time.Since(start).Seconds())
	if err != nil {
		r.Error = err.Error()
		r.Score.Missed = ids(c.Expect)
		return r
	}
	r.Usage = res.Usage
	r.Errors = res.Errors
	r.partial = len(res.Errors) > 0
	if v := res.Verification; v != nil && v.Error != "" {
		r.verifyErr = true
		r.Errors = append(r.Errors, "verify: "+v.Error)
	}
	findings := append(append([]review.Finding{}, res.Findings...), res.Overflow...)
	r.SeverityMix = res.SeverityMix
	r.Score = ScoreFindings(c, findings, opt.LineSlack)
	return r
}

func ids(list []Issue) []string {
	out := make([]string, len(list))
	for i, is := range list {
		out[i] = is.ID
	}
	return out
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return round3(float64(a) / float64(b))
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// counting wraps a client to count calls, failures and responses whose
// JSON is missing or not an object.
type counting struct {
	llm.Client
	calls, errors, jsonFails atomic.Int64
}

func (c *counting) StructuredMode() string { return llm.StructuredMode(c.Client) }

func (c *counting) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	c.calls.Add(1)
	resp, err := c.Client.Complete(ctx, req)
	if err != nil {
		if ctx.Err() == nil {
			c.errors.Add(1)
			if errors.Is(err, llm.ErrNoJSON) || strings.Contains(strings.ToLower(err.Error()), "json") {
				c.jsonFails.Add(1)
			}
		}
		return resp, err
	}
	if req.Schema != nil {
		var obj map[string]json.RawMessage
		if json.Unmarshal(resp.JSON, &obj) != nil {
			c.jsonFails.Add(1)
		}
	}
	return resp, nil
}

// String is a one-line summary, for logs.
func (m *ModelResult) String() string {
	return fmt.Sprintf("%s: recall %.2f precision %.2f (%d/%d found, %d false positives)", m.Model, m.Recall, m.Precision, m.Found, m.Expected, m.FalsePositives)
}
