COMPOSE ?= docker compose
.PHONY: build frontend test bench check smoke
frontend:
	cd web && npm ci && npm run build
build: frontend
	CGO_ENABLED=0 go build -tags=ts_omit_logtail -trimpath -ldflags="-s -w" -o bin/ts-egress ./cmd/ts-egress
test:
	go test -tags=ts_omit_logtail -race ./...
	cd web && npm test
	cd web && npm run format:check
bench:
	go test -run '^$$' -bench . -benchmem ./internal/gateway
check:
	go vet -tags=ts_omit_logtail ./...
	go test -tags=ts_omit_logtail -race ./...
	cd web && npm ci && npm run format:check && npm test && npm run build
smoke:
	@COMPOSE="$(COMPOSE)" sh scripts/smoke.sh $(SMOKE_BUILD_ARGS)
