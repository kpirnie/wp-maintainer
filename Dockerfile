FROM docker.io/library/golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
WORKDIR /src
ENV CGO_ENABLED=1 GOTOOLCHAIN=local

COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN mkdir -p /out && install -d -m 0755 /out/data && touch /out/data/.keep \
    && go build -trimpath -o /out/wp-maintainer ./cmd/wp-maintainer

FROM gcr.io/distroless/cc-debian12:nonroot@sha256:9dac0a79194e45a7da0158a9c6da57b217585af0786db3845d1f0ec1a0dd182f
WORKDIR /app
COPY --from=build /out/wp-maintainer /app/wp-maintainer
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/app/wp-maintainer"]
CMD ["-listen", "0.0.0.0:8443", "-origin", "https://localhost:8443", "-tls-cert", "/run/secrets/tls-cert.pem", "-tls-key", "/run/secrets/tls-key.pem", "serve"]
