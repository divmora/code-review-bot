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
family: the client starts with a forced tool call and, if the model rejects it, falls back to
the schema in the prompt for the rest of the run. `forced_tool` means it worked; `prompt` means
the model rejected it.

## Results

Generate rows with `codereview eval --format json` per model run, then
`codereview eval --from a.json --from b.json --format markdown` and paste them below. Use the
bundled benchmark with default settings (profile `balanced`, verification on, the model verifying
its own findings) so rows are comparable, and say otherwise in the model column.

| Model | Structured output | Recall | Precision | F1 | False positives on clean diffs | Tokens in/out per case | Median time per case | JSON failures | Partial runs | Cases × runs | Version | Date |
|---|---|---|---|---|---|---|---|---|---|---|---|---|

_No published runs yet._ The provider table in the [README](../README.md#switching-providers)
lists the structured-output mechanism each provider is configured with; a row here is what
confirms that it works for a model.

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
