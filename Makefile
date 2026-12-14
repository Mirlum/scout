# agentwatch — build del hito 1 (§8.3)
# En Windows sin `make`: usar scripts/build.ps1 (targets equivalentes).
# CGO_ENABLED=0 SIEMPRE (D1/ADR-0001: driver SQLite puro-Go).

GO      ?= go
VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

# Matriz GOOS/GOARCH del diseño (§8.3); windows/arm64 opcional, excluida en hito 1.
TARGETS := windows/amd64 darwin/arm64 darwin/amd64 linux/amd64 linux/arm64

.PHONY: build matrix test vet fmt fmt-fix clean test-contract test-budget criterio13 fixtures-verify

build: ## Compila el binario local (bin/)
	@mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/ ./cmd/agentwatch

matrix: ## Compila la matriz completa de binarios estáticos (§8.3)
	@mkdir -p bin
	@set -e; for t in $(TARGETS); do \
		os="$${t%/*}"; arch="$${t#*/}"; ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "== $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "bin/agentwatch_$${os}_$${arch}$$ext" ./cmd/agentwatch; \
	done
	@ls -l bin

test: ## go test ./... serializado (-p 1: sin contención entre paquetes)
	# -p 1: los paquetes no compiten entre sí; los tests de MEDICIÓN (§13,
	# §9.4) dejan de medir la carga de otros paquetes.
	CGO_ENABLED=0 $(GO) test -p 1 ./...

vet: ## go vet ./...
	CGO_ENABLED=0 $(GO) vet ./...

fmt: ## Verifica formato: gofmt -l -s . debe salir vacío
	@files=$$(gofmt -l -s .); if [ -n "$$files" ]; then \
		echo "gofmt pendiente (usa 'make fmt-fix'):"; echo "$$files"; exit 1; fi

fmt-fix: ## Aplica gofmt -w a TODO el repo
	gofmt -w .

clean: ## Borra bin/
	rm -rf bin

# --- Targets de contrato (opencode §12 paso 3 + claude-code §12 paso 7) ---

test-contract: ## Golden tests por harness + canario de privacidad (§9.1/§9.2)
	CGO_ENABLED=0 $(GO) test ./internal/harness/... -count=1 -run 'TestGolden|TestCanario|TestC4|TestG1|TestG2|TestSchema|TestR16|TestReglaDeCarga|TestValidacionEstricta|TestLoadAll|TestEmbedded|TestH1|TestH2|TestH6d|TestR13|TestStreaming|TestResume|TestD1|TestJSONL'

test-budget: ## TestResourceBudget con márgenes relativos contra línea base (§9.4)
	CGO_ENABLED=0 $(GO) test -p 1 ./internal/resbudget -count=1 -run TestResourceBudget -v

criterio13: ## Caminos caliente/frío del criterio de éxito (§13, A4) — aislado, sin la suite
	CGO_ENABLED=0 $(GO) test -p 1 ./internal/cli -count=1 -run 'TestCriterio13' -v

fixtures-verify: ## Verifica cobertura fixture/golden de schemas soportados (§9.5)
	CGO_ENABLED=0 $(GO) test ./internal/harness/parse -count=1 -run 'TestGoldenOpenCode|TestGoldenClaudeCode|TestSchemaDrift|TestSchemaUnverified|TestJSONLHonestoUnverified'
