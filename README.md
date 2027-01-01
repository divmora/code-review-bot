# Code Review Bot

[![Latest Release](https://img.shields.io/github/v/release/divmora/code-review-bot?logo=github)](https://github.com/divmora/code-review-bot/releases)
[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![CI/CD](https://github.com/divmora/code-review-bot/actions/workflows/ci.yml/badge.svg)](https://github.com/divmora/code-review-bot/actions)
[![Go Version](https://img.shields.io/github/go-mod/go-version/divmora/code-review-bot)](go.mod)
[![Documentation](https://img.shields.io/badge/docs-GitHub%20Pages-blue.svg)](https://divmora.github.io/code-review-bot/)
[![Ask DeepWiki](https://deepwiki.com/badge.svg)](https://deepwiki.com/divmora/code-review-bot)
[![Security Policy](https://img.shields.io/badge/Security-Policy-green.svg)](SECURITY.md)

AI code review for **GitHub**, **GitLab** and **Bitbucket Cloud** that works with **any LLM provider**: OpenAI, Anthropic, Google Gemini, AWS Bedrock, Azure OpenAI, Ollama, OpenRouter, Groq, DeepSeek, Mistral, xAI, Together, LiteLLM or any OpenAI-compatible server. Switching provider is a one-line config change.

Each run reviews **one** pull/merge request, or your local changes:

- **CI/CD**: a GitHub Action, GitLab CI job or Bitbucket Pipelines step reviews every push to a PR. There's no server to host.
- **CLI**: review a PR/MR by URL, or your uncommitted changes before you push.

For webhook-driven reviews across many repositories, with a queue, chat commands (`@codereview ...`), SSO, a repository allowlist, history and dashboards, use **[Divmora Code Review Console](https://divmora.github.io/code-review-console/)**, which runs this CLI as its review engine through local, Docker or Kubernetes executors.

## What a review contains

- **Inline comments** on the changed lines, with severity (🔴 critical · 🟠 major · 🟡 minor · 🔵 nitpick), an explanation, and a **one-click committable suggestion** in GitHub or GitLab syntax.
- **A walkthrough comment**: summary, a *Changes* table grouping related files, estimated review effort, plus details on what was reviewed, skipped and filtered. It is edited in place on every run, not re-posted.
- **Labels** (optional, `labels.mode: suggest|apply` in `.codereview.yaml`, or `--labels`): picks the project's own labels for the change (type, area, bug kind) from those `labels.allow` matches, with a reason each, in a *Suggested labels* line of the walkthrough; `apply` also sets them. It never creates a label, keeps at most one per scope (`type::…`), never touches a label or scope a person set, and removes only labels it added itself that no longer fit. `labels.suggest_only` labels are shown but never set. `labels.deny` and `labels.require` are [rules kept in code](#label-rules). A re-run on the same commit keeps the same labels; Bitbucket (no PR labels) gets suggestions from the exact names in the patterns. The result JSON has `labels` (`suggested`, `applied`, `removed`, `skipped`) and `labels_usage`.
- **Issue labels**: `codereview labels <ISSUE_URL>` picks labels for a GitLab or GitHub issue with the same `labels` settings and rules, from the issue's title, description and current labels (no diff). It prints them; with `--post` it writes one comment listing them with a reason each (edited in place on a re-run) and, in `apply` mode, sets them. `.codereview.yaml` is read from the default branch. There is no model call when no project label matches `labels.allow`, when the issue already has a label in every scope the patterns cover, or when its text hasn't changed since the last run. A label the bot set and a person removed is never set again on that issue. `--labels suggest|apply` overrides `labels.mode` (off by default: nothing is picked). `--format json` gives `labels`, `labels_usage`, `model`, `posted`, and `skipped`/`skip_reason` or `covered` when nothing was picked. Bitbucket Cloud issues have no labels.
- **Label preview**: `codereview labels <PR_URL>` shows what the current `labels` settings would pick for a pull or merge request that was reviewed before, without a new review and without writing anything (`--post` is refused). It makes one model call (a second when a `labels.require` rule is broken) from the title, description, and the file summaries and open findings of the last review, so the next review can pick slightly differently. It doesn't keep the last review's labels, and labels people set still win. `--format json` gives the issue fields with `pr_url` instead of `issue_url`, and `preview: true`.
- **A flow diagram** (optional, `diagram: auto|always` in `.codereview.yaml`, or `--diagram`): a Mermaid sequence diagram of the flow the change adds or alters, in a collapsed *Changed flow* section of the walkthrough. Participants are files and symbols from the diff (or named externals; anything else is marked *inferred*), changed steps are highlighted and steps with findings point to them. The model returns the flow as data and the bot writes the Mermaid, so it always parses and can't carry links or markup. `auto` draws only when the change spans several layers; an incremental review keeps the diagram unless its files changed. `codereview review --diagram-only --post` draws it for the current head from the last review without reviewing again (the console's `@bot diagram`). Its tokens are reported as `diagram_usage`.
- **Incremental reviews**: after a new push only files changed since the last reviewed commit go to the model. Comments already on the PR are recognised and never posted twice.
- **Ask**: `codereview ask <PR_URL> "question"` answers questions about a PR using its diff.

## Guardrails

- **Only changed code**: every model comment is checked against the real diff. Comments on untouched lines, unknown files or ranges that span hunks are dropped before posting.
- **Built-in secret scanner**: a deterministic check for AWS, GitHub, GitLab, Slack, Stripe, Google, OpenAI and Anthropic keys, private keys and JWTs in added lines. It works even if the model call fails. Put `codereview:allow` on a line to silence an intentional match.
- **Noise control**: review profiles, confidence and severity thresholds, a per-PR comment budget (overflow goes into the summary), and automatic skipping of lockfiles, generated, vendored, minified and binary files.
- **Prompt-injection resistant**: PR content is passed to the model as untrusted data, and the repo's `.codereview.yaml` is read from the **target branch**, so a PR cannot rewrite its own review rules. What the bot posts can't act for it either: a line starting with `/` is escaped (`\/approve`), so GitLab runs no quick action as the bot (`/approve`, `/merge`, `/close`…), and `@mentions` in model-written text don't notify anyone. Code blocks are left as they are. The bot reads back only its own comments (its summary, the state in it, and its inline comments): a participant's comment that copies the bot's markers is ignored. That's the token's user on GitLab and with user tokens; with a GitHub App, the Actions token or a Bitbucket access token, which have no user, a bot account. Set **`CODEREVIEW_STATE_KEY`** (any long random secret, kept the same across runs) and the bot also signs the markers in what it posts, tied to the repository and PR: its signed comments still count after the token changes to another user (a new GitLab project access token is a new user), so it doesn't post its findings again or lose the score history. It reads an earlier user's summary and posts a new one. Nobody without the key can sign, and a signature is only valid on its own PR.
- **Resilient**: provider retries with backoff and `Retry-After`, ordered **fallback models**, large PRs split into token-budgeted batches reviewed in parallel, and partial results when one batch fails.

## Quick start (CLI)

```bash
go install github.com/divmora/code-review-bot/cmd/codereview@latest

# Pick any provider; the matching API key env var is read automatically.
export CODEREVIEW_MODEL=anthropic:claude-sonnet-5-5   ANTHROPIC_API_KEY=...
# export CODEREVIEW_MODEL=openai:<model>              OPENAI_API_KEY=...
# export CODEREVIEW_MODEL=gemini:<model>              GEMINI_API_KEY=...
# export CODEREVIEW_MODEL=bedrock:<model-id>          AWS_REGION=us-east-1 (+ any AWS credential source)
# export CODEREVIEW_MODEL=ollama:qwen2.5-coder:14b    (local, no key)

codereview config validate                       # check the config without calling a model
codereview ping                                  # check the model and credentials
codereview review --local                        # uncommitted changes
codereview review --local --base origin/main     # your branch vs main
codereview review https://github.com/org/repo/pull/123             # print only (dry run)
codereview review https://gitlab.com/group/proj/-/merge_requests/9 --post
codereview ask https://github.com/org/repo/pull/123 "Is the retry loop safe under cancellation?"
```

Nothing is written to a PR unless you pass `--post`.

Prebuilt binaries for Linux, macOS and Windows are on the [Releases](https://github.com/divmora/code-review-bot/releases) page. There's also a Docker image whose entrypoint is the `codereview` binary:

<!-- x-release-please-start-version -->
```bash
docker run --rm -e CODEREVIEW_MODEL -e ANTHROPIC_API_KEY -e GITHUB_TOKEN \
  ghcr.io/divmora/code-review-bot:0.29.0 review https://github.com/org/repo/pull/123

# local changes: mount the repository at /workspace
docker run --rm -v "$PWD:/workspace" -e CODEREVIEW_MODEL -e ANTHROPIC_API_KEY \
  ghcr.io/divmora/code-review-bot:0.29.0 review --local
```
<!-- x-release-please-end -->

## How it works

```
 PR diff + description + .codereview.yaml (from the target branch)
   │
   ├─ 1. pick up where the last run stopped (state is kept in the bot's own PR comment)
   ├─ 2. skip lockfiles, generated, vendored and binary files; scan added lines for secrets
   ├─ 3. build token-budgeted batches: small files whole, large ones as excerpts around changes
   ├─ 4. review the batches in parallel (structured output, retries, fallback models)
   ├─ 5. drop every comment that isn't on a line the PR changed
   ├─ 6. verification pass: remove false positives, turn uncertain findings into questions
   └─ 7. with --post: re-read the head (a newer push → post nothing), inline comments,
         walkthrough summary, scores, labels, commit status
```

The model only proposes findings; the deterministic checks in steps 2 and 5 decide what can be posted.

## Switching providers

Choose the model in order of precedence: `--model` flag, `CODEREVIEW_MODEL` env var, then `model:` in `codereview.yaml`. The value is a **profile name** from the config or a direct **`provider:model`** spec. Only the first colon separates the two, so `bedrock:anthropic.x-v1:0` and `ollama:qwen2.5-coder:14b` work.

```yaml
# codereview.yaml
model: bedrock            # change this line to switch provider
fallback: [openai, local] # tried in order if the active model fails

models:
  bedrock:  { provider: bedrock,   model: <model-or-inference-profile-id>, region: us-east-1 }
  openai:   { provider: openai,    model: <model>, api_key: "${OPENAI_API_KEY}" }
  claude:   { provider: anthropic, model: claude-sonnet-5-5 }
  gemini:   { provider: gemini,    model: <model> }
  local:    { provider: ollama,    model: "qwen2.5-coder:14b", timeout: 10m }
  gateway:  { provider: litellm,   model: <name>, base_url: "https://llm.internal/v1" }
```

| Provider | `provider:` | Credentials | Structured output via |
|---|---|---|---|
| OpenAI | `openai` | `OPENAI_API_KEY` | `response_format: json_schema` |
| Anthropic | `anthropic` | `ANTHROPIC_API_KEY` | forced tool use |
| Google Gemini | `gemini` | `GEMINI_API_KEY` / `GOOGLE_API_KEY` | `responseJsonSchema` |
| AWS Bedrock | `bedrock` | AWS default chain (env, SSO, IRSA, instance role), `region` | Converse JSON schema output (Claude), forced tool (Nova, Mistral Large, Kimi K3.1); schema prompt otherwise |
| Azure OpenAI | `azure` | `AZURE_OPENAI_API_KEY` + `base_url` | `json_schema` |
| Ollama | `ollama` | none (`OLLAMA_BASE_URL`) | `json_object` |
| OpenRouter, Groq, DeepSeek, Mistral, xAI, Together | `openrouter`, `groq`, `deepseek`, `mistral`, `xai`, `together` | `<NAME>_API_KEY` | `json_object` |
| LiteLLM proxy | `litellm` | `LITELLM_API_KEY`, `LITELLM_BASE_URL` | `json_object` |
| Anything OpenAI-compatible (vLLM, LM Studio, TGI, ...) | `openai-compatible` | `base_url`, optional key | schema prompt (set `structured_output` to upgrade) |

Every response is also parsed leniently (fenced or prose-wrapped JSON), so weaker models still work. `codereview models` prints the active chain; `codereview ping` tests every model in it.

**Which model reviews best?** `codereview eval --models <a>,<b>` runs the review pipeline (nothing is posted) over a bundled benchmark of diffs with known bugs and clean diffs, and reports recall, precision, false positives, tokens, latency and structured-output failures per model. Add cases from your own repositories with `--cases DIR`, and run it before and after a prompt or model change. Results and the case format are in [docs/tested-models.md](docs/tested-models.md).

**Adding a provider** means implementing `llm.Client` (`Name`, `Complete`) and calling `llm.Register("name", factory)`. See [`internal/llm`](internal/llm).

## Run in CI

**GitHub Actions**: see [`examples/github-workflow.yml`](examples/github-workflow.yml).

<!-- x-release-please-start-version -->
```yaml
- uses: divmora/code-review-bot@v0.29.0
  with:
    model: anthropic:claude-sonnet-5-5
    fail-on: critical          # optional gate
  env:
    ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
```
<!-- x-release-please-end -->

**GitLab CI**: see [`examples/gitlab-ci.yml`](examples/gitlab-ci.yml). The MR is detected from `CI_*` variables; set `GITLAB_TOKEN` (`api` scope) and your provider key as masked variables.

**Bitbucket Pipelines**: see [`examples/bitbucket-pipelines.yml`](examples/bitbucket-pipelines.yml). The PR is detected from `BITBUCKET_PR_ID`, `BITBUCKET_WORKSPACE` and `BITBUCKET_REPO_SLUG`.

`--auto` applies the repo's `auto_review` rules (drafts, title keywords, base branches). `--fail-on <severity>` (or `fail_on` in the config) exits with code 3 so you can gate merges. `--format sarif` produces output for code-scanning dashboards.

Tips for CI:
- **Keep it advisory.** The GitLab example sets `allow_failure: true` so a provider outage never blocks a pipeline. Add `--fail-on critical` only when you want the review to gate merges.
- **Drafts are skipped** with `--auto` unless `auto_review.drafts: true`. So are closed PRs and commits that were already reviewed.
- **Self-managed GitLab** is detected from `CI_SERVER_URL` (or `GITLAB_URL`). `GITLAB_TOKEN` is sent only to that host (or gitlab.com when neither is set), and `GITHUB_TOKEN` only to `GITHUB_API_URL` (`https://<host>/api/v3` for GitHub Enterprise Server; set inside GitHub Actions): a PR URL on any other host is refused rather than handed the token, and the code host clients refuse redirects to another host. If it uses a private CA, add the CA to the image or point `SSL_CERT_FILE` at it. As a last resort, set `skip_tls_verify` for that instance in `codereview.yaml`:

  ```yaml
  gitlab:
    - base_url: https://gitlab.internal.example.com
      token: ${GITLAB_TOKEN}
      skip_tls_verify: true   # only for self-signed certificates you can't install
  ```

## Use from another program

The CLI is designed to be driven by schedulers such as Divmora Code Review Console. Its flags, environment variables, JSON output and exit codes are the interface; the Go packages are not, apart from `pkg/vcs` and `pkg/diff`:

| Input | How |
|---|---|
| Which PR | the URL argument, or detected from GitHub Actions, GitLab CI or Bitbucket Pipelines variables |
| Engine config | `--config codereview.yaml`, or the YAML itself in `CODEREVIEW_CONFIG_YAML` (model profiles, limits; reference keys with `api_key_env`). Lookup order: `--config`, `$CODEREVIEW_CONFIG` (a path), `$CODEREVIEW_CONFIG_YAML`, then `./codereview.yaml`; a file in the working directory never replaces the env var. See [Configuration files and precedence](#configuration-files-and-precedence) |
| Checking input | `codereview config validate [--format json] [--labels-from URL]`: rejects unknown keys, unknown providers, unresolvable models and invalid `CODEREVIEW_OVERRIDES`, without calling a model. `warnings` lists settings that are valid but can't work as written. Exit `1` when invalid |
| Secrets | environment only: provider keys, `GITHUB_TOKEN`, `GITLAB_TOKEN` |
| Per-repo admin settings | `CODEREVIEW_OVERRIDES` JSON: `profile`, `max_comments`, `min_severity`, `model`, `auto_review`, `drafts`, `instructions`, `diagram`, `labels`, `title`, `auto_title_instructions`, `learnings`. They win over the repository's `.codereview.yaml`; CLI flags win over them |
| Output | `--format json`: the full result (findings, summary, usage, `model` and the review `profile`; each finding has its `body`, `suggestion`, the verifier's `verdict` and `verdict_reason`, and with `--post` the `url` of its inline comment), `config_source` (the `branch` and `sha` that `.codereview.yaml` was read from, with `fallback` saying why when that is the PR's base commit), plus `posted`, `rejected` and `pr_url`, and with `--approve` also `approval` and `approval_reason`; `"merged_during_review": true` (or `closed_during_review`) when the PR was merged or closed while it was reviewed (see [Merges during a review](#pushes-during-a-review)); `"stale": true` and `current_head_sha` when a newer commit was pushed during the review (see [Pushes during a review](#pushes-during-a-review)); `{"skipped": true, "skip_reason": ...}` when skipped |
| Logs | stderr |
| Exit code | `0` success, `1` error, `3` a finding met `--fail-on` (or the config's `fail_on`) |

The summary footer lists the `@bot` chat commands (`@bot review`, `@bot full review`, `@bot help`, `@bot <question>`) only with `review.commands: true` in the operator config. Set it when a webhook service such as the console answers them; the CLI runs once and can't. A repository's `.codereview.yaml` can't set it. Before 0.9 this was the `--commands` flag, which is removed.

## Label rules

Two label rules are enforced in code, for pull requests and issues alike, instead of depending on the model to follow `labels.instructions`:

```yaml
labels:
  mode: apply
  allow: ["type::*", "bug::*", "maintenance::*"]
  deny: ["type::ignore"]              # never suggested or set, wins over allow
  require:                            # labels that go together
    "type::bug": ["bug::*"]
    "type::maintenance": ["maintenance::*"]
```

- **`deny`** takes the same patterns as `allow`. A denied label is removed before the model sees the list.
- **`require`**: a label matching the key needs exactly one label matching each pattern with it, and such a companion is only used with its parent (no `bug::*` next to `type::feature`). Labels people already set count. Companions must be allowed too. When the model's answer breaks a rule it is asked once more, with the rule named (`asked_again` in the JSON). What still breaks it is left out, listed in the walkthrough or issue comment, and never half-applied: if one label of a pair can only be suggested, so is the other.
- In the result JSON each `labels.skipped` entry has the `label`, a `reason` for people and a `rule` for programs: `not_allowed`, `denied`, `scope_taken`, `set_by_person`, `companion_missing` (either half of a pair without the other), `over_limit` or `removed_by_person`.
- `codereview config validate` warns about rules that can't work, such as a `deny` that covers all of `allow`. With `--labels-from <PR or issue URL>` it reads that project's labels and `.codereview.yaml` and also warns when a `require` pattern matches no project label. Runs log the same warnings.

The model gets each label's description from the code host (its first 160 characters), so that is a good place for "when to use".

## Scores and verification

Every review rates the change from **1 to 100** on **Quality**, **Security** and **Maintainability**. The scores appear in the summary, the CLI output and the JSON result. They're tied to the findings that remain after verification (new, beyond `max_comments`, already commented on, or carried over from an earlier review): each score stays within the band its worst finding in that dimension allows.

| Worst finding in the dimension | Score range |
|---|---|
| none (or only nitpicks and questions) | 85–100 |
| minor | 55–88 |
| major | 30–70 |
| critical | 1–40 |

The summary says what every score below 80 rests on, for example `Security 62: 1 major (1 not posted inline, over max_comments)`, with the model's reason when it gave one. The JSON result has the same in `score_basis` (findings by severity and where they are, per score) and counts this review's new findings by severity in `severity_mix` (`critical`, `major`, `minor`, `nitpick`, `question`), so operators can spot a model that inflates severities. The reviewer and the verifier are both given examples of each severity and told to pick the lower one when unsure.

The walkthrough step gives the scores. A field the model gets wrong there (a string where a list belongs, say) is ignored and the rest kept. If the walkthrough fails or gives no scores, the review has **no scores** rather than guessed ones: the JSON result leaves `scores` out and says why in `scores_note`, labels are left as they are, and the previous review's scores are kept for the next one to anchor to.

A model answer cut off at its output limit (`max_tokens`; reasoning models and large batches hit it most) is not taken as a complete review. The call is sent again with twice the limit, up to the model's `max_tokens_cap` (default twice `max_tokens`); a review batch still cut off is split in two and each half reviewed again. The walkthrough uses the model's `max_tokens` instead of a fixed 4,096. The JSON result lists every model call with its `stop_reason` in `llm_calls`, and each cut-off answer, with what was done about it, in `truncated` (also shown in the summary's details), so you can tune `max_tokens` and `review.batch_tokens`.

Each entry in `llm_calls` also has `cache_read_tokens` and `cache_write_tokens` when the provider reports prompt-cache use, and the terminal report shows the tokens per step (review, verification, walkthrough, diagram, labels). On Bedrock, a model's `prompt_cache: system` puts a cache point after the system prompt and tool schema, so only that repeated prefix is written to the cache and the per-call diff is billed as plain input. The default, `auto`, does that for Amazon Nova and Anthropic Claude models only; `off` never does. Other Bedrock models reject cache points, and some (Kimi K3.1) cache the whole prompt on their own and bill it as cache writes, which this setting cannot change.

What a cache can reuse depends on how the prompts are laid out (`review.prompt_layout`). With `shared`, the review batches and the verification get the same system prompt and starts with the same PR header and diff text; the step's own instructions, inputs and JSON schema follow in a `<task>` block, and no structured-output tool is forced (a different tool per step changes the start of the prompt on some models). The first review batch runs alone and writes that prefix to the cache; the other calls read it back at the cache-read price. Verification runs once per review batch, on that batch's prefix. The walkthrough keeps its own small prompt (summaries and findings, no diff): reading a batch's prefix back would cost more than sending it (a Kimi K3.1 cache read is 4% of a cache write, so a 30,000-token prefix costs as much as a 1,200-token prompt). A cache point, where the model takes one, goes after the prefix. With `per_step` each step has its own system prompt and tool, as before. The default, `auto`, uses `shared` for models that cache prompts (Bedrock Kimi K3/K3.1 and Amazon Nova; Anthropic; OpenAI; DeepSeek; Gemini) and `per_step` for the rest, where repeating the diff would only add input; it also falls back to `per_step` for verification when the first call reports no cache use. A separate `verify_model` always verifies with the per-step layout. Claude on Bedrock also gets `per_step` with `auto`: it takes the JSON schema apart from the prompt and starts a new cache when the schema changes, so verification could not read the reviewer's prefix back, while the answers are held to the schema only when it is sent that way. `shared` still puts the schema in the prompt for it. The layout used is in the JSON result as `prompt_layout`. In one measured review on Kimi K3.1 (4 files, 362 changed lines, one batch) the shared layout cut the input cost by about 16%: verification read 29,000 tokens from the cache instead of writing 10,000. The review batch itself is still written to the cache in full; Kimi K3.1 caches every prompt and has no way to turn that off (issue #86).

Reasoning models spend most of their output on hidden reasoning that the review never sees. A model's `reasoning_effort` (`none`, `low`, `medium`, `high`, `xhigh` or `max`; empty keeps the provider default) asks for less of it: Claude on Bedrock gets it as `output_config.effort` (it has no `none` and gets `low` instead), other Bedrock models as `additionalModelRequestFields.reasoning_effort`, OpenAI-compatible providers as `reasoning_effort`, and Anthropic and Gemini ignore it. Kimi K3/K3.1 on Bedrock reason at `max` unless told otherwise; with `low`, the bundled eval kept the same recall and precision (12/12, 1.00) while output tokens fell from 25,451 to 7,104 and total cost by 56% (issue #86). `none` is not recommended for them: they then reason in the answer text and can hit `max_tokens`. For a more thorough verification, point `review.verify_model` at a profile with a higher effort. `request_fields` passes any other provider-specific fields (Bedrock `additionalModelRequestFields`, or the top level of an OpenAI-compatible request); it overrides `reasoning_effort` when both set it (for Claude, an `output_config` there does).

On Bedrock, `service_tier` picks the service tier of a model's calls: `default`, `priority`, `flex` (cheaper, but slower and without a promise on when it answers; raise `timeout` with it) or `reserved`. Not every model has every tier: AWS's model cards list them, and Claude Sonnet 5.6 and Haiku 5.5 had no Flex in December 2026, so setting it saves nothing there. A model that rejects the tier is called on the default tier, at its normal price, with a warning in the log.

A Bedrock model counts as Claude when its ID or ARN contains `anthropic.claude`. The ARN of an application inference profile doesn't say which model is behind it, so such a profile is treated like any other model: leave `reasoning_effort` empty for it and set `request_fields: {output_config: {effort: low}}` instead.

A model can refuse a request (Claude does for some security topics). Such an answer is never used, and the next model in `fallback` gets the request; a request refused by `verify_model` goes to the review model. Without a fallback that part of the review fails, with the refusal as the reason, so give Claude a fallback model. An answer in the wrong format is read when that takes no guessing (a list written as text), and otherwise the model is asked once more; the second call is in `llm_calls` with `(asked again)`.

With `--post --score-labels` the scores are also set as labels on the PR/MR, replacing earlier scores:
- GitLab: scoped labels, `Quality Score::85`;
- GitHub: `Quality Score: 85`.

Colours follow the score: green 80+, orange 50–79, red below 50.

The labels are removed when a new commit's changes couldn't be reviewed (all of them binary or too large for the code host's API, say, or every model call failed): the scores of an older commit don't fit it. They stay when a push only changes files that need no review. When the scores rest on a part of the change, the summary says so under them: `Based on 150 of 400 changed files; the others weren't reviewed.` The JSON result has `scores_outdated` when there are no scores for the first reason.

**Old problems don't lower the scores.** When a change only edits the lines of a problem in passing (renames a variable in an old raw query, say) and the removed lines show it was there before, the verifier marks the finding `preexisting`. It is still posted, with a note, and still blocks an approval like any other finding, but the caps and floors ignore it.

**Scores are anchored to the previous review** (`review.anchor_scores`, on by default), so they don't swing between runs when nothing material changed. Each review keeps the last scores, the commit they were given at and the findings then open, in its summary comment. The next review shows them to the model, which keeps each score unless the update changes it and says why when it does. Then, in code:
- a change of less than 5 points keeps the previous score;
- a score drops only when its dimension has an open finding;
- a score rises only when its dimension has fewer open findings than before (or none), or the model explains why and nothing in that dimension was dismissed or left unchecked;
- the caps and floors from the findings below still win.

**Only fixed findings, and ones a reply shows to be wrong, raise a score.** Each summary also keeps the open findings and a hash of the code each one points at. The next review sorts every earlier finding it doesn't report again:
- **fixed**: the code at it changed, its file is gone, or a change near it fixed it (see below);
- **dismissed**: its thread was resolved, but the code is unchanged and no fix near it was found. Resolving a thread without changing the code doesn't clear the finding;
- **still open**: it was reported again, or its code is unchanged and its thread is open. An incremental review doesn't look at files the push didn't touch.

Dismissed and still-open findings keep counting towards the scores and their caps, though they aren't posted again. The summary says `Earlier findings: 2 fixed, 1 dismissed, 0 still open.` and lists the dismissed ones. A score that rises gives the count, for example `Security 55 → 95 (1 finding(s) fixed)`. The JSON result has `previous_findings` with `fixed`, `dismissed` and `still_open`, and the fixed and dismissed findings. Resolved threads are known on GitLab only; on GitHub and Bitbucket an unfixed finding counts as still open. Moved or re-indented code still counts as unchanged. Deleting the copy a finding was on counts as a fix, even when the same code is left elsewhere in the file. Summaries written before this version have no findings kept, so their next review works as before.

**Fixes near the reported lines are checked.** A finding can be on the first line of a query while the fix is a few lines further down. When the reported lines are unchanged but the function around them, or the 20 lines on either side, changed since the last review, the next review asks the verifier's model whether that change fixed the problem (one extra call for all such findings, or two when it asks to see more code; at most 10 findings per review, the rest and any without an answer are checked by the next one). Only a clear yes that names the fixing code counts as fixed, for security findings too. The summary says what came of each and why, and the JSON result has `fix_checks`. It isn't done with `review.verify: false`, nor for `major` and `critical` findings with `review.verify_can_drop: minor`: those need a change to the reported lines, or a full review.

**Replies are checked against the code.** When people answered a comment whose finding is still open, the next review asks the verifier's model (one extra call per file with such a finding, or two when it asks to see more code; at most 10 findings) whether the code shows the reply is right. It sees the finding, the replies, the file, and where the repository has the names they use (this needs a checkout, see [Cross-file context](#cross-file-context)).
- **Right:** the finding is dropped. It no longer counts towards the scores or blocks an approval.
- **Wrong, no reason given** ("resolved", "will fix later"), **or not confirmed by the code:** the finding stays as it was. A reply alone is never enough.

A reply never clears a `major` or `critical` security finding, and `review.verify_can_drop: minor` keeps every major finding. The summary says what happened to each reply and why, and the JSON result has `reply_checks` and `previous_findings.answered`. A reply doesn't start a review: push, or ask for one with `@bot review` or the CLI. A scheduled or pipeline run (`--auto`) still skips a commit it has reviewed. With `review.verify: false`, replies aren't checked.

Reviewing the same commit again gives the same scores, unless a reply or a fix check cleared a finding. The summary shows what moved and why, for example `Since the last review: Quality 82 → 76 (new major finding in auth.go)`. `--full` scores from scratch, and so does `review.anchor_scores: false`. Summaries written before this version are anchored to the scores table they show.

### Verification pass

A second, skeptical **verification pass** (`review.verify`, on by default; one extra model call) checks every finding against the code and the PR description. A different model catches more of the reviewer's mistakes: set `review.verify_model` or pass `--verify-model`. The verifier classifies each finding as confirmed, false positive, **speculative** (only a problem if the code changed later, e.g. "injection" through a constant) or a question for the author. By default (`review.verify_can_drop: confident`) it removes minor findings it disputes, and major or critical ones that are speculative or that it is at least 80% sure are false; other disputed findings are posted as questions with its reason. `minor` keeps every disputed major finding as a question; `all` drops anything disputed. Every removal is listed in the summary. When the verifier answers for only some of the findings, it is asked once more for the rest; any still without an answer are posted as the reviewer wrote them, and the summary says how many. The verifier doesn't add findings of its own unless `review.verify_can_add: true`: its additions would go unverified, and in testing one was a false "command injection". The pass:
- it removes false positives;
- it turns findings that depend on data or configuration into **❓ questions** for the author;
- with `verify_can_add`, it may add a clearly missed major issue, which still has to pass the same diff validation.

The summary reports what the pass changed.

Models vary from run to run. `review.passes: 2` (or 3) reviews each batch independently that many times and keeps the union of the findings, merged and then verified, at the cost of one more reviewer call per batch per pass. With the shared prompt layout the passes of a batch run one after the other, so a model that caches prompts reads the batch back instead of paying for it again. Findings already posted by an earlier run go through verification again too, so a speculative one cannot keep lowering the scores. Scores follow the remaining findings: a dimension stays within the band of its worst remaining issue (see above), so questions and findings the verifier removed never pull a score down. The reviewer is told to ask (not accuse) when a change loosens a check, saying what now passes that used to fail, and to back every security finding with input an attacker controls in the current code.

## Approving pull requests

With `--post --approve` the bot approves the PR/MR when the review passes its rule, as the token's user (or the GitHub App). The rule is set in the operator config:

```yaml
review:
  approve:
    enabled: true     # approve on every posting run; --approve=false turns it off for one run
    block: major
    min_score: 0
    min_security_score: 50
    withdraw: true
```

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `false` | Approve without passing `--approve`. Either way, approval needs `--post`. |
| `block` | `major` | A finding at or above this severity blocks approval: `critical`, `major`, `minor`, `nitpick`, or `none` to approve whatever the review found. New findings, ones beyond `max_comments` and ones still present from an earlier review all count, also when a later push leaves their code alone (resolving the thread doesn't clear one; fixing the code or a review with `--full` that no longer reports it does); questions never do. |
| `min_score` | `0` | Also need every score at least this high (1 to 100); `0` ignores the scores. |
| `min_security_score` | `50` | Also need the Security score at least this high, even when no finding blocks (`block: none` included); `0` turns it off. With no score check at all, `codereview config validate` warns. |
| `unused_deletions` | `false` | Count a deleted image, minified, generated or vendored file as checked when nothing left in the repository names it, see [Deleted files nobody reads](#deleted-files-nobody-reads). |
| `withdraw` | `true` | When a later review doesn't pass, withdraw the bot's earlier approval. `false` leaves it, and the code host's own rules (for example "reset approvals on push") decide. |

`--approve` with no `review.approve` uses these defaults. Divmora Code Review Console writes each repository's rule into the config file it gives the job. `review.approve` is read from the operator config only. An `approve:` key in a repository's `.codereview.yaml` is ignored, with a warning in the log, so whoever controls the bot's token also controls what it approves.

> **Upgrading from 0.8 or earlier:** `--approve-block`, `--approve-min-score` and `--approve-withdraw` were removed. Move their values to `review.approve.block`, `min_score` and `withdraw`.

A review that can't decide (part of it failed, files were left out, or nothing was reviewed) of a **new commit** withdraws the bot's earlier approval too, so an approval never carries over to code that wasn't fully reviewed; with `withdraw: false` it is left as it is. A re-review of the same commit that can't decide leaves an approval of that commit in place. A blocking finding withdraws it either way. **Files the review skipped count as unreviewed** and keep the bot from approving: files over `max_files` until a later review gets to them, files the code host left out of its list ([Large pull requests](#large-pull-requests)), binary files, diffs too large for the code host's API (on GitLab the bot then compares the file's content at the two commits itself, so a small change to a very large file is reviewed, and a [very large change](#very-large-changes-to-one-file) in parts; it is skipped, with the reason, when the change is over 2 MB or the file over 20 MB), large changes and deletions until all of them was read, and deleted files nobody can read (both below), files with a generated-code header and the default ignores (lockfiles, `*_generated.go`, `*.pb.go`, `*.min.js`, vendored code…). The PR's author controls those files, so a change could hide there. The approval reason lists them (`2 changed file(s) weren't reviewed: …`). Files the base branch's own `path_filters` exclude (deleted and binary ones too), and pure renames, don't count; exclude what you accept unreviewed there, for example `path_filters: ["!**/package-lock.json"]`. The walkthrough lists the skipped files by reason and folder, with the `path_filters` entries that fit. The JSON result says what happened in `approval`: `approved`, `already_approved`, `withdrawn`, `not_approved`, `unchanged`, `failed` (the code host refused; the review is still posted) `stale` (a newer commit was pushed during the review, so its own review decides) or `not_needed` (the PR is merged or closed, so there is nothing to approve), with `approval_reason`.

**The walkthrough says why a review didn't approve**: "Not approved by this review", with the finding count, the score or the files that weren't reviewed. (An approval the code host refuses comes after the walkthrough, so that one is only in the logs and the JSON result.)

**Deleted files and deletion-only changes are reviewed too**, so removing dead code can be approved. The bot looks for what the removal breaks or weakens: code that still uses what was removed (looked up by name, which needs a checkout, see [Cross-file context](#cross-file-context)), and removed authentication, authorisation, validation, tests, migrations or settings. A security finding at major or above on a removal always stays a finding, never a question, so it blocks until a person decides. Findings on a deleted file are posted on its removed lines, and have `"side": "old"` in the JSON result. Deleted files share `max_files` with the rest of the PR (which goes first) and a budget of `review.deletion_batches` (3) batches of `batch_tokens` each. A deleted file that doesn't fit is read in parts: each review reads on where the last one stopped, on the next push or on `@bot review` for the same commit. Findings in it count at once, but it stays unreviewed for approval until all of it was read: `old/big.js (deletion too large to review in full; 15000 of 20000 lines read, the next review continues)`. Raise `deletion_batches` to need fewer reviews for a PR that removes a lot of code. A deleted file whose content the diff doesn't show (an empty file looks the same) stays unreviewed.

#### Deleted files nobody reads

Deleted images and other binaries, minified, generated and vendored files (the default ignores) are not sent to the model, so by default they block approval like any unreviewed file, and a PR that removes an old front-end library can't be approved. With `review.approve.unused_deletions: true` the bot looks up what still names each one in the PR's head commit, in every text file (built and vendored ones too):

- its file name, whatever the folder and case, unless the path clearly means another file with that name;
- a script, stylesheet or package by the name it is imported by (`require('../dist/util')`);
- its folder, when the whole folder is gone, or where a file name in it is put together (`'flags/' + code`);
- the functions and types that deleted generated or vendored code defined, unless they are still defined elsewhere.

With no mention left, the file counts as checked: `deleted, and nothing left in the repository names it`. When something still names it, the reason says where (`binary; deleted, but still named in public/app.css:12`), and it blocks approval. So does a lookup that fails, takes over a minute or has no checkout of the head commit (the same one as [Cross-file context](#cross-file-context), which has to be on). Mentions in comments and documentation count too.

It is off by default because a lookup by name has limits: it misses a name put together in a way it doesn't recognise, one stored in a database, an image named without its extension (`R.drawable.logo`), and uses in another repository. Lockfiles always block, and so do source files that the diff shows as binary, and added, changed or renamed files of all these kinds.

On each code host:
- **GitLab:** approves as the token's user and unapproves the same way. The user must be allowed to approve (and can't approve a merge request it authored).
- **GitHub:** an approving review on the current commit, marked so the bot finds it again; withdrawing dismisses it. Dismissing needs write access, and branch protection can limit who may dismiss reviews.
- **Bitbucket:** approves as the token's account.

## Bitbucket Cloud

Review `https://bitbucket.org/<workspace>/<repo>/pull-requests/<id>` like any other PR. Two kinds of credential work:
- a **repository, project or workspace access token** in `BITBUCKET_TOKEN`, with Pull requests: Write and Repositories: Read;
- an **Atlassian API token** in `BITBUCKET_API_TOKEN`, with your account email in `BITBUCKET_EMAIL`. (Atlassian is retiring app passwords.)

The differences from GitHub and GitLab:
- Bitbucket has no PR labels, so `--score-labels` is skipped. The scores still appear in the summary and in the build status.
- There are no comment reactions.
- Suggestions are shown as a "Suggested change" code block, since there's no one-click apply.
- `--commit-status` sets a Bitbucket **build status** (`codereview`).
- Bitbucket's Markdown has no HTML, so the bot's hidden markers are written as invisible link references and collapsible sections as bold headings.

Bitbucket Data Center (self-hosted) uses a different API and isn't supported yet.

## Large pull requests

A review takes at most `review.max_files` files (150). When a PR has more reviewable files than that:

- **The riskiest files go first**: dependency manifests and major library upgrades, then authentication, payments, controllers and routes, raw SQL, migrations, configuration and other code; tests, docs and styles come last. The bot goes by the path and the changed lines, without a model call.
- **The rest is listed as not reviewed** (`over max_files, not reviewed yet`) and keeps the bot from approving.
- **The next review continues with the rest**: after a push (the pushed files first), or when you ask again on the same commit with `@bot review` or the CLI. A run with `--auto` still skips a commit it has reviewed. `--full` (`@bot full review`) starts over with the riskiest files, and so does every new push with `auto_review.incremental: false` or after a force-push.
- **The secret scan and the major-upgrade check always cover every reviewable file**, whatever the limit.
- **The same edit in many files costs little.** When a file's edits are all ones that at least 5 files make (`data-toggle` to `data-bs-toggle`, a renamed import), one file per kind of change is sent in full and the others as changed lines only. They are listed in `changed_lines_only` in the JSON result.

The summary says how much has been reviewed over all runs and at which commit, for example `Coverage: 270 of 400 changed files reviewed (120 at a2ebf75e, 150 at 91c0de44)`; the JSON result has it in `coverage` (`files`, `reviewed`, `over_limit`, `commits`). Files of a batch that failed don't count and are taken up by the next review too.

### Very large changes to one file

GitLab withholds the diff of a file over its limit (200 KB by default). The bot computes such a diff itself, and reviews it in parts when it is over 200 KB:

- **Each review reads up to `review.deletion_batches`** (3) batches of `batch_tokens` of these changes together, apart from what deleted files get. The next review goes on from there, after a push that leaves the file alone or on the same commit with `@bot review`. A push that changes the file starts it over, and so does `--full`.
- **Findings count at once, but the file stays unreviewed for approval until all of it was read.** The summary says how far that is: `app/Big.php (change too large for one review; read up to line 8571, 8571 of 20000 lines of the diff, the next review continues)`.
- **With `auto_review.incremental: false` no review goes on where the last one stopped.** Raise `deletion_batches` until one review takes the whole change.
- A change over 2 MB is skipped.

**Very long lines** (over about 60 KB with the default `batch_tokens`, whatever the code host) are shown to the model in pieces. Of a line that replaces another it sees the parts that differ and some text around them, and of any other changed line all of it. The file counts as reviewed; the summary names the lines whose unchanged text was left out, `long_lines` in the JSON result. Findings on lines over 4000 bytes carry no suggested change.

### When the code host doesn't list every file

Code hosts cut the list of changed files of a very large PR short. The bot checks for that, because a file that isn't listed would be neither reviewed nor reported as skipped:

| Code host | Cut at | What the bot does |
| --- | --- | --- |
| GitLab | the instance's diff limits for files, lines and size (the file count then ends in `+`, like `525+`) | Finds the missing files by comparing the folders of the two commits, and computes their diffs from their content. The token needs to read the repository. |
| GitHub | 3000 files | Reviews the listed files. |
| Bitbucket Cloud | not documented | Compares the diff with the list of changed files (`diffstat`). A file without a diff counts as skipped. |

If files are still missing, the bot **doesn't approve**, whatever `path_filters` exclude, and withdraws its approval of an earlier commit (unless `withdraw: false`). The walkthrough says that the list is incomplete, and the coverage says "at least", for example `69 of at least 525 changed files reviewed`. The JSON result has the reason in `files_incomplete`, and `coverage.incomplete` is `true`. Split the PR up to get past it.

The comparison between two pushes has limits too (300 files on GitHub). When it is cut short, the bot reviews the whole PR again instead of only the new changes; on GitLab it compares the folders first.

## New commits and repeat runs

The bot keeps its state **on the PR itself**, so a fresh CI job needs no database:

- **The summary comment records the reviewed commit,** visibly ("Commit: `a2ebf75e`") and in a hidden marker (`<!-- codereview:reviewed_sha=... -->`), together with the per-file summaries.
- **On a new push** only files changed since that commit are reviewed; a force-push falls back to a full review. With `--auto`, a commit that was already reviewed is skipped.
- **A PR with more reviewable files than `review.max_files`** (150) is reviewed in parts, see [Large pull requests](#large-pull-requests).
- **Closed or merged PRs are not reviewed with `--auto`** (a pipeline can run after the MR was closed). Run without `--auto` to review one anyway.
- **When nothing was reviewed** (too many files, or no new reviewable changes), the summary comment says why and the PR description is left alone.
- **Findings already on the PR are never posted twice,** even when the model words them differently on a later run. The bot matches each new finding against its existing comments by file, nearby line and topic, not just an exact fingerprint. Repeats still count towards the scores, so a re-run doesn't inflate them. Two phrasings of the same problem within one run are merged. The summary comment, the description block and the score labels are all edited in place.
- **With `--commit-status`,** each reviewed commit also gets a `codereview` status in the MR/PR commit list and checks: *running* during the review, then *success* ("Reviewed: 2 comments · Quality 60 · Security 100 · Maintainability 72") or *failed*. GitHub Actions needs `statuses: write` for this.
- <a id="pushes-during-a-review"></a>**Pushes during a review:** with `--post`, the bot reads the PR's head again just before posting. If a newer commit landed while the model ran, it posts nothing (no comments, summary, description, labels or approval), since the review is of an outdated commit and the new commit gets its own review. Its commit status becomes *canceled* (*error* on GitHub, *stopped* on Bitbucket), and the JSON result still has the findings with `"stale": true`, `head_sha` (the reviewed commit) and `current_head_sha`. If the push lands after the comments are posted but before approving, the approval is left alone (`approval: "stale"`). The same reads catch a PR that was **merged or closed** during the review: the findings and summary are still posted (they are about code that is now in the target branch, and the summary says it was merged before the review finished), but the bot doesn't approve or withdraw anything (`approval: "not_needed"`, `"merged_during_review": true` or `"closed_during_review": true`). If it is merged between that check and the approval call (GitLab then answers `401 Unauthorized`), the bot reads the PR once more and reports `not_needed` instead of `failed`.

Commit messages are never changed: changing one rewrites history (a new SHA and a force-push).

## PR description and title

The bot uses the same conventions and `.codereview.yaml` keys as CodeRabbit, and it never rewrites the author's text:

| Key | Default | Effect (with `--post`) |
|---|---|---|
| `high_level_summary` | `true` | Appends a "Summary by codereview" block (release-notes style highlights) to the PR description and replaces it on later runs. |
| `high_level_summary_placeholder` | `@codereview summary` | Put it in the description to choose where the block goes; it works even when `high_level_summary` is false. |
| `high_level_summary_instructions` | | How to write the summary. |
| `auto_title_placeholder` | `@codereview` | Put it in the PR title to have it replaced with a generated Conventional Commits title, in every `title.mode` and on every branch. |
| `auto_title_instructions` | | How to write the title. |
| `title.mode` | `suggest` | `suggest` shows a better title when the current one is inaccurate, `apply` also [replaces titles that say nothing](#automatic-titles), `off` does neither. |
| `title.base_branches` | all | Suggest and apply only on PRs into matching branches (globs); `!staging` excludes one. |
| `title.ticket_pattern` | `[A-Z][A-Z0-9]+-\d+` | Regular expression for the ticket keys a new title keeps; `none` keeps none. Add `(?i)` for lower-case keys. |
| `title.ticket_from_branch` | `false` | Take the key from the source branch when the title has none. |

The bot's name in these placeholders and in the summary's command hints is `bot_name` from `codereview.yaml`. When it is not set, the bot uses the user its token belongs to (for example `@gitlab-bot`), so the code host autocompletes and notifies the real account. It falls back to `@codereview` when the token has no user (GitHub App installation tokens, Bitbucket repository access tokens): set `bot_name` there, for a GitHub App to its slug. Placeholders follow the name, e.g. `@gitlab-bot summary`.

When the title or description doesn't match the code, the summary comment shows a **📝 Description check** with what's wrong or missing, plus a suggested title. The PR is read again just before editing, so edits made during the review are kept.

### Automatic titles

A generated title, suggested or set, always keeps the current title's ticket keys and its draft marker (`Draft:`, `[Draft]`, `WIP:`). The code does this, not the model, so replacing the title of a GitLab draft doesn't mark it as ready. Keys at the start stay there as written (`ABC-123: …`); others go to the end (`… (ABC-123)`). Names of standards such as `SHA-256` are not taken for keys with the default pattern.

```yaml
title:
  mode: apply
  base_branches: ["!staging"]   # a PR into staging carries other people's changes too
  ticket_from_branch: true
```

With `--post`, `apply` replaces a title only when it says nothing about the change:

- only empty words, numbers and ticket keys (`changes`, `Fix bug #12`, `ABC-123`);
- the source branch's name (`fix_login`). Written as words (`Fix login`) it can be a fine title, so then the model must also find it inaccurate. It also stays when the branch may hold a key that the pattern doesn't match.

Any other title stays, also an inaccurate one: the summary then has the suggestion. The bot sets a title in this way **at most once per PR**, so it never overwrites what a person writes after that, and it leaves a title that was changed during the review. It also skips a title that would add or remove one of `auto_review.ignore_title_keywords`. The summary says what the title was, and the JSON result has it in `title_change` (`from`, `to`, `placeholder`).

## Repository guidelines (`AGENTS.md`)

The reviewer reads your project's guideline files **from the target branch** ([its current head](#which-commit-the-repository-config-is-read-from)) and checks changes against them, naming the rule a comment relies on:

- `AGENTS.md`, `CLAUDE.md`, `.github/copilot-instructions.md` and `.cursorrules` at the repository root;
- nested `AGENTS.md` files in the changed files' folders. Each applies only to files below it, nearest folder first.

They're size-capped (about 6k tokens), and reading them from the target branch means a PR can't rewrite the rules it's reviewed against. Configure or disable them in `.codereview.yaml` under `guidelines:`.

## Team learnings

Learnings are decisions your team made in earlier reviews ("account numbers are compared without leading zeros on purpose"). The reviewer follows them and the verifier treats a finding that contradicts one as a false positive. Put them in `.codereview.yaml` (target branch):

```yaml
learnings:
  - text: Account numbers are compared without leading zeros on purpose.
  - text: Controllers under Legacy are frozen; do not suggest refactors.
    path: "api/app/Http/Controllers/Legacy/**"
```

or pass them in `CODEREVIEW_OVERRIDES` (`"learnings": [{"text": "...", "path": "..."}]`, at most 100, 600 characters each), which is how Divmora Code Review Console shares learnings across a group's repositories. `codereview learn` turns a human reply to a review comment into a learning: it reads `{"repo","path","finding","reply","author","existing"}` as JSON on stdin and prints `{"learning": true|false, "text", "path", "this_change", "reason"}`. `this_change` is true for a rule that only holds for this pull request ("that code comes from another ticket"), so the caller can drop it once that is merged.

## Context for large files

Files up to `review.full_file_max_lines` (800) are sent whole (a new file once, as its diff). Larger files are sent as numbered excerpts of `review.context_lines` (60) lines around each change, so the model sees nearby definitions instead of a bare hunk.

## Commit messages

The reviewer and the verifier also read the messages of the PR's commits, so a change that a commit already explains isn't reported or asked about. Merge commits are left out, up to 40 messages are shown (newest kept, long ones cut), and lines that look like credentials are hidden. A message settles only what the author meant: a bug or security hole is reported whatever a message says about it. If the messages can't be read, the review runs without them. `review --local --base` has always used them, as the description.

## Cross-file context

Many bugs live in files the PR doesn't touch: a changed signature or return value whose callers weren't updated, or a call into code whose contract the change gets wrong. So the reviewer and the verifier also get related code from other files, within the token budget:

- **callers**: call sites (with their surrounding function) of the functions, methods and types the change defines or edits, up to `review.cross_file.max_call_sites` (3) each, from different files first and non-test code first;
- **removed definitions**: for a function, method or type the change removes, in any changed file, what in the new version still uses it, or that no use is left. So a caller that was missed is named, and a method removed together with all its callers isn't reported as undefined. Moved and edited definitions don't count as removed. When the search could not cover everything, the bot is told so and draws nothing from it;
- **definitions**: the functions the added lines call that the prompt doesn't show, with their doc comment and body: in other files, in changed files of another batch, or in the part of a large file that is left out;
- **constants**: the definitions of the constants and enum cases that added lines use (`Role::EDITOR`, `Status.ACTIVE`): the value or the whole list, its comment, and the lines of the same file that give it a label. The verification pass also gets those a finding names, so a finding that misreads a constant is dropped. When it depends on one that can't be shown, it is asked as a question;
- **leftovers**: when the change replaces a call or a text (a retired function, a label), up to 4 of the places that still use the old one. If they need the same change, the bot reports it on the changed line.

Symbols are found with patterns for Go, Python, JavaScript/TypeScript, Java, Kotlin, C#, Rust, Ruby and PHP and looked up with `git grep`, so this needs a git checkout that has the PR's head commit: `review --local` uses the repository, and other reviews use the working directory when it has that commit (or else the base commit, leaving out files the PR changes). GitLab CI and Bitbucket Pipelines jobs run in such a checkout. The GitHub Action installs the CLI without a checkout; to get cross-file context there, add `actions/checkout` with `ref: ${{ github.event.pull_request.head.sha }}` before it, and give the action its config through `config:` or `CODEREVIEW_CONFIG_YAML`, never a `codereview.yaml` in the checkout. Without a checkout the review runs as before, and the JSON result's `cross_file.note` says why.

Names too generic to tell their uses apart (more than 200 matches, more than two definitions, or common names such as `Get` and `String`) are skipped, and so are paths excluded by `path_filters` or ignored by default (vendored, generated). Lines that look like credentials are hidden. Up to `max_symbols` (16) symbols are looked up per review, and each prompt gets at most `max_tokens` (6000) of related code, never taking a batch past `batch_tokens`. The JSON result's `cross_file` reports where symbols were looked up and how many call sites and definitions were found. Turn it off with `review.cross_file.enabled: false`.

### Major library upgrades

A PR that moves a library to a new major version breaks code it doesn't touch: whatever still calls a function the new version removed, or calls one in a way it no longer accepts. When a dependency's major version goes up, the bot asks the model which functions that removes and which calls it breaks (changed arguments or results, each with a search pattern), looks each one up in the whole repository, and gives the reviewer and the verifier the places it found. A real use becomes one finding on the line that makes the upgrade: major, or minor when a compatibility layer such as jQuery Migrate is always loaded with it. A layer behind a flag that is off by default doesn't lower the severity; the bot looks up where the layer is loaded and what sets the flag.

- **Where upgrades are seen:** `package.json`, `composer.json`, `bower.json` (also a vendored library's own manifest under `bower_components/`), `requirements*.txt`, `constraints.txt`, `pyproject.toml`, `Pipfile`, `Gemfile`, `*.gemspec`, and script or style URLs with a version (`jquery/3.7.1/jquery.min.js`, `bootstrap@5.3.0`). Vendored copies count too: the banner at the top of a script or style file that has the library's name (`/*! jQuery v3.7.1`) and a version in its path (`jquery-3.7.1.min.js`). Files that `path_filters` or the default ignores leave out are read for versions only, except lockfiles and `node_modules/`.
- **Old and new version in different files:** they are matched over the whole PR, so deleting `bower_components/jquery` 2.1.4 and adding `"jquery": "3.7.1"` to `package.json` is an upgrade. When the diff doesn't show the old version, the bot looks for an older copy at the base commit, if the checkout has it. When there is none either, the libraries on the built-in list below are still checked, with the old version `unknown`, and reported only when something they removed is in use.
- **Several versions side by side:** a PR that adds a new version next to an old one that stays is no upgrade. The old version has to be deleted, or no longer be loaded by a script tag or a manifest. If the PR removes it in one place and another still loads it, the "Major upgrade" line says so and nothing is looked up.
- **Where the finding goes:** on the manifest if the PR changes it there, else on the line that loads the new version. If only vendored files change, it goes on the version line of the new copy, which is otherwise still not reviewed.
- **What it costs:** one extra model call, only for such a PR, and nothing otherwise. Up to 5 libraries are looked up, with 25 removed names and 15 changed calls from the model each.
- **How long it takes:** the names of a library are looked up with one or a few searches of the repository, for at most 30 seconds per library. Lookups that don't fit, or that fail, are counted in the "Major upgrade" line with the reason (`24 of 25 lookups not done: time limit, left for the next review`; `not_done` in the JSON result). The next incremental review does only those, and reviews the file that makes the upgrade again when it finds a use.
- **What it needs:** the same checkout as the rest of cross-file context; `review.cross_file.enabled: false` turns both off.
- **Its limits:** the list comes from what the model knows of the library, so a use it doesn't know about is missed (a short built-in list is always added for jQuery 3, and for Laravel 10, where `DB::raw()` can no longer be used as a string, as in `DB::select(DB::raw('...'))`). A changed call is found by how it is written, so one that gets its argument through a variable (`$sql = DB::raw('...'); DB::select($sql)`) is missed. Names found on more than 400 lines are not told apart; the "Major upgrade" line lists them.

The walkthrough's review details have a "Major upgrade" line per library, and the JSON result's `upgrades` lists them with what is still used (`still_used`), the calls that may break (`changed_used`), or why the check didn't run. `from_path` is the file the old version was in when it isn't the one in `path`. A check that fails doesn't fail the review or hold back an approval.

### Changes split across files of the same PR

A large PR is reviewed in several batches, so a finding can say something is missing (a route not registered, a function not defined, a migration not added) when another file of the same PR adds it. Three checks catch that:

- files whose added lines reference each other (one defines a function or class another names, or both use the same path or URI literal) go in the same batch when they fit `batch_tokens`, and when a review needs more than one batch, every batch lists all changed files;
- the verification pass gets the summary of every changed file and, for each finding, the added lines of other changed files that name its identifiers, paths or URIs, and treats a "missing" claim that one of them disproves as a false positive;
- a "missing" finding the verification pass did not judge (verification off or failed, or a finding it added) whose identifier another changed file adds is posted as a question that points at that file. The JSON result's `cross_checked` counts them.
- when a finding says something goes wrong later or in other code ("the next run skips it"), the verification pass gets the functions that read the fields, constants and counters set around the cited lines: from the other changed files, or else from the repository when there is a checkout. A guard there makes the finding a false positive, a reader without one is named, and when no reader can be shown the finding is asked as a question;
- when a finding names a file the PR doesn't change (a stale bundle, say), the verification pass is told whether anything else in the repository names that file. A problem in a file nothing loads is a false positive. Files that are normally loaded without being named (Go, Java, C# and Ruby files, migrations, configuration) count as used.
- when a finding names a function, class or column that is nowhere in the repository or the PR, the verification pass is told so. A finding that rests on something the reviewer made up is a false positive; names from a framework or a library are not held against it.

Only the last two of these need a checkout, and none needs configuration.

## Configuration files and precedence

There are two config files, and both are optional.

| | Operator config: `codereview.yaml` | Repository config: `.codereview.yaml` |
|---|---|---|
| Where | wherever the bot runs (see the lookup order below) | committed to the repository, read from the [head of the PR's target branch](#which-commit-the-repository-config-is-read-from) |
| Holds | models and keys, code hosts, engine tuning (`review:`), `review.approve`, `review.commands`, and `review.defaults`: the review settings every repository starts from | review settings only: profile, instructions, path rules, labels, diagram, `auto_review`, `score_labels`, `commit_status`, `fail_on`… |
| Set by | whoever runs the bot (you, CI, or the console) | the repository's maintainers |

The operator config is read from the first of:
1. `--config <path>`;
2. `$CODEREVIEW_CONFIG` (a path);
3. `$CODEREVIEW_CONFIG_YAML` (the YAML itself; the console uses this);
4. `./codereview.yaml` or `./codereview.yml` in the working directory.

A review setting is resolved from lowest to highest: built-in defaults, `review.defaults` in the operator config, the repository's `.codereview.yaml`, the console's `CODEREVIEW_OVERRIDES`, then CLI flags. A flag you pass always wins, including `--approve=false`, `--score-labels=false` and `--fail-on none`.

The operator keeps control of a few things:
- `review.approve` and `review.commands` are operator-only. In `.codereview.yaml` they are ignored, with a warning.
- A repository's `fail_on` can only be stricter than the operator's.
- A repository's `model` is used only when the operator sets `allow_repo_model: true`.
- `instructions`, `path_instructions` and `path_filters` add up across levels instead of replacing each other.

Every key, with its default and the file it belongs in, is on the [configuration reference](https://divmora.github.io/code-review-bot/configuration.html).

### Which commit the repository config is read from

`.codereview.yaml` and the [guideline files](#repository-guidelines-agentsmd) are read from the **current head of the PR's target branch**, on GitHub, GitLab and Bitbucket. One commit is used for the whole review, and the review details name it (`Config: from main@abc12345`; `config_source` in the JSON).

- A change merged to the target branch applies to open PRs from their next review, without a merge or rebase. A commit that was already reviewed needs a new review (`@bot full review`, or `--full`).
- A change made only in the PR has no effect until it is merged.
- The diff and the comment positions still use the PR's own base commit.
- If the branch's head can't be read, or the PR is already merged (its own changes are on the target branch by then), the PR's base commit is used and the review details say so.
- `review --local` reads the files in your working tree, and `codereview labels <ISSUE_URL>` the head of the default branch.

## Per-repository config

Commit [`.codereview.yaml`](examples/.codereview.yaml) to the default branch, and to any other branch that PRs target:

```yaml
profile: balanced              # chill | balanced | assertive
instructions: |
  Flag fmt.Println outside tests; we use log/slog.
path_instructions:
  - path: "migrations/**"
    instructions: Migrations must be reversible.
path_filters: ["!docs/**"]
max_comments: 20
auto_review:
  drafts: false
  base_branches: ["main", "release/*"]
  ignore_title_keywords: ["WIP", "[skip review]"]
score_labels: true             # as --score-labels (with --post)
commit_status: true            # as --commit-status (with --post)
fail_on: major                 # as --fail-on: exit 3 at this severity or above
```

`score_labels`, `commit_status` and `fail_on` also work under `review.defaults` in the operator config. A flag that is given wins (`--score-labels=false`, `--fail-on none`). Without `--post`, `score_labels` and `commit_status` from a config are skipped quietly, so one config serves dry runs and posting runs. A repository can set `fail_on` where the operator has none, and otherwise only make it stricter: a looser value or `none` is ignored, with a warning. Approvals can't be set here (see [Approving pull requests](#approving-pull-requests)).

### Review profiles

| Profile | Reports |
|---|---|
| `chill` | Likely bugs, security problems, data loss and serious performance issues only. No style or naming points. |
| `balanced` (default) | Bugs, security and performance, plus maintainability problems that will clearly cause trouble. Skips pure style preferences. |
| `assertive` | Everything above, plus readability, naming, missing tests and documentation gaps. Small polish items are marked as nitpicks. |

Set it in `.codereview.yaml` or with `--profile`. The profile also sets the default minimum severity and confidence for posted comments.

## CLI reference

| Command | Purpose |
|---|---|
| `review [URL]` | Review one PR/MR. Flags: `--local`, `--dir`, `--base`, `--post`, `--full`, `--auto`, `--format text\|markdown\|json\|sarif`, `--output`, `--fail-on`, `--profile`, `--max-comments`, `--min-severity`, `--score-labels`, `--commit-status`, `--approve`, `--verify-model`, `--diagram`, `--labels`, `--diagram-only` |
| `ask URL "question"` | Answer a question about a PR (`--post` to reply on it) |
| `labels ISSUE_URL` | Pick the project's own labels for a GitLab or GitHub issue. Flags: `--post`, `--labels suggest\|apply`, `--format text\|json`, `--output` |
| `models` | List providers, profiles and the active chain |
| `ping` | Test each model in the chain |
| `eval` | Measure review quality per model on a benchmark of known bugs: recall, precision, tokens, latency, JSON failures. Flags: `--models`, `--cases`, `--case`, `--builtin`, `--runs`, `--profile`, `--verify-model`, `--line-slack`, `--concurrency`, `--format text\|markdown\|json`, `--output`, `--from`, `--list`. See [docs/tested-models.md](docs/tested-models.md) |
| `learn` | Turn a reply to a review comment into a team learning (JSON on stdin) |
| `config validate` | Check the config strictly (unknown keys, providers, model chain, verify model) and `CODEREVIEW_OVERRIDES`; `--labels-from <PR or issue URL>` also checks the [label rules](#label-rules) against that project's labels and `.codereview.yaml`; `--format json` for programs |
| `version` | Print version |

Common flags: `--config`, `--model`, `--verbose`.

## Development

```bash
make build    # bin/codereview
make test     # go test -race ./...
make lint
```

Architecture and contributor notes are in [AGENTS.md](AGENTS.md); planned work is in [ROADMAP.md](ROADMAP.md).

## Contributing

- **Contributions:** see [CONTRIBUTING.md](CONTRIBUTING.md) for pull requests and issues.
- **Code of Conduct:** [Divmora Code of Conduct](https://github.com/divmora/.github/blob/main/CODE_OF_CONDUCT.md), inherited from the organisation.
- **Security:** report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

Licensed under the **Apache License, Version 2.0**. It is free to use, modify and run in any environment, including commercial and production use, with no commercial license required. See [LICENSE](LICENSE).

[Divmora Code Review Console](https://divmora.github.io/code-review-console/) (webhooks, queue, admin UI) is a separate product under the Elastic License 2.0, with a free core and paid features unlocked by a license key.
