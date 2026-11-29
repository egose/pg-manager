SHELL := /usr/bin/env bash

VERSION ?= $(shell cat VERSION)
REVISION ?= $(shell git rev-parse --verify HEAD 2>/dev/null || printf unknown)
SOURCE_DATE_EPOCH ?= 0
BINARY := dist/pg-manager
IMAGE ?= pg-manager:$(VERSION)
GO_BUILD_FLAGS := -trimpath -buildvcs=false
LDFLAGS := -s -w -X github.com/egose/pg-manager/internal/version.Version=$(VERSION) -X github.com/egose/pg-manager/internal/version.Revision=$(REVISION)

.PHONY: build test test-race vet fmt fmt-check check check-release-config release-verify run docker-build

build:
	mkdir -p dist
	CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -ldflags "$(LDFLAGS)" -o "$(BINARY)" ./cmd/pg-manager

test:
	go test -shuffle=on ./...

test-race:
	go test -race -shuffle=on ./...

vet:
	go vet ./...

fmt:
	gofmt -w -s ./cmd ./internal ./web

fmt-check:
	@unformatted="$$(gofmt -s -l ./cmd ./internal ./web)"; \
	if [ -n "$$unformatted" ]; then \
		printf 'Files need gofmt:\n%s\n' "$$unformatted"; \
		exit 1; \
	fi

check: fmt-check vet test test-race check-release-config
	go mod verify

check-release-config:
	node scripts/check-release-config.mjs

release-verify: check
	VERSION="$(VERSION)" REVISION="$(REVISION)" SOURCE_DATE_EPOCH="$(SOURCE_DATE_EPOCH)" pnpm run release:build
	VERSION="$(VERSION)" REVISION="$(REVISION)" SOURCE_DATE_EPOCH="$(SOURCE_DATE_EPOCH)" pnpm run release:verify

run:
	go run -ldflags "$(LDFLAGS)" ./cmd/pg-manager

docker-build:
	docker build --build-arg VERSION="$(VERSION)" --build-arg REVISION="$(REVISION)" -t "$(IMAGE)" .
