.PHONY: test
test: ## Run all tests
	go test ./... -shuffle on -race

.PHONY: lint
lint: ## Run golangci-lint with its default linters
	golangci-lint run ./...

.PHONY: fmt
fmt: ## Format code with gofmt
	gofmt -w .

.PHONY: fix
fix: ## Rewrite code to modern Go with go fix
	go fix ./...

.PHONY: mutate
mutate: ## Run gomutator on itself with the fast tests (--short); its builds go to .gomutator/gocache
	GOCACHE=$(CURDIR)/.gomutator/gocache go run ./cmd/gomutator --short \
		--arid-callee github.com/Koki-Taniguchi/gomutator/internal/engine.engine.logf $(ARGS) ./...

.PHONY: mutate-clean
mutate-clean: ## Empty the build cache of make mutate (tens of GB after full runs)
	GOCACHE=$(CURDIR)/.gomutator/gocache go clean -cache
