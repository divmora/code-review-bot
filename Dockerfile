# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27-trixie AS builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=0.0.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X github.com/divmora/code-review-bot/internal/version.Version=${VERSION}" \
    -o /out/codereview ./cmd/codereview

# git is needed for `review --local`; ca-certificates for HTTPS to providers.
# Ubuntu, not Debian: Ubuntu ships security fixes for git that Debian stable
# lacks (e.g. CVE-2026-105437, unfixed in bookworm and trixie as of 2026-12).
# `apt-get upgrade` pulls in security fixes published after the base image was
# built, such as perl-base (CVE-2026-151129), which the base image ships.
# The base image also ships Canonical's pebble service manager outside any
# package, so apt can't patch it: unused here, it is removed because scanners
# flag the Go release it is built with (CVE-2026-97048, CVE-2026-97050).
FROM ubuntu:26.04
ARG VERSION=0.0.0-dev
LABEL org.opencontainers.image.title="code-review-bot" \
      org.opencontainers.image.description="AI code review for GitHub and GitLab with any LLM provider" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.source="https://github.com/divmora/code-review-bot" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.vendor="DIVMORA Technologies"
RUN apt-get update && apt-get upgrade -y --no-install-recommends \
    && apt-get install -y --no-install-recommends ca-certificates git \
    && rm -rf /var/lib/apt/lists/* /usr/bin/pebble /var/lib/pebble \
    && git config --system --add safe.directory '*' \
    && useradd --system --uid 10001 --home /home/app --create-home app
COPY --from=builder /out/codereview /usr/local/bin/codereview
USER 10001
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/codereview"]
CMD ["--help"]
