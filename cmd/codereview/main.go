// Command codereview reviews one pull request (or local changes) per run
// with any LLM provider, from the command line or in CI/CD.
//
// For webhook-driven reviews across many repositories, a queue, SSO and an
// admin UI, see Divmora Code Review Console, which uses this engine.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/divmora/code-review-bot/internal/app"
	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/internal/version"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

const usage = `codereview — AI code review for GitHub, GitLab and Bitbucket with any LLM provider

Usage:
  codereview review [PR_URL] [flags]   Review a pull/merge request (or local changes with --local)
  codereview ask PR_URL "question"     Ask a question about a pull/merge request
  codereview labels ISSUE_URL [flags]  Pick the project's own labels for an issue (GitLab, GitHub)
  codereview labels PR_URL [flags]     Try the label settings on a reviewed PR/MR; writes nothing
  codereview models [flags]            Show providers, model profiles and the active model chain
  codereview ping [flags]              Send a tiny request to check model credentials
  codereview config validate [flags]   Check the config (and $CODEREVIEW_OVERRIDES) without calling a model
  codereview eval [flags]              Measure review quality per model on a benchmark (recall, precision, cost)
  codereview learn [flags]             Turn a reply to a review comment into a team learning (JSON on stdin)
  codereview version

Pick a model with --model, CODEREVIEW_MODEL or "model:" in codereview.yaml:
  openai:<model>  anthropic:<model>  gemini:<model>  bedrock:<model-id>  azure:<deployment>
  ollama:<model>  openrouter:<model>  groq:<model>  litellm:<model>  ... or a profile name

Run "codereview <command> -h" for flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "review":
		err = cmdReview(ctx, os.Args[2:])
	case "ask":
		err = cmdAsk(ctx, os.Args[2:])
	case "labels":
		err = cmdLabels(ctx, os.Args[2:])
	case "models":
		err = cmdModels(os.Args[2:])
	case "ping":
		err = cmdPing(ctx, os.Args[2:])
	case "config":
		err = cmdConfig(ctx, os.Args[2:])
	case "learn":
		err = cmdLearn(ctx, os.Args[2:])
	case "eval":
		err = cmdEval(ctx, os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println(version.Version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	var ec exitCode
	if errors.As(err, &ec) {
		os.Exit(int(ec))
	}
	if err != nil {
		_, _ = fmt.Fprintln(logOutput(), "error:", err)
		os.Exit(1)
	}
}

// logOutput is where logs and the final error go: stderr, or stdout when
// CODEREVIEW_RESULT_MARKER is set. That marker means the caller reads both
// streams merged (the console reads Kubernetes pod logs). With two streams,
// the container runtime records them separately and splits a long result
// line into partial records, so a log line written meanwhile can end up
// inside the result. One stream keeps logs and result in order: writes to
// one *os.File don't interleave.
func logOutput() *os.File {
	if os.Getenv("CODEREVIEW_RESULT_MARKER") != "" {
		return os.Stdout
	}
	return os.Stderr
}

type exitCode int

func (e exitCode) Error() string { return "exit " + strconv.Itoa(int(e)) }

type common struct {
	config  string
	model   string
	verbose bool
	json    bool
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.config, "config", "", "config file (default $CODEREVIEW_CONFIG, then the YAML in $CODEREVIEW_CONFIG_YAML, then ./codereview.yaml)")
	fs.StringVar(&c.model, "model", "", "model profile or provider:model (overrides config and CODEREVIEW_MODEL)")
	fs.BoolVar(&c.verbose, "verbose", false, "debug logging")
}

func (c *common) setup() (*config.Config, *slog.Logger, error) {
	level := slog.LevelInfo
	if c.verbose {
		level = slog.LevelDebug
	}
	var h slog.Handler
	if c.json {
		h = slog.NewJSONHandler(logOutput(), &slog.HandlerOptions{Level: level})
	} else {
		h = slog.NewTextHandler(logOutput(), &slog.HandlerOptions{Level: level})
	}
	logger := slog.New(h)
	slog.SetDefault(logger)
	cfg, err := config.Load(c.config)
	return cfg, logger, err
}

func cmdReview(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	var c common
	c.register(fs)
	local := fs.Bool("local", false, "review the local git checkout instead of a PR")
	dir := fs.String("dir", ".", "repository directory for --local")
	base := fs.String("base", "", "with --local: diff against this ref (e.g. origin/main); default reviews uncommitted changes")
	post := fs.Bool("post", false, "publish comments and the summary to the PR (default: print only)")
	full := fs.Bool("full", false, "ignore previous reviews and review every file")
	auto := fs.Bool("auto", false, "apply the repo's auto_review rules (drafts, title keywords, base branches), as in CI")
	format := fs.String("format", "text", "output: text, markdown, json, sarif")
	output := fs.String("output", "", "write the report to a file instead of stdout")
	failOn := fs.String("fail-on", "", "exit 3 if a finding is at least this severe: critical, major, minor, nitpick")
	profile := fs.String("profile", "", "override review profile: chill, balanced, assertive")
	maxComments := fs.Int("max-comments", 0, "override the inline comment limit")
	minSeverity := fs.String("min-severity", "", "drop findings below this severity: critical, major, minor, nitpick")
	scoreLabels := fs.Bool("score-labels", false, "with --post: set Quality/Security/Maintainability score labels on the PR/MR")
	commitStatus := fs.Bool("commit-status", false, "with --post: set a \"codereview\" status on the reviewed commit (running, then success/failed)")
	approve := fs.Bool("approve", false, "with --post: approve the PR/MR when the review passes the rule in review.approve (block, min_score, withdraw); --approve=false turns off the config's approve.enabled")
	verifyModel := fs.String("verify-model", "", "model for the verification pass (profile or provider:model); default review.verify_model or the review model")
	diagram := fs.String("diagram", "", "flow diagram in the walkthrough: off, auto (when the change spans several layers) or always; default the repo config's diagram (off)")
	labels := fs.String("labels", "", "label suggestions: off, suggest (a line in the walkthrough) or apply (also set them on the PR, with --post); default the repo config's labels.mode (off). Only the project's own labels that labels.allow matches are used")
	diagramOnly := fs.Bool("diagram-only", false, "draw the flow diagram for the current head from the last review, without reviewing again; with --post it replaces the diagram in the summary")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "Usage: codereview review [PR_URL] [flags]\n\nWithout PR_URL, the PR is detected from GitHub Actions, GitLab CI or Bitbucket Pipelines, or use --local.\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(reorder(args))
	cfg, logger, err := c.setup()
	if err != nil {
		return err
	}
	runner := &app.Runner{Cfg: cfg, Logger: logger, ModelOverride: c.model, VerifyModelOverride: *verifyModel}
	if (*scoreLabels || *commitStatus || *approve) && !*post {
		return errors.New("--score-labels, --commit-status and --approve need --post")
	}
	// Flags win over the config (issue #40); set records which were given,
	// so --approve=false can turn off what the config turns on.
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	given := func(name string, v bool) *bool {
		if !set[name] {
			return nil
		}
		return &v
	}
	var failOnFlag *string
	if set["fail-on"] {
		if err := config.CheckSeverity("--fail-on", *failOn); err != nil {
			return err
		}
		failOnFlag = failOn
	}
	// CODEREVIEW_OVERRIDES carries per-repository settings as JSON (set by
	// Divmora Code Review Console); flags override it.
	ov, err := overridesFromEnv(cfg)
	if err != nil {
		return err
	}
	// The approval rule is review.approve; --approve turns it on or off
	// for one run (issue #42).
	var approval *app.Approval
	if *post {
		if approval, err = approvalFrom(cfg.Review.Approve, set["approve"], *approve); err != nil {
			return err
		}
	}
	if *diagram != "" {
		switch *diagram {
		case review.DiagramOff, review.DiagramAuto, review.DiagramAlways:
		default:
			return fmt.Errorf("--diagram %q: want off, auto or always", *diagram)
		}
		if ov == nil {
			ov = &config.Overrides{}
		}
		ov.Diagram = diagram
	}
	if *labels != "" {
		switch *labels {
		case config.LabelsOff, config.LabelsSuggest, config.LabelsApply:
		default:
			return fmt.Errorf("--labels %q: want off, suggest or apply", *labels)
		}
		if ov == nil {
			ov = &config.Overrides{}
		}
		if ov.Labels == nil {
			ov.Labels = &config.Labels{}
		}
		ov.Labels.Mode = *labels
	}
	if *diagramOnly && (*local || *full || *auto || *approve || *scoreLabels || *commitStatus) {
		return errors.New("--diagram-only can't be combined with --local, --full, --auto, --approve, --score-labels or --commit-status")
	}
	if *profile != "" || *maxComments > 0 || *minSeverity != "" {
		runner.Override = func(rc *config.RepoConfig) {
			if *profile != "" {
				rc.Profile = config.Profile(*profile)
			}
			if *maxComments > 0 {
				rc.MaxComments = *maxComments
			}
			if *minSeverity != "" {
				rc.MinSeverity = *minSeverity
			}
		}
	}

	var client vcs.Client
	var ref vcs.Ref
	switch {
	case *local:
		if *post {
			return errors.New("--post cannot be used with --local")
		}
		client = &vcs.LocalClient{Dir: *dir, Base: *base}
		ref = vcs.Ref{Platform: vcs.Local, Host: "local", Repo: *dir}
	case fs.NArg() > 0:
		if ref, err = vcs.ParseURL(fs.Arg(0)); err != nil {
			return err
		}
	default:
		var ok bool
		if ref, ok = refFromCI(); !ok {
			fs.Usage()
			return errors.New("no PR given: pass a PR/MR URL, use --local, or run inside a GitHub Actions pull_request job, a GitLab merge request pipeline or a Bitbucket pull-request pipeline")
		}
		logger.Info("detected pull request from CI", "pr", ref.String())
	}
	if client == nil {
		if client, err = runner.ClientFor(ref); err != nil {
			return err
		}
	}

	if *diagramOnly {
		return diagramOnlyRun(ctx, runner, client, ref, *post, ov, *format, *output, logger)
	}
	out, err := runner.Review(ctx, client, ref, app.Options{Auto: *auto, Full: *full, Post: *post, Overrides: ov, ScoreLabels: given("score-labels", *scoreLabels), CommitStatus: given("commit-status", *commitStatus), FailOn: failOnFlag, Approval: approval})
	if err != nil {
		return err
	}
	if out.SkipReason != "" {
		logger.Info("review skipped", "reason", out.SkipReason)
		if *format == "json" {
			b, _ := json.Marshal(map[string]any{"skipped": true, "skip_reason": out.SkipReason})
			return writeReport(*output, string(b)+"\n")
		}
		return nil
	}
	res := out.Result
	var text string
	switch *format {
	case "text":
		text = review.Text(res, *output == "" && isTTY(os.Stdout))
	case "markdown", "md":
		text = review.Markdown(res)
	case "json":
		b, _ := json.MarshalIndent(res, "", "  ")
		text = string(b) + "\n"
	case "sarif":
		b, err := review.SARIF(res)
		if err != nil {
			return err
		}
		text = string(b) + "\n"
	default:
		return fmt.Errorf("unknown --format %q", *format)
	}
	if *format == "json" {
		// Add publish details for callers such as the console.
		var m map[string]any
		if json.Unmarshal([]byte(text), &m) == nil {
			m["posted"] = out.Posted
			m["rejected"] = len(out.Rejected)
			m["pr_url"] = out.PR.URL
			if out.Approval != "" {
				m["approval"], m["approval_reason"] = out.Approval, out.ApprovalReason
			}
			if out.Stale {
				// The PR moved on while this ran: the review is of head_sha,
				// and was not posted (or, after posting, not approved).
				m["stale"], m["current_head_sha"] = true, out.CurrentHead
			}
			switch out.EndedDuringReview {
			case vcs.StateMerged:
				m["merged_during_review"] = true
			case vcs.StateClosed:
				m["closed_during_review"] = true
			}
			b, _ := json.MarshalIndent(m, "", "  ")
			text = string(b) + "\n"
		}
	}
	if err := writeReport(*output, text); err != nil {
		return err
	}
	if out.Stale {
		logger.Warn("a newer commit was pushed during the review", "reviewed", res.HeadSHA, "head", out.CurrentHead, "posted", out.Posted)
	} else if *post {
		logger.Info("published review", "pr", ref.String(), "inline_comments", out.Posted, "not_inline", len(out.Rejected)+len(res.Overflow))
	}
	if out.FailOn != "" && out.FailOn != "none" {
		min := review.ParseSeverity(out.FailOn)
		for _, f := range append(append([]review.Finding{}, res.Findings...), res.Overflow...) {
			if f.Severity.AtLeast(min) {
				logger.Warn("failing: finding at or above fail_on", "fail_on", out.FailOn, "severity", f.Severity, "path", f.Path, "line", f.EndLine)
				return exitCode(3)
			}
		}
	}
	return nil
}

// diagramOnlyRun draws the flow diagram for a PR's head (the "@bot
// diagram" command) and reports it: the Mermaid as text or markdown, or
// JSON with the diagram and its token use (for the console).
func diagramOnlyRun(ctx context.Context, runner *app.Runner, client vcs.Client, ref vcs.Ref, post bool, ov *config.Overrides, format, output string, logger *slog.Logger) error {
	out, err := runner.Diagram(ctx, client, ref, post, ov)
	if err != nil {
		return err
	}
	if post && out.Diagram != nil {
		logger.Info("published flow diagram", "pr", ref.String())
	}
	switch format {
	case "json":
		m := map[string]any{"diagram_only": true, "diagram": out.Diagram, "diagram_note": out.Note, "diagram_usage": out.Usage, "usage": out.Usage, "model": out.Model, "head_sha": out.PR.HeadSHA, "pr_url": out.PR.URL}
		b, _ := json.MarshalIndent(m, "", "  ")
		return writeReport(output, string(b)+"\n")
	case "markdown", "md":
		return writeReport(output, review.DiagramSection(out.Diagram))
	case "text":
		if out.Diagram == nil {
			return writeReport(output, "No flow diagram: "+out.Note+"\n")
		}
		return writeReport(output, out.Diagram.Mermaid+"\n")
	}
	return fmt.Errorf("unknown --format %q", format)
}

func cmdAsk(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	var c common
	c.register(fs)
	post := fs.Bool("post", false, "post the answer as a PR comment")
	_ = fs.Parse(reorder(args))
	if fs.NArg() < 2 {
		return errors.New(`usage: codereview ask PR_URL "question" [--post]`)
	}
	cfg, logger, err := c.setup()
	if err != nil {
		return err
	}
	ref, err := vcs.ParseURL(fs.Arg(0))
	if err != nil {
		return err
	}
	runner := &app.Runner{Cfg: cfg, Logger: logger, ModelOverride: c.model}
	client, err := runner.ClientFor(ref)
	if err != nil {
		return err
	}
	ov, err := overridesFromEnv(cfg)
	if err != nil {
		return err
	}
	ans, err := runner.Answer(ctx, client, ref, strings.Join(fs.Args()[1:], " "), *post, ov)
	if err != nil {
		return err
	}
	return writeReport("", ans+"\n")
}

// cmdLabels picks the project's own labels for one issue (issue #88), with
// the same labels settings and rules as a pull request's labels. For a
// pull request it only shows what those settings would pick now.
func cmdLabels(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("labels", flag.ExitOnError)
	var c common
	c.register(fs)
	post := fs.Bool("post", false, "issues only: write one comment on the issue listing the labels (edited in place on a re-run) and, in apply mode, set them (default: print only)")
	labels := fs.String("labels", "", "suggest or apply; default the repository config's labels.mode (off: nothing is picked)")
	format := fs.String("format", "text", "output: text or json")
	output := fs.String("output", "", "write the report to a file instead of stdout")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "Usage: codereview labels ISSUE_URL|PR_URL [flags]\n\nPicks labels for a GitLab or GitHub issue from the project's labels that labels.allow matches.\nFor a pull/merge request it shows what the label settings would pick, from its last review, and never writes anything.\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(reorder(args))
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("usage: codereview labels ISSUE_URL|PR_URL [--post]")
	}
	if *format != "text" && *format != "json" {
		return fmt.Errorf("unknown --format %q: want text or json", *format)
	}
	cfg, logger, err := c.setup()
	if err != nil {
		return err
	}
	ref, err := vcs.ParseIssueURL(fs.Arg(0))
	preview := false
	if err != nil {
		pr, prErr := vcs.ParseURL(fs.Arg(0))
		if prErr != nil {
			return err
		}
		ref, preview = pr, true
	}
	if preview && *post {
		return errors.New("--post is for issues: a pull request's labels are set by \"codereview review --post\"")
	}
	ov, err := overridesFromEnv(cfg)
	if err != nil {
		return err
	}
	if *labels != "" {
		switch *labels {
		case config.LabelsOff, config.LabelsSuggest, config.LabelsApply:
		default:
			return fmt.Errorf("--labels %q: want off, suggest or apply", *labels)
		}
		if ov == nil {
			ov = &config.Overrides{}
		}
		if ov.Labels == nil {
			ov.Labels = &config.Labels{}
		}
		ov.Labels.Mode = *labels
	}
	runner := &app.Runner{Cfg: cfg, Logger: logger, ModelOverride: c.model}
	client, err := runner.ClientFor(ref)
	if err != nil {
		return err
	}
	if preview {
		out, err := runner.PreviewLabels(ctx, client, ref, ov)
		if err != nil {
			return err
		}
		return writeReport(*output, labelsReport(labelsRun{
			url: out.PR.URL, name: ref.String(), preview: true, labels: out.Labels, usage: out.LabelsUsage,
			model: out.Model, skipReason: out.SkipReason, errors: out.Errors}, *format))
	}
	out, err := runner.LabelIssue(ctx, client, ref, *post, ov)
	if err != nil {
		return err
	}
	if out.SkipReason != "" {
		logger.Info("labels skipped", "reason", out.SkipReason)
	}
	if *post && out.Posted {
		logger.Info("published issue labels", "issue", ref.String())
	}
	return writeReport(*output, labelsReport(labelsRun{
		url: out.Issue.URL, name: out.Issue.String(), labels: out.Labels, usage: out.LabelsUsage, model: out.Model,
		skipReason: out.SkipReason, covered: out.Covered, posted: out.Posted, errors: out.Errors}, *format))
}

// labelsRun is what the labels command did for an issue, or would do for
// a pull request (preview).
type labelsRun struct {
	url, name  string
	preview    bool
	labels     *review.LabelResult
	usage      llm.Usage
	model      string
	skipReason string
	covered    bool
	posted     bool
	errors     []string
}

// labelsReport is the labels command's output.
func labelsReport(out labelsRun, format string) string {
	if format == "json" {
		m := map[string]any{
			"labels": out.labels, "labels_usage": out.usage,
			"usage": out.usage, "model": out.model, "posted": out.posted,
		}
		if out.preview {
			m["pr_url"], m["preview"] = out.url, true
		} else {
			m["issue_url"] = out.url
		}
		if out.skipReason != "" {
			m["skipped"], m["skip_reason"] = true, out.skipReason
		}
		if out.covered {
			m["covered"] = true
		}
		if len(out.errors) > 0 {
			m["errors"] = out.errors
		}
		b, _ := json.MarshalIndent(m, "", "  ")
		return string(b) + "\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", firstNonEmptyStr(out.url, out.name))
	if out.preview {
		b.WriteString("Preview: nothing is written.\n")
	}
	if out.skipReason != "" {
		b.WriteString("Not labelled: " + out.skipReason + " (use --labels suggest or set labels.mode)\n")
		return b.String()
	}
	lr := out.labels
	if lr == nil {
		return b.String()
	}
	if len(lr.Suggested) == 0 {
		b.WriteString("No label picked.\n")
	}
	for _, p := range lr.Suggested {
		verb := "suggest"
		if lr.Mode == config.LabelsApply && !p.SuggestOnly {
			verb = "set"
		}
		fmt.Fprintf(&b, "  %-8s %s", verb, p.Name)
		if p.Reason != "" {
			b.WriteString("  (" + p.Reason + ")")
		}
		b.WriteString("\n")
	}
	if len(lr.Applied) > 0 {
		b.WriteString("Added: " + strings.Join(lr.Applied, ", ") + "\n")
	}
	if len(lr.Removed) > 0 {
		b.WriteString("Removed (the bot's own): " + strings.Join(lr.Removed, ", ") + "\n")
	}
	for _, s := range lr.Skipped {
		if s.Label != "" {
			fmt.Fprintf(&b, "  skipped  %s: %s\n", s.Label, s.Reason)
		} else {
			b.WriteString("  " + s.Reason + "\n")
		}
	}
	for _, e := range out.errors {
		b.WriteString("Error: " + e + "\n")
	}
	return b.String()
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func cmdModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ExitOnError)
	var c common
	c.register(fs)
	_ = fs.Parse(args)
	cfg, _, err := c.setup()
	if err != nil {
		return err
	}
	fmt.Println("Providers:", strings.Join(llm.Providers(), ", "))
	if len(cfg.Models) > 0 {
		fmt.Println("\nProfiles:")
		names := make([]string, 0, len(cfg.Models))
		for n := range cfg.Models {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			m := cfg.Models[n]
			extra := ""
			if m.Region != "" {
				extra += " region=" + m.Region
			}
			if m.BaseURL != "" {
				extra += " base_url=" + m.BaseURL
			}
			fmt.Printf("  %-14s %s%s\n", n, m.String(), extra)
		}
	}
	chain, err := cfg.ModelChain(c.model)
	if err != nil {
		fmt.Println("\nActive chain: none —", err)
		return nil
	}
	parts := make([]string, len(chain))
	for i, m := range chain {
		parts[i] = m.String()
	}
	fmt.Println("\nActive chain:", strings.Join(parts, " -> "))
	return nil
}

func cmdPing(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ping", flag.ExitOnError)
	var c common
	c.register(fs)
	_ = fs.Parse(args)
	cfg, logger, err := c.setup()
	if err != nil {
		return err
	}
	chain, err := cfg.ModelChain(c.model)
	if err != nil {
		return err
	}
	failed := 0
	for _, m := range chain {
		m.MaxRetries = -1
		cl, err := llm.New(m, logger)
		if err != nil {
			fmt.Printf("✗ %s: %v\n", m.String(), err)
			failed++
			continue
		}
		start := time.Now()
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		resp, err := cl.Complete(cctx, llm.Request{
			Messages:  []llm.Message{{Role: llm.User, Content: `Reply with the JSON {"ok": true}.`}},
			MaxTokens: 256,
			Schema: &llm.Schema{Name: "ping", JSON: map[string]any{
				"type": "object", "required": []string{"ok"},
				"properties": map[string]any{"ok": map[string]any{"type": "boolean"}},
			}},
		})
		cancel()
		if err != nil {
			fmt.Printf("✗ %s: %v\n", m.String(), err)
			failed++
			continue
		}
		fmt.Printf("✓ %s  %s  structured=%s  %d in / %d out tokens\n", m.String(), time.Since(start).Round(time.Millisecond), strings.TrimSpace(string(resp.JSON)), resp.Usage.InputTokens, resp.Usage.OutputTokens)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d models failed", failed, len(chain))
	}
	return nil
}

// cmdLearn reads {"repo","path","finding","reply","author","existing"} as
// JSON from stdin (or $CODEREVIEW_LEARN_INPUT) and prints whether the reply
// holds a reusable team learning. Divmora Code Review Console runs it when
// someone replies to one of the bot's comments.
func cmdLearn(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("learn", flag.ExitOnError)
	var c common
	c.register(fs)
	_ = fs.Parse(args)
	cfg, logger, err := c.setup()
	if err != nil {
		return err
	}
	raw := []byte(os.Getenv("CODEREVIEW_LEARN_INPUT"))
	if len(raw) == 0 {
		if raw, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20)); err != nil {
			return err
		}
	}
	var in review.LearnInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("learn input: %w", err)
	}
	chain, err := cfg.ModelChain(c.model)
	if err != nil {
		return err
	}
	client, err := llm.NewChain(chain, logger)
	if err != nil {
		return err
	}
	out, usage, err := review.Learn(ctx, client, in)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"learning": out.Learning, "text": out.Text, "path": out.Path, "this_change": out.ThisChange, "reason": out.Reason,
		"model": out.Model, "usage": usage})
	return writeReport("", string(b)+"\n")
}

// cmdConfig validates the config strictly: unknown keys, model profiles and
// providers, the model chain, the verify model, and CODEREVIEW_OVERRIDES
// when set. Divmora Code Review Console runs it through its executor, so
// the binary that will run reviews is the one that judges the config.
func cmdConfig(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "validate" {
		return fmt.Errorf("usage: codereview config validate [--config FILE] [--labels-from URL] [--format text|json]")
	}
	fs := flag.NewFlagSet("config validate", flag.ExitOnError)
	path := fs.String("config", "", "config file (default $CODEREVIEW_CONFIG, then the YAML in $CODEREVIEW_CONFIG_YAML, then ./codereview.yaml)")
	labelsFrom := fs.String("labels-from", "", "a pull request or issue URL: also check labels.deny and labels.require against that project's labels and .codereview.yaml (needs the code host token)")
	format := fs.String("format", "text", "output: text or json")
	_ = fs.Parse(args[1:])

	type report struct {
		OK       bool     `json:"ok"`
		Source   string   `json:"source,omitempty"`
		Chain    []string `json:"model_chain,omitempty"`
		Verify   string   `json:"verify_model,omitempty"`
		Models   []string `json:"profiles,omitempty"`
		Errors   []string `json:"errors,omitempty"`
		Warnings []string `json:"warnings,omitempty"`
		Version  string   `json:"version"`
	}
	rep := report{Version: version.Version}
	fail := func(err error) {
		rep.Errors = append(rep.Errors, strings.Split(err.Error(), "\n")...)
	}
	name, data, err := config.Source(*path)
	rep.Source = name
	var cfg *config.Config
	if err == nil {
		cfg, err = config.Strict(name, data)
	}
	if err != nil {
		fail(err)
	}
	if cfg != nil {
		for n := range cfg.Models {
			rep.Models = append(rep.Models, n)
		}
		sort.Strings(rep.Models)
		if chain, err := cfg.ModelChain(""); err == nil {
			for _, m := range chain {
				rep.Chain = append(rep.Chain, m.String())
			}
		}
		if v := cfg.Review.VerifyModel; v != "" {
			if m, err := cfg.ResolveModel(v); err == nil {
				rep.Verify = m.String()
			}
		}
		ov, err := overridesFromEnv(cfg)
		if err != nil {
			fail(err)
		}
		rep.Warnings = cfg.Review.Approve.Warnings("review.approve")
		if *labelsFrom == "" {
			rc := cfg.Review.Defaults
			ov.Apply(&rc)
			rep.Warnings = append(rep.Warnings, rc.Labels.Warnings(nil)...)
		} else {
			runner := &app.Runner{Cfg: cfg, Logger: slog.New(slog.NewTextHandler(logOutput(), nil))}
			warnings, cfgErr, err := runner.CheckLabels(ctx, *labelsFrom, ov)
			if cfgErr != nil {
				fail(cfgErr)
			}
			if err != nil {
				warnings = append(warnings, "labels weren't checked against the project: "+err.Error())
			}
			rep.Warnings = append(rep.Warnings, warnings...)
		}
	}
	rep.OK = len(rep.Errors) == 0

	if *format == "json" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := writeReport("", string(b)+"\n"); err != nil {
			return err
		}
	} else {
		src := rep.Source
		if src == "" {
			src = "defaults and environment"
		}
		if rep.OK {
			fmt.Printf("✓ config ok (%s)\n", src)
		} else {
			fmt.Printf("✗ config has %d problem(s) (%s)\n", len(rep.Errors), src)
			for _, e := range rep.Errors {
				fmt.Println("  -", e)
			}
		}
		if len(rep.Chain) > 0 {
			fmt.Println("  model chain:", strings.Join(rep.Chain, " -> "))
		}
		if rep.Verify != "" {
			fmt.Println("  verify model:", rep.Verify)
		}
		for _, w := range rep.Warnings {
			fmt.Println("  ! warning:", w)
		}
	}
	if !rep.OK {
		if *format == "json" {
			// Executors report the stderr error line; keep the reasons there too.
			return fmt.Errorf("config is invalid: %s", strings.Join(rep.Errors, "; "))
		}
		return exitCode(1)
	}
	return nil
}

func writeReport(path, text string) error {
	if path == "" {
		// Executors whose logs merge stdout and stderr (Kubernetes) set a
		// marker so they can find where the result starts.
		if m := os.Getenv("CODEREVIEW_RESULT_MARKER"); m != "" {
			text = "\n" + m + "\n" + text + "\n" + m + "-END\n"
		}
		_, err := fmt.Print(text)
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func overridesFromEnv(cfg *config.Config) (*config.Overrides, error) {
	raw := os.Getenv("CODEREVIEW_OVERRIDES")
	if raw == "" {
		return nil, nil
	}
	var ov config.Overrides
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ov); err != nil {
		return nil, fmt.Errorf("CODEREVIEW_OVERRIDES: %w", err)
	}
	profiles := map[string]bool{}
	for name := range cfg.Models {
		profiles[name] = true
	}
	if err := ov.Validate(profiles); err != nil {
		return nil, fmt.Errorf("CODEREVIEW_OVERRIDES: %w", err)
	}
	return &ov, nil
}

// refFromCI detects the PR in GitHub Actions, GitLab CI or Bitbucket Pipelines.
func refFromCI() (vcs.Ref, bool) {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if p := os.Getenv("GITHUB_EVENT_PATH"); p != "" {
			data, err := os.ReadFile(p)
			if err == nil {
				var ev struct {
					Number      int `json:"number"`
					PullRequest struct {
						Number int `json:"number"`
					} `json:"pull_request"`
					Issue struct {
						Number int `json:"number"`
					} `json:"issue"`
				}
				if json.Unmarshal(data, &ev) == nil {
					n := ev.PullRequest.Number
					if n == 0 {
						n = ev.Number
					}
					if n == 0 {
						n = ev.Issue.Number
					}
					host := strings.TrimPrefix(strings.TrimPrefix(os.Getenv("GITHUB_SERVER_URL"), "https://"), "http://")
					if host == "" {
						host = "github.com"
					}
					if n > 0 {
						return vcs.Ref{Platform: vcs.GitHub, Host: host, Repo: os.Getenv("GITHUB_REPOSITORY"), Number: n}, true
					}
				}
			}
		}
	}
	// Bitbucket Pipelines (pull-request pipelines set BITBUCKET_PR_ID).
	if id := os.Getenv("BITBUCKET_PR_ID"); id != "" {
		n, err := strconv.Atoi(id)
		ws, slug := os.Getenv("BITBUCKET_WORKSPACE"), os.Getenv("BITBUCKET_REPO_SLUG")
		if err == nil && ws != "" && slug != "" {
			return vcs.Ref{Platform: vcs.Bitbucket, Host: "bitbucket.org", Repo: ws + "/" + slug, Number: n}, true
		}
	}
	if iid := os.Getenv("CI_MERGE_REQUEST_IID"); iid != "" {
		n, err := strconv.Atoi(iid)
		if err == nil {
			return vcs.Ref{Platform: vcs.GitLab, Host: os.Getenv("CI_SERVER_HOST"), Repo: os.Getenv("CI_PROJECT_PATH"), Number: n}, true
		}
	}
	return vcs.Ref{}, false
}

// reorder lets flags follow positional args: "review URL --post".
func reorder(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			// Flags with separate values: anything not boolean and without "=".
			if !strings.Contains(a, "=") && !boolFlags[strings.TrimLeft(a, "-")] && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

var boolFlags = map[string]bool{"local": true, "post": true, "full": true, "auto": true, "score-labels": true, "commit-status": true,
	"approve": true, "diagram-only": true, "verbose": true, "builtin": true, "list": true, "h": true, "help": true}

func isTTY(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// approvalFrom turns the approval rule into what the runner applies: nil
// when approvals are off. A given --approve (flagSet) wins over enabled.
func approvalFrom(a config.Approve, flagSet, approve bool) (*app.Approval, error) {
	on := a.Enabled != nil && *a.Enabled
	if flagSet {
		on = approve
	}
	if !on {
		return nil, nil
	}
	block := a.Block
	if block == "" {
		block = "major"
	}
	sev, err := approvalBlock(block)
	if err != nil {
		return nil, err
	}
	out := &app.Approval{Block: sev, Withdraw: a.Withdraw == nil || *a.Withdraw}
	if a.MinScore != nil {
		if *a.MinScore < 0 || *a.MinScore > 100 {
			return nil, errors.New("review.approve.min_score: want 0 to 100")
		}
		out.MinScore = *a.MinScore
	}
	out.MinSecurity = config.DefaultMinSecurityScore
	if a.MinSecurityScore != nil {
		if *a.MinSecurityScore < 0 || *a.MinSecurityScore > 100 {
			return nil, errors.New("review.approve.min_security_score: want 0 to 100")
		}
		out.MinSecurity = *a.MinSecurityScore
	}
	return out, nil
}

// approvalBlock reads review.approve.block strictly: a typo must not approve
// more than intended.
func approvalBlock(v string) (review.Severity, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "none", "":
		return "", nil
	case "critical":
		return review.Critical, nil
	case "major":
		return review.Major, nil
	case "minor":
		return review.Minor, nil
	case "nitpick":
		return review.Nitpick, nil
	}
	return "", fmt.Errorf("review.approve.block %q: want critical, major, minor, nitpick or none", v)
}
