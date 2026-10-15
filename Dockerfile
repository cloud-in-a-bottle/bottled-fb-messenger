FROM docker.io/library/golang:1.27-trixie AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
# cgo for sqlite (mattn/go-sqlite3); sqlite_fts5 for message search.
RUN CGO_ENABLED=1 go build -tags sqlite_fts5 -trimpath -ldflags "-s -w" -o /out/bottled-fb-messenger ./cmd/bottled-fb-messenger

FROM docker.io/library/debian:trixie-slim

# No ffmpeg on purpose: without it, voice notes are kept in Meta's AAC/MP4 rather than converted to Ogg Opus for
# Matrix clients, and browsers (Safari included) play those directly.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/bottled-fb-messenger /usr/local/bin/bottled-fb-messenger

EXPOSE 8080

CMD ["bottled-fb-messenger"]
