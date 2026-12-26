.PHONY: dev-web build-web sync-web build lint vet test test-embed check

dev-web:
	pnpm --dir web dev

build-web:
	pnpm --dir web build

sync-web: build-web
	rm -rf internal/ui/dist
	mkdir -p internal/ui/dist
	cp -R web/dist/. internal/ui/dist/

build: sync-web
	go build ./...

lint: sync-web
	pnpm --dir web lint
	go vet ./...

vet: sync-web
	go vet ./...

test: sync-web
	go test ./...

test-embed: test

check: lint test
