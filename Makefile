.PHONY: test
test: ## Run all tests
	go test ./... -shuffle on -race

.PHONY: lint
lint: ## Run golangci-lint with its default linters
	golangci-lint run ./...

.PHONY: check
check: lint ## What CI checks besides the tests: gofmt, go vet for the three systems, no cgo, the Lean spec and the Go code against it
	test -z "$$(gofmt -l cmd internal)"
	go vet ./... && GOOS=linux go vet ./... && GOOS=windows go vet ./... && GOOS=darwin go vet ./...
	CGO_ENABLED=0 go build ./...
	cd spec && lake build --wfail
	$(MAKE) conform

.PHONY: conform
conform: ## Compare the Go code with the Lean spec, run after run (spec/_leanstep)
	go run github.com/Koki-Taniguchi/leanstep/cmd/leanstep@v0.2.0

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
