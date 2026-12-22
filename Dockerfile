# The image runs only `monitora serve`: the API and, with VIGIA_BASE_URL, the panel. `monitora run` stays on the host: it needs
# the operator's ssh keys and agent, which never go into a container.
# --- build -------------------------------------------------------------------
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.* VERSION ./
RUN go mod download
COPY *.go openapi.yaml CHANGELOG.md ./
COPY templates ./templates
COPY assets ./assets
COPY internal ./internal
ARG BUILD=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.build=${BUILD}" -o /monitora .

# --- runtime -----------------------------------------------------------------
# distroless static: no shell, ca-certs and a nonroot user. Run it as the uid that owns the
# state database (--user), with the database's directory mounted read-write (SQLite's WAL
# needs its -shm file) and vigia.yaml read-only. No watch.env: the panel's secrets come with
# -e/--env-file (secrets only: every setting is in vigia.yaml), its accounts file on a writable
# mount (users_file in the providers file).
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /monitora /monitora
USER 65532:65532
ENV VIGIA_DIR=/data VIGIA_LOG=-
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --retries=3 CMD ["/monitora", "serve", "--healthcheck"]
ENTRYPOINT ["/monitora"]
CMD ["serve"]
