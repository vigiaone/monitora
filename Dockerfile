# The image runs only `monitora serve`: the API and, with panel.base_url, the panel. `monitora run` stays on the host: it needs
# the operator's ssh keys and agent, which never go into a container.
# --- build -------------------------------------------------------------------
# runs on the builder's own platform and cross-compiles for the target's (go-image.yml, ci-templates).
# The digests are updated by Renovate.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.* VERSION ./
RUN go mod download
COPY *.go openapi.yaml CHANGELOG.md ./
COPY templates ./templates
COPY assets ./assets
COPY internal ./internal
ARG BUILD=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.build=${BUILD}" -o /monitora .

# --- runtime -----------------------------------------------------------------
# distroless static: no shell, ca-certs and a nonroot user. Run it as the uid that owns the
# state database (--user), with the database's directory mounted read-write (SQLite's WAL
# needs its -shm file) and the settings folder read-only at /config
# (MONITORA_CONFIG=/config/monitora.yaml, auth.yaml beside it). No worker.env: the panel's secrets
# come with --env-file panel.env (secrets only: every setting is in monitora.yaml), its accounts
# file on a writable mount (users_file in the providers file).
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /monitora /monitora
USER 65532:65532
ENV MONITORA_DIR=/data MONITORA_LOG=-
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --retries=3 CMD ["/monitora", "serve", "--healthcheck"]
ENTRYPOINT ["/monitora"]
CMD ["serve"]
