COMPOSE ?= docker compose
.PHONY: build frontend test bench check smoke notices docs
frontend:
	cd web && npm ci && npm run build
build: frontend
	CGO_ENABLED=0 go build -tags=ts_omit_logtail,ts_omit_webclient -trimpath -ldflags="-s -w" -o bin/ts-egress ./cmd/ts-egress
test:
	go test -tags=ts_omit_logtail,ts_omit_webclient -race ./...
	cd web && npm test
	cd web && npm run format:check
bench:
	go test -run '^$$' -bench . -benchmem ./internal/gateway
check:
	go vet -tags=ts_omit_logtail,ts_omit_webclient ./...
	go test -tags=ts_omit_logtail,ts_omit_webclient -race ./...
	cd web && npm ci && npm run format:check && npm test && npm run build
	node scripts/notices.mjs --check
	npm --prefix docs ci --ignore-scripts
	npm --prefix docs run check
docs:
	npm --prefix docs ci --ignore-scripts
	npm --prefix docs run build
notices:
	cd web && npm ci --ignore-scripts
	node scripts/notices.mjs
smoke:
	@COMPOSE="$(COMPOSE)" sh scripts/smoke.sh $(SMOKE_BUILD_ARGS)
