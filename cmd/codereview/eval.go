package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/eval"
	"github.com/divmora/code-review-bot/internal/llm"
)

// listFlag is a repeatable flag; each value may also be comma-separated.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*l = append(*l, s)
		}
	}
	return nil
}

func cmdEval(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	var c common
	c.register(fs)
	var models, dirs, only, from listFlag
	fs.Var(&models, "models", "models to compare (profiles or provider:model, comma-separated or repeated); default the --model / config primary model")
	fs.Var(&dirs, "cases", "directory of your own eval cases (repeatable); see docs/tested-models.md for the format")
	fs.Var(&only, "case", "only run cases whose name contains this (repeatable)")
	fs.Var(&from, "from", "render saved JSON reports (from --format json) instead of running; repeatable, e.g. to build the tested-models table")
	builtin := fs.Bool("builtin", true, "include the bundled benchmark (--builtin=false with --cases runs only your cases)")
	list := fs.Bool("list", false, "list the cases and exit")
	runs := fs.Int("runs", 1, "runs per case (model output varies between runs)")
	profile := fs.String("profile", "", "review profile: chill, balanced, assertive (default review.defaults.profile)")
	verifyModel := fs.String("verify-model", "", "verification model for every model under test (default: review.verify_model, else each model verifies its own findings)")
	slack := fs.Int("line-slack", 3, "a finding within this many lines of a known issue still matches it")
	concurrency := fs.Int("concurrency", 4, "cases reviewed at once per model")
	format := fs.String("format", "text", "output: text, markdown (tested-models table), json (full report)")
	output := fs.String("output", "", "write the report to a file instead of stdout")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), `Usage: codereview eval [flags]

Runs the review pipeline (review, verification, filters; nothing is posted)
over a benchmark of diffs with known issues and reports recall, precision,
tokens, latency and structured-output failures per model.

`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(reorder(args))
	if fs.NArg() > 0 {
		return fmt.Errorf("eval takes no arguments, got %q", fs.Args())
	}
	switch *format {
	case "text", "markdown", "json":
	default:
		return fmt.Errorf("--format %q: want text, markdown or json", *format)
	}

	if len(from) > 0 {
		var reports []*eval.Report
		for _, p := range from {
			r, err := eval.ReadReport(p)
			if err != nil {
				return err
			}
			reports = append(reports, r)
		}
		return writeEval(*output, *format, reports...)
	}

	cfg, logger, err := c.setup()
	if err != nil {
		return err
	}
	var cases []*eval.Case
	if *builtin {
		cs, err := eval.Load(eval.Builtin(), "builtin")
		if err != nil {
			return err
		}
		cases = append(cases, cs...)
	}
	for _, d := range dirs {
		cs, err := eval.LoadDir(d)
		if err != nil {
			return fmt.Errorf("--cases %s: %w", d, err)
		}
		if len(cs) == 0 {
			return fmt.Errorf("--cases %s: no case.yaml found", d)
		}
		cases = append(cases, cs...)
	}
	cases = eval.Filter(cases, only)
	if len(cases) == 0 {
		return errors.New("no eval cases selected")
	}
	if *list {
		var b bytes.Buffer
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "CASE\tSOURCE\tLANGUAGE\tEXPECTED\tTITLE")
		for _, cs := range cases {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", cs.Name, cs.Src, cs.Language, len(cs.Expect), cs.Title)
		}
		_ = tw.Flush()
		return writeReport(*output, b.String())
	}

	if len(models) == 0 {
		// The primary model only: each model is measured on its own.
		ref := firstNonEmpty(c.model, cfg.Model)
		if ref == "" && len(cfg.Models) == 1 {
			for name := range cfg.Models {
				ref = name
			}
		}
		if ref == "" {
			_, err := cfg.ModelChain("")
			return err
		}
		models = listFlag{ref}
	}
	var verifier llm.Client
	if ref := firstNonEmpty(*verifyModel, cfg.Review.VerifyModel); ref != "" {
		m, err := cfg.ResolveModel(ref)
		if err != nil {
			return fmt.Errorf("verify model: %w", err)
		}
		if verifier, err = llm.New(m, logger); err != nil {
			return fmt.Errorf("verify model: %w", err)
		}
	}
	var under []eval.Model
	for _, ref := range models {
		// Each model is measured on its own: no fallbacks.
		m, err := cfg.ResolveModel(ref)
		if err != nil {
			return err
		}
		cl, err := llm.New(m, logger)
		if err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		under = append(under, eval.Model{Name: m.String(), Review: cl, Verify: verifier})
	}

	rc := cfg.Review.Defaults
	if *profile != "" {
		switch config.Profile(*profile) {
		case config.Chill, config.Balanced, config.Assertive:
			rc.Profile = config.Profile(*profile)
		default:
			return fmt.Errorf("--profile %q: want chill, balanced or assertive", *profile)
		}
	}
	logger.Info("eval", "models", len(under), "cases", len(cases), "runs", *runs)
	rep, err := eval.Run(ctx, under, cases, eval.Options{
		Limits: cfg.Review, Repo: rc, Runs: *runs, LineSlack: *slack,
		Concurrency: *concurrency, Logger: logger,
	})
	if err != nil {
		return err
	}
	return writeEval(*output, *format, rep)
}

func writeEval(output, format string, reports ...*eval.Report) error {
	var b bytes.Buffer
	var err error
	switch format {
	case "json":
		if len(reports) != 1 {
			return errors.New("--format json renders one report; use markdown to combine several")
		}
		err = eval.WriteJSON(&b, reports[0])
	case "markdown":
		err = eval.WriteMarkdown(&b, reports...)
	default:
		for i, r := range reports {
			if i > 0 {
				b.WriteString("\n")
			}
			if err = eval.WriteText(&b, r); err != nil {
				break
			}
		}
	}
	if err != nil {
		return err
	}
	if output == "" {
		_, err = os.Stdout.Write(b.Bytes())
		return err
	}
	return os.WriteFile(output, b.Bytes(), 0o644)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
