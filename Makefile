MODULES := . redisstore grpcgate prom examples bench sim
REDIS_IMAGES := redis:6.2-alpine redis:7.4-alpine redis:8-alpine valkey/valkey:7.2-alpine valkey/valkey:8.1-alpine valkey/valkey:9-alpine

.PHONY: all work fmt lint test test-race test-integration cover fuzz vuln tidy hooks bench sim

FUZZTIME ?= 30s
SCENARIO ?= all
BENCHCOUNT ?= 10

all: lint test

work:
	sh scripts/gowork.sh

fmt:
	@for m in $(MODULES); do (cd $$m && golangci-lint fmt ./...) || exit 1; done

lint:
	@for m in $(MODULES); do (cd $$m && golangci-lint run --build-tags=integration ./... && GOWORK=off go mod tidy -diff) || exit 1; done

test:
	@for m in $(MODULES); do (cd $$m && go test -count=1 ./...) || exit 1; done

test-race:
	@for m in $(MODULES); do (cd $$m && go test -race -count=1 ./...) || exit 1; done

test-integration:
	@for img in $(REDIS_IMAGES); do echo "== $$img"; (cd redisstore && CLEPSYDRA_REDIS_IMAGE=$$img go test -tags integration -count=1 -timeout 15m ./...) || exit 1; done
	cd redisstore && CLEPSYDRA_REDIS_CLUSTER=1 go test -tags integration -count=1 -timeout 15m -run Cluster ./...

cover:
	@for m in $(MODULES); do (cd $$m && go test -count=1 -coverprofile=coverage.out ./... && go tool cover -func=coverage.out | tail -n 1) || exit 1; done

fuzz:
	@for m in $(MODULES); do (cd $$m && sh $(CURDIR)/scripts/fuzz.sh $(FUZZTIME)) || exit 1; done

vuln:
	@for m in $(MODULES); do (cd $$m && go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...) || exit 1; done

tidy:
	@for m in $(MODULES); do (cd $$m && GOWORK=off go mod tidy) || exit 1; done

hooks:
	lefthook install

bench:
	go test -run '^$$' -bench . -benchmem -count $(BENCHCOUNT) ./...
	cd bench && go test -run '^$$' -bench . -benchmem -count $(BENCHCOUNT) ./...

sim:
	cd sim && go run . -scenario $(SCENARIO)
