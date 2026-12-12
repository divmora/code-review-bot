# Roadmap

Living backlog. Add items as they come up; remove them once implemented, tested and merged.
Active, assigned work belongs in GitHub Issues instead.

## CLI

- [ ] **Answer in review threads from CI**: run `ask` from a GitHub Actions `issue_comment` /
  `pull_request_review_comment` trigger.
- [ ] **Resolve fixed comments**: on new pushes, check earlier findings against the new code and
  resolve threads whose issue is fixed.

## Review quality

- [ ] **Exact cross-file context**: cross-file context finds symbols with per-language patterns
  and `git grep` (issue #69). Resolve them with tree-sitter or LSP instead (interfaces and
  implementations, overloads, imports), and fetch the files through the code host API when there
  is no checkout.
- [ ] **Linter and SAST integration**: run configured tools (golangci-lint, eslint, semgrep,
  gitleaks) and let the model triage and explain their findings.
- [ ] **Docstring and unit-test generation** commands.
- [ ] **Prompt caching** for providers that support it (Anthropic, Bedrock, Gemini, OpenAI) to cut
  the cost of shared system prompts across batches.

## Platforms

- [ ] **Bitbucket Data Center** (self-hosted, REST API 1.0). Bitbucket Cloud is supported.
- [ ] **Azure DevOps** pull requests.
- [ ] **Google Vertex AI** (Gemini and partner models with service-account auth).
- [ ] **Native GitHub Action release binaries** instead of `go install` in the action.

## Operations

- [ ] **Cost guardrails**: a max-tokens-per-run setting and a cost estimate in the JSON output.

Webhooks, queues, admin UI, SSO, dashboards and metrics are tracked in Divmora Code Review Console.
