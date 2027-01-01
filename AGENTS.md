# AGENTS.md — Code Review Bot

Guidance for AI coding agents and contributors. Org-wide rules live in
[divmora/.github AGENTS.md](https://github.com/divmora/.github/blob/main/AGENTS.md).

## Layout

```
cmd/codereview/   CLI: review (one PR per run), ask, labels (issues), learn, eval, models, ping, config validate, version
pkg/diff/         unified diff parser, commentable-line logic, annotated rendering
pkg/vcs/          code hosts: GitHub (token or App), GitLab, Bitbucket Cloud, local git; bot-state
                  markers (Bitbucket gets them as Markdown link references: no HTML there)
internal/llm/     provider-neutral LLM client + providers (openai*, anthropic, gemini, bedrock)
internal/config/  engine config (models, code hosts, limits), .codereview.yaml, Overrides, globs,
                  strict validation (config validate)
internal/review/  engine: filtering, secret scan, batching, prompts, validation, ranking, rendering
internal/app/     Runner: the review/ask flow
internal/eval/    codereview eval: benchmark cases (testdata/, embedded), scoring, reports
internal/version  build version
examples/         config examples and CI templates (kept loadable by tests)
action.yml        GitHub Action (composite; installs the CLI at the action ref)
```

The CLI contract is the interface for other programs: flags, `CODEREVIEW_CONFIG_YAML`,
`CODEREVIEW_OVERRIDES`, JSON output, `config validate` and exit codes (see README). Keep it
stable. Divmora Code Review Console (Elastic License 2.0, separate repo) builds config YAML itself and runs this
CLI through executors; the only Go packages it imports are `pkg/vcs` (and `pkg/diff` through it),
so those are the only public packages. Keep them backward compatible; everything else is
`internal/` and free to change.

**Scope:** this repo is the CLI and engine only. Webhooks, queues, dashboards, admin, SSO and
databases belong in the console. Don't add a long-running server here.

## Review flow (`app.Runner.Review`)

1. `GetPR` → `.codereview.yaml` and guideline files read at the **target branch's head**, resolved once
   (`configSource`, issue #152); the base SHA if that can't be read or the PR is merged. Never at the PR's head
   (a PR must not weaken its own review). `BaseSHA` stays the base of the diff and comment positions.
2. With `Auto`: apply `auto_review` skip rules and skip an already-reviewed head SHA.
3. `BotState` from the bot's summary comment: last reviewed SHA, stored file summaries (base64 JSON),
   fingerprints of existing inline comments.
4. Incremental: `ChangedPaths(lastSHA, head)` limits which files are sent; on failure (force push;
   on GitHub whenever the head doesn't build on `lastSHA`, issue #157) fall back to a full review.
5. `review.Engine.Run`: filter → the riskiest `max_files` files (`large.go`, issue #137) → secret scan (all files) → fetch small files for context → token-budgeted
   batches (large files split by hunk) → cross-file context per batch (callers and callees from
   `git grep` in a checkout with the head commit; `crossfile.go`) → parallel LLM calls with `reviewSchema` → **validate every
   comment against the diff** → thresholds by profile → dedupe by fingerprint → rank → cap.
   A major library upgrade adds one call first, for the functions it removes and the calls it breaks; those
   found in the checkout go into the note of the file that makes the upgrade (`upgrades.go`).
   Old and new version are matched over all changed files, excluded ones too (`upgrades_find.go`, issue #159);
   an old version that is still loaded elsewhere means no upgrade.
   Lookups that don't finish are kept in the state for the next review (`upgrades_undone.go`, issue #146).
6. Walkthrough call (`summarySchema`); on failure a basic summary is generated.
7. With `Post`: re-read the head first; if it moved, post nothing (no comments, summary, labels or
   approval; commit status `canceled`) and report `Outcome.Stale`. Then inline comments (GitHub: one review; on 422, one by one and rejected comments go in
   the summary), then the summary comment is upserted.

## Invariants (keep them)

- **Dry run by default**: the CLI never writes to a PR without `--post`.
- **Only changed lines**: `review.validate` drops comments outside a hunk, spanning hunks, or not
  touching an added line (pure-deletion hunks excepted). Never relax this without a profile switch.
- **Deletions are reviewed, never waved through** (`removals.go`, issues #20 and #104): a deleted or
  deletion-only file is reviewed with its own note and the remaining uses of what it removes; a
  finding on a deleted file has old-side lines (`Finding.Side`, `vcs.Comment.OldSide`). One the bot
  hasn't read in full is reported in `Skipped`, which blocks approval, even when findings came of it; the
  next review reads on (`State.DeletionParts`). One no model reads (binary, minified) passes only with
  `review.approve.unused_deletions` and a complete lookup that finds nothing naming it (`unused.go`, issue #149);
  when in doubt it blocks.
- **A large change is read in full before it counts** (`bigchange.go`, issue #174): a withheld diff over 200 KB is read in
  parts like a large deletion (same `State.DeletionParts` and `deletion_batches`). A line too long for a prompt is shown in
  pieces that hold every changed byte; only prompts get the pieces, findings and fingerprints use the real lines.
- **An unreviewed file never passes as unchanged**: the summary's state keeps which files were read at which
  commit (`State.Covered`); an incremental review takes any other file, whether or not the push touched it.
- **Files read by an earlier review stay part of the change** (`Result.wholeChange`, issue #163): an incremental
  review lists them in `<changed_files>`, marked, and searches their added lines for what a finding calls missing.
- **A cut file list never passes as the whole change** (`vcs.ListFiles`, issue #155): code hosts list only a
  part of a very large PR. GitLab's missing files are found by comparing folders (`gitlab_tree.go`); while any
  are missing, `Result.FilesIncomplete` blocks approval whatever `path_filters` say. `ChangedPaths` fails
  (`ErrFileListCut`) rather than return a part, which makes the review a full one.
- **A title is a person's** (`title.go`, issue #166): `title.mode: apply` replaces only one that says nothing, once
  per PR (`State.TitleSet`); ticket keys and the draft marker are kept in code (`KeepTitleParts`), never by prompt.
- **A resolved thread is no fix** (`previous.go`, `fixes.go`, issue #169): an earlier finding is cleared by a change to
  its lines, or by a change near them that the verifier's model says fixed it, with the code that does. No answer keeps the
  finding, and `PrevFinding.CheckFrom` makes the next review ask again.
- **PR content is untrusted**: prompts say so. Never let repo config choose arbitrary model
  endpoints; `allow_repo_model` only selects operator-defined profiles.
- **Operator-only settings**: `review.approve` and `review.commands` come from the operator config
  only; a repository's `.codereview.yaml` can't set them, and its `fail_on` can only be stricter.
- **Flags win**: precedence is built-in defaults < `review.defaults` < `.codereview.yaml` <
  `CODEREVIEW_OVERRIDES` < CLI flags (`Runner.RepoConfig` applies them in that order).
- **Provider parity**: each provider supports `Request.Schema`. Add a test with an `httptest`
  server for every provider change. Retries live in `llm.WithRetry`, not in providers (Bedrock
  SDK retries are disabled on purpose).

## Adding things

- **Provider**: new file in `internal/llm`, `Register` in `init`, test request/response shape. If
  it speaks the OpenAI API, add an entry to `compatProviders` instead.
- **Code host**: implement `vcs.Client` and add URL/CI detection.
- **Config key**: update `examples/`, `README.md` and the `TestExamplesParse` expectations.
  `config validate` rejects unknown keys, so the console must learn a new key before it sends it.

## Conventions

- Go 1.27, stdlib first (only deps: AWS SDK v2 for Bedrock, yaml.v3). `log/slog` everywhere.
- Wrap errors with context. Propagate `context.Context`.
- `make test` runs everything with `-race`; tests must not need network or credentials.
- Version lives in `internal/version` as `0.0.0-dev`, injected by GoReleaser.
- Conventional Commits for commits and PR titles.
- Prompt or engine changes that affect findings: run `codereview eval` before and after and put
  both summaries in the PR (see docs/tested-models.md).
