FROM --platform=$BUILDPLATFORM golang:1.26.6-bookworm AS build
ARG TARGETARCH
ARG VERSION=development
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The binary embeds examples/. A Windows checkout made before .gitattributes has CRLF.
RUN find examples -type f -exec sed -i 's/\r$//' {} +
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags="-X main.version=${VERSION}" -o /machinist ./cmd/machinist

FROM golang:1.26.6-bookworm AS target-toolchain

FROM node:22.22.2-bookworm-slim
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git curl python3 build-essential procps && rm -rf /var/lib/apt/lists/*
ARG CODEX_VERSION=0.157.1
RUN npm install -g "@openai/codex@${CODEX_VERSION}"
ARG CLAUDE_CODE_VERSION=2.1.319
RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}"
ARG GH_VERSION=2.102.0
RUN cd /tmp \
    && curl -fsSLO "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${TARGETARCH}.tar.gz" \
    && curl -fsSLo gh_checksums.txt "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_checksums.txt" \
    && grep "  gh_${GH_VERSION}_linux_${TARGETARCH}.tar.gz$" gh_checksums.txt | sha256sum --check \
    && tar -xzf "gh_${GH_VERSION}_linux_${TARGETARCH}.tar.gz" \
    && install -m 0755 "gh_${GH_VERSION}_linux_${TARGETARCH}/bin/gh" /usr/local/bin/gh \
    && rm -rf gh_*
COPY --from=target-toolchain /usr/local/go /usr/local/go
RUN test "$(/usr/local/go/bin/go env GOHOSTARCH)" = "${TARGETARCH}" \
    && ln -s /usr/local/go/bin/go /usr/local/bin/go \
    && ln -s /usr/local/go/bin/gofmt /usr/local/bin/gofmt
RUN command -v ps >/dev/null && ps axeww -o pid=,command= >/dev/null
COPY --from=build /machinist /usr/local/bin/machinist
# Named volumes mounted here by compose.yaml take this ownership.
RUN install -d -o 1000 -g 1000 -m 0700 /home/agent /srv/machinist/.machinist /runner-state
ENV PATH="/usr/local/go/bin:${PATH}" HOME=/home/agent CODEX_HOME=/home/agent/.codex GIT_TERMINAL_PROMPT=0
USER 1000:1000
RUN /bin/bash -lc 'test "$(command -v go)" = /usr/local/bin/go && command -v gofmt >/dev/null && go version'
WORKDIR /source
ENTRYPOINT ["machinist"]
CMD ["sandbox", "run"]
