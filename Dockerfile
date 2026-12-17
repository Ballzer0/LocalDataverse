FROM golang:1.24.13-bookworm AS source
WORKDIR /src
ENV GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal

FROM source AS test
CMD ["sh", "-ec", "go vet ./... && go test -p 1 -race -cover -count=1 -v ./..."]

FROM source AS build
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/localdataverse ./cmd/localdataverse

FROM debian:bookworm-slim AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/localdataverse /usr/local/bin/localdataverse
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/localdataverse"]
CMD ["serve"]
