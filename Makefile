# scout — milestone 1 build (§8.3)
# On Windows without `make`: use scripts/build.ps1 (equivalent targets).
# CGO_ENABLED=0 ALWAYS (D1/ADR-0001: pure-Go SQLite driver).

GO      ?= go
VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

# GOOS/GOARCH matrix of the design (§8.3); windows/arm64 optional, excluded
# in milestone 1.
TARGETS := windows/amd64 darwin/arm64 darwin/amd64 linux/amd64 linux/arm64

.PHONY: build matrix test vet fmt fmt-fix clean test-contract test-budget criterion13 fixtures-verify

build: ## Build the local binary (bin/)
	@mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/ ./cmd/scout

matrix: ## Build the full matrix of static binaries (§8.3)
	@mkdir -p bin
	@set -e; for t in $(TARGETS); do \
		os="$${t%/*}"; arch="$${t#*/}"; ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "== $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "bin/scout_$${os}_$${arch}$$ext" ./cmd/scout; \
	done
	@ls -l bin

test: ## Serialized go test ./... (-p 1: no contention between packages)
	# -p 1: packages do not compete with each other; the MEASUREMENT tests
	# (§13, §9.4) stop measuring other packages' load.
	CGO_ENABLED=0 $(GO) test -p 1 ./...

vet: ## go vet ./...
	CGO_ENABLED=0 $(GO) vet ./...

fmt: ## Check format: gofmt -l -s . must print nothing
	@files=$$(gofmt -l -s .); if [ -n "$$files" ]; then \
		echo "pending gofmt (use 'make fmt-fix'):"; echo "$$files"; exit 1; fi

fmt-fix: ## Apply gofmt -w to the WHOLE repo
	gofmt -w .

clean: ## Delete bin/
	rm -rf bin

# --- Contract targets (opencode §12 step 3 + claude-code §12 step 7) ---

test-contract: ## Golden tests per harness + privacy canary (§9.1/§9.2)
	CGO_ENABLED=0 $(GO) test ./internal/harness/... -count=1 -run 'TestGolden|TestCanario|TestC4|TestG1|TestG2|TestSchema|TestR16|TestReglaDeCarga|TestValidacionEstricta|TestLoadAll|TestEmbedded|TestH1|TestH2|TestH6d|TestR13|TestStreaming|TestResume|TestD1|TestJSONL'

test-budget: ## TestResourceBudget with relative margins against baseline (§9.4)
	CGO_ENABLED=0 $(GO) test -p 1 ./internal/resbudget -count=1 -run TestResourceBudget -v

criterion13: ## Success-criterion hot/cold paths (§13, A4) — isolated, without the suite
	CGO_ENABLED=0 $(GO) test -p 1 ./internal/cli -count=1 -run 'TestCriterion13' -v

fixtures-verify: ## Verify fixture/golden coverage of supported schemas (§9.5)
	CGO_ENABLED=0 $(GO) test ./internal/harness/parse -count=1 -run 'TestGoldenOpenCode|TestGoldenClaudeCode|TestSchemaDrift|TestSchemaUnverified|TestJSONLHonestoUnverified'
