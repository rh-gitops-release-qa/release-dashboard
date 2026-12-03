# The dashboard is one static binary with its pages embedded; the runtime image only
# needs CA certificates for the on-demand Quay reads.
FROM registry.access.redhat.com/ubi9/go-toolset:latest AS build
WORKDIR /src
COPY --chown=1001:0 go.mod go.sum ./
RUN go mod download
COPY --chown=1001:0 . .
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /tmp/release-dashboard .

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest
COPY --from=build /tmp/release-dashboard /usr/local/bin/release-dashboard
USER 1001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/release-dashboard"]
