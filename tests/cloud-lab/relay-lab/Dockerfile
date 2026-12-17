# relay-lab — in-memory Nostr relay for the cloud-lab lane.
#
# Why a relay in the lab at all: the advertisement publisher's whole job is to get
# a signed kind-10021 event onto a relay. Without one in the lab, every assertion
# about that path stops at the process boundary — the unit tests can only prove
# that PublishMany's result stream is drained, not that a real relay accepts the
# event the daemon builds.
#
# Built from source rather than pulled: the published nostr relay images are large
# and none is pinned in this repo, and the relay here is ~200 lines of NIP-01.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /relay-lab .

FROM alpine:3.20
COPY --from=build /relay-lab /usr/local/bin/relay-lab
EXPOSE 7777
ENV PORT=7777
ENTRYPOINT ["/usr/local/bin/relay-lab"]
