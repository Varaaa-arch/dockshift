.PHONY: dev-web build-web test-embed 

dev-web:
	cd web && pnpm dev 

build-web:
	cd web && pnpm build

test-embed: build-web
	go test ./web 


