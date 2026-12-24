# Tested models

How well does the bot review with a given model? `codereview eval` answers that: it runs the
full review pipeline (review, verification pass, filters; nothing is posted) over a benchmark of
diffs with known bugs and clean diffs, and reports per model:

- **Recall**: known bugs found. A finding matches a known issue by file, line range (±3 lines by
  default, `--line-slack`) and category.
- **Precision**: matched findings / (matched findings + findings that match no known issue).
  Extra findings on an already-found bug and findings on issues marked *acceptable* count neither
  way.
- **False positives on clean diffs**: findings on diffs that have no bugs.
- **Cost and latency**: input/output tokens and wall time per case.
- **Structured output**: how JSON was requested (`json_schema`, `json_object`, `forced_tool` or
  `prompt`), JSON failures (responses without a usable JSON object) and partial or failed runs
  (review batches that errored).

For Bedrock, the structured-output column shows whether **forced tool use** works for the model
family (Claude starts with Bedrock's own JSON schema output, `json_schema`, instead): the client
starts with a forced tool call and, if the model rejects it, falls back to
the schema in the prompt for the rest of the run. `forced_tool` means it worked; `prompt` means
the model rejected it.

## Results

Generate rows with `codereview eval --format json` per model run, then
`codereview eval --from a.json --from b.json --format markdown` and paste them below. Use the
bundled benchmark with default settings (profile `balanced`, verification on, the model verifying
its own findings) so rows are comparable, and say otherwise in the model column.

| Model | Structured output | Recall | Precision | F1 | False positives on clean diffs | Tokens in/out per case | Median time per case | JSON failures | Partial runs | Cases × runs | Version | Date |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| `bedrock:in.moonshotai.kimi-k3.1` (`reasoning_effort: low`) | forced_tool | 98% (44/45) | 96% | 0.97 | 0 in 15 runs | 3.8k / 595 | 2.5s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |
| `bedrock:in.moonshotai.kimi-k3.1` (default reasoning) | forced_tool | 98% (44/45) | 92% | 0.95 | 2 in 15 runs | 3.9k / 2.1k | 5.8s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |
| `bedrock:qwen.qwen3-235b-a22b-2507-v1:0` | forced_tool | 91% (41/45) | 95% | 0.93 | 1 in 15 runs | 4.1k / 410 | 3.9s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |
| `bedrock:minimax.minimax-m2.5` | forced_tool | 80% (36/45) | 92% | 0.86 | 1 in 15 runs | 3.8k / 1.3k (1) | 15.2s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |
| `bedrock:qwen.qwen3-vl-235b-a22b` | forced_tool | 73% (33/45) | 87% | 0.80 | 0 in 15 runs | 3.7k / 303 | 6.4s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |
| `bedrock:deepseek.v3.2` | forced_tool | 73% (33/45) | 80% | 0.77 | 2 in 15 runs | 4.3k / 555 | 10.4s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |
| `bedrock:qwen.qwen3-coder-next` (2) | forced_tool | 76% (34/45) | 76% | 0.76 | 4 in 15 runs | 4.1k / 558 | 12.6s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |
| `bedrock:mistral.mistral-large-3-675b-instruct` | forced_tool | 96% (43/45) | 60% | 0.73 | 8 in 15 runs | 4.4k / 825 | 3.8s | 0 | 0 | 19 × 3 | 0.17.0 + #109 | 2026-12-22 |

Rows are sorted by F1. `0.17.0 + #109` is the code after 0.17.0 with pull request 109 merged.

1. 14 MiniMax calls reached the output limit and were retried with a higher one. The cut-off calls,
   about 115,000 output tokens over the 57 reviews, are not in the token count.
2. Run in us-east-1. All the others ran in ap-south-1 (Mumbai).

### Claude on Bedrock

Run on 2026-12-24 with the 24 cases bundled by then (18 known bugs, 7 clean diffs), once each. Another
set of cases and fewer runs than above, so don't compare the two tables closely.

| Model | Structured output | Recall | Precision | F1 | False positives on clean diffs | Tokens in/out per case | Median time per case | JSON failures | Partial runs | Cases × runs | Version | Date |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| `bedrock:in.anthropic.claude-sonnet-5-6` (`reasoning_effort: low`) | json_schema | 100% (18/18) | 95% | 0.97 | 0 in 7 runs | 7.3k / 745 | 5.1s | 0 | 0 | 24 × 1 | 0.24.0 + #135 | 2026-12-24 |
| `bedrock:in.anthropic.claude-haiku-5-5` (`reasoning_effort: low`) | json_schema | 100% (18/18) | 82% | 0.90 | 0 in 7 runs | 7.3k / 785 | 4.4s | 0 | 0 | 24 × 1 | 0.24.0 + #135 | 2026-12-24 |

At the Mumbai prices of that day ($2.20 / $11.00 and $0.11 / $0.55 per million input / output tokens)
a case cost about $0.015 with Sonnet 5.6 and $0.0008 with Haiku 5.5. Both need an AWS Marketplace
subscription.

### How to read these results

- **Small benchmark.** 14 cases with 15 known bugs and 5 clean diffs, three runs each. Treat a gap of
  one or two bugs as noise, and test on your own code before you choose a model.
- **Home advantage for Kimi K3.1.** It is one of the models we use while we work on the bot's prompts
  and benchmark cases, so its score may be a little flattering. None of the others was tuned for in
  this run.
- **Scoring is strict.** A known bug reported at another line or in another category counts as a miss
  and as a false positive. This happened to both Kimi rows, DeepSeek and Qwen3 Coder Next.
- **Some false positives have a point.** Both Kimi rows were marked down for an integer overflow in the
  pagination case that looks real but is not on the benchmark's list.
- **Which models are here.** In the first table, only Bedrock models that were active, needed no AWS Marketplace
  subscription and answered from our account. The newer GPT models were not tested.
  Nemotron Super 3 was tried, but every request timed out. gpt-oss-120b was not available to our
  account.

### Estimated cost

List prices for the region each model ran in, on 2026-12-22, in USD per million tokens.

| Model | Input / output price | Cost for all 57 reviews |
|---|---|---|
| Kimi K3.1, `reasoning_effort: low` | $4.40 / $22.00 | $1.11 |
| Kimi K3.1, default reasoning | $4.40 / $22.00 | $3.05 |
| MiniMax M2.5 | $0.36 / $1.44 | $0.35, with the cut-off calls |
| DeepSeek V3.2 | $0.74 / $2.22 | $0.25 |
| Mistral Large 3 | $0.59 / $1.76 | $0.23 |
| Qwen3 VL 235B | $0.62 / $3.13 | $0.18 |
| Qwen3 Coder Next | $0.50 / $1.20 | $0.16 |
| Qwen3 235B | $0.26 / $1.04 | $0.08 |

The benchmark's diffs are small, so real reviews cost more. Kimi K3.1 caches prompts by itself: cache
reads cost $0.22 and cache writes $5.50, and repeating each case three times gives it more cache reads
than a normal review gets. Without any cache reads its two rows would cost about $1.95 and $3.90.

## Running it

```bash
codereview eval                                   # the configured model on the bundled benchmark
codereview eval --models openai:<model>,bedrock:<model-id>,ollama:qwen2.5-coder:14b
codereview eval --models kimi --runs 3            # a profile from codereview.yaml; 3 runs per case
codereview eval --list                            # list the cases
codereview eval --case python/ --case go/map-race # only some cases
codereview eval --format json --output kimi.json  # full report, per-case details included
codereview eval --from kimi.json --from qwen.json --format markdown   # table rows from saved runs
```

Each model is measured on its own: fallbacks are not used. `--verify-model` (or
`review.verify_model`) sets one verification model for every model under test; without it each
model verifies its own findings. Other settings (`review.passes`, `review.verify`, batching)
come from the config, and the review profile from `review.defaults` or `--profile`.

The text report lists, per case, the known issues a model missed and every false positive, which
is what to read before and after a prompt change.

## Adding your own cases

Point `--cases` at a directory of cases from your own repositories (`--builtin=false` to run only
yours). A case is a directory, at any depth, with:

```
my-cases/
  billing/rounding/
    case.yaml        # required
    diff.patch       # required: unified diff, e.g. `git diff <base> <commit-that-added-the-bug>`
    files/           # optional: full post-change files, sent as context like in a real review
      src/billing/round.go
```

```yaml
# case.yaml
title: Round invoice totals            # the PR title the model sees
description: |                         # optional PR description
  Rounds totals to cents before tax.
commits:                               # optional: the PR's commit messages, oldest first
  - "fix: round totals to cents"
language: go                           # optional, for reports
expect:                                # bugs a good review must report; empty = clean diff
  - id: rounding-before-tax            # unique within the case
    path: src/billing/round.go         # as in the diff (new path)
    start_line: 42                     # new-side lines, at least one of them added by the diff
                                       # (old-side lines for a file the diff deletes)
    end_line: 44                       # optional
    categories: [bug, reliability]     # optional: allowed finding categories (any if empty)
    note: Rounds before applying tax, so totals drift by a cent.
acceptable:                            # optional: real but minor points; neither required nor
  - id: magic-number                   # counted as false positives
    path: src/billing/round.go
    start_line: 40
```

Categories are the engine's: `bug`, `security`, `performance`, `reliability`,
`maintainability`, `style`, `docs`, `tests`. The loader rejects unknown keys, issues on files
that are not in the diff and issues on lines the diff does not add (the bot only comments on
added lines). In a file the diff only removes lines from, an issue can be on any line the diff
shows; in a deleted file, give the old line numbers.

Use cases you can share with the model provider: the diff and files are sent to the model just
like in a review.

The bundled benchmark is in [`internal/eval/testdata`](../internal/eval/testdata), embedded in
the binary. Keep it small (every case costs tokens on every run) and the known issues
unambiguous.
