MODULES := .

.PHONY: all fmt lint test test-race cover fuzz vuln tidy hooks

FUZZTIME ?= 30s

all: lint test

fmt:
	@for m in $(MODULES); do (cd $$m && golangci-lint fmt ./...) || exit 1; done

lint:
	@for m in $(MODULES); do (cd $$m && golangci-lint run ./... && go mod tidy -diff) || exit 1; done

test:
	@for m in $(MODULES); do (cd $$m && go test -count=1 ./...) || exit 1; done

test-race:
	@for m in $(MODULES); do (cd $$m && go test -race -count=1 ./...) || exit 1; done

cover:
	@for m in $(MODULES); do (cd $$m && go test -count=1 -coverprofile=coverage.out ./... && go tool cover -func=coverage.out | tail -n 1) || exit 1; done

fuzz:
	@for m in $(MODULES); do (cd $$m && sh $(CURDIR)/scripts/fuzz.sh $(FUZZTIME)) || exit 1; done

vuln:
	@for m in $(MODULES); do (cd $$m && go run golang.org/x/vuln/cmd/govulncheck@latest ./...) || exit 1; done

tidy:
	@for m in $(MODULES); do (cd $$m && go mod tidy) || exit 1; done

hooks:
	lefthook install
