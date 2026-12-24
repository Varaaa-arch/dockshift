.PHONY: dev-web build-web build lint vet test test-embed check

dev-web:
	pnpm --dir web dev

build-web:
	pnpm --dir web build

build: build-web
	go build ./...

lint: build-web
	pnpm --dir web lint
	go vet ./...

vet: build-web
	go vet ./...

test: build-web
	go test ./...

test-embed: test

check: lint test
