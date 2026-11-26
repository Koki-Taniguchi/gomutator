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
