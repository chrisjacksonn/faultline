.PHONY: check docker-test tf-check build runner cleanup

# Every Go file git knows about or would add. Agents work in folders that git
# ignores, and this leaves those out.
GO_FILES = $(shell git ls-files -co --exclude-standard '*.go')

# Formatting, go vet and the unit tests with the race detector. No Docker needed.
check:
	@bad=$$(gofmt -l $(GO_FILES)); if [ -n "$$bad" ]; then echo "run gofmt -w on:"; echo "$$bad"; exit 1; fi
	go vet ./...
	go vet -tags docker ./...
	go test -race ./...

# Colima keeps its socket somewhere testcontainers doesn't look. This only points
# it there if Colima is what's running, so Docker Desktop and Linux work too.
COLIMA = $(HOME)/.colima/default/docker.sock
ifeq ($(DOCKER_HOST),)
ifneq ($(wildcard $(COLIMA)),)
export DOCKER_HOST = unix://$(COLIMA)
export TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE = /var/run/docker.sock
endif
endif

# The tests that start real databases in containers. Pick one part with
# make docker-test PKG=./targets/mysql/...
PKG ?= ./...
docker-test:
	go test -tags docker -count=1 -timeout 20m $(PKG)

# Formatting, validation and tests for every Terraform folder, four at a time. The
# tests use a pretend provider. Needs the network once, to download the real one,
# but no AWS account.
TF_DIRS = $(sort $(dir $(shell git ls-files -co --exclude-standard '*.tf')))
tf-check:
	terraform fmt -check -recursive -diff
	@$(MAKE) --no-print-directory -j4 $(TF_DIRS:%/=tf/%)
tf/%:
	@out=$$(terraform -chdir=$* init -backend=false -input=false -no-color 2>&1 && \
		terraform -chdir=$* validate -no-color 2>&1 && \
		terraform -chdir=$* test -no-color 2>&1) || { echo "$* is broken:"; echo "$$out"; exit 1; }
	@echo "$* is valid"

build:
	go build -o bin/faultline ./cmd/faultline

# What the runner on AWS runs: its server is ARM Linux.
runner:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o bin/faultline-linux-arm64 ./cmd/faultline

# The Lambda that deletes what was forgotten. Its Terraform picks it up from here.
cleanup:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags lambda.norpc -o bin/cleanup/bootstrap ./infra/cleanup/lambda
