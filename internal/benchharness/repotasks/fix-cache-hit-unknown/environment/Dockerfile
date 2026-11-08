FROM golang:1.26-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends bubblewrap git procps ripgrep && rm -rf /var/lib/apt/lists/*
RUN git config --global user.email bench@example.com && git config --global user.name bench
ENV GOFLAGS=-mod=readonly GOPROXY=off GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /app
COPY go.mod /app/go.mod
COPY cachehit.go /app/cachehit.go
COPY cachehit_test.go /app/cachehit_test.go
