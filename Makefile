# Project variables
APP_NAME := eci-rescheduler
VERSION ?= 0.0.2
GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_DATE := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

# Docker variables
REGISTRY ?= delicloud-registry.cn-hangzhou.cr.aliyuncs.com/base
IMAGE_NAME := $(REGISTRY)/$(APP_NAME)
IMAGE_TAG ?= $(VERSION)

# Go variables
GOOS ?= linux
GOARCH ?= amd64
CGO_ENABLED := 0

# Build flags
LDFLAGS := -w -s \
	-X main.version=$(VERSION) \
	-X main.gitCommit=$(GIT_COMMIT) \
	-X main.buildDate=$(BUILD_DATE)

.PHONY: all build test clean docker-build docker-push deploy help

all: build

## build: Build the binary
build:
	@echo "Building $(APP_NAME)..."
	@CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) \
		go build -ldflags="$(LDFLAGS)" -o bin/$(APP_NAME) ./cmd/controller

## build-local: Build for local development
build-local:
	@echo "Building $(APP_NAME) for local..."
	@go build -ldflags="$(LDFLAGS)" -o bin/$(APP_NAME) ./cmd/controller

## test: Run tests
test:
	@echo "Running tests..."
	@go test -v -race -cover ./...

## test-coverage: Run tests with coverage report
test-coverage:
	@echo "Running tests with coverage..."
	@go test -v -race -coverprofile=coverage.out ./...
	@go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report generated: coverage.html"

## lint: Run linter
lint:
	@echo "Running linter..."
	@golangci-lint run ./...

## fmt: Format code
fmt:
	@echo "Formatting code..."
	@go fmt ./...
	@goimports -w .

## vet: Run go vet
vet:
	@echo "Running go vet..."
	@go vet ./...

## mod: Tidy and verify dependencies
mod:
	@echo "Tidying dependencies..."
	@go mod tidy
	@go mod verify

## clean: Clean build artifacts
clean:
	@echo "Cleaning..."
	@rm -rf bin/
	@rm -f coverage.out coverage.html

## docker-build: Build Docker image
docker-build:
	@echo "Building Docker image..."
	@docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t $(IMAGE_NAME):$(IMAGE_TAG) \
		-t $(IMAGE_NAME):latest \
		.

## docker-push: Push Docker image
docker-push:
	@echo "Pushing Docker image..."
	@docker push $(IMAGE_NAME):$(IMAGE_TAG)
	@docker push $(IMAGE_NAME):latest

## docker-build-push: Build and push Docker image
docker-build-push: docker-build docker-push

## deploy: Deploy to Kubernetes
deploy:
	@echo "Deploying to Kubernetes..."
	@kubectl apply -f deploy/rbac.yaml
	@kubectl apply -f deploy/configmap.yaml
	@kubectl apply -f deploy/deployment.yaml

## undeploy: Remove from Kubernetes
undeploy:
	@echo "Removing from Kubernetes..."
	@kubectl delete -f deploy/deployment.yaml --ignore-not-found
	@kubectl delete -f deploy/configmap.yaml --ignore-not-found
	@kubectl delete -f deploy/rbac.yaml --ignore-not-found

## run-local: Run locally with kubeconfig
run-local: build-local
	@echo "Running locally..."
	@./bin/$(APP_NAME) \
		--config=config.yaml \
		--kubeconfig=$(HOME)/.kube/config \
		--leader-elect=false

## run-dry: Run locally in dry-run mode
run-dry: build-local
	@echo "Running in dry-run mode..."
	@./bin/$(APP_NAME) \
		--config=config.yaml \
		--kubeconfig=$(HOME)/.kube/config \
		--leader-elect=false

## generate: Generate code (mocks, etc.)
generate:
	@echo "Generating code..."
	@go generate ./...

## install-tools: Install development tools
install-tools:
	@echo "Installing development tools..."
	@go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
	@go install golang.org/x/tools/cmd/goimports@latest

## version: Print version information
version:
	@echo "Version:    $(VERSION)"
	@echo "Git Commit: $(GIT_COMMIT)"
	@echo "Build Date: $(BUILD_DATE)"

## help: Show this help message
help:
	@echo "Usage: make [target]"
	@echo ""
	@echo "Targets:"
	@sed -n 's/^##//p' $(MAKEFILE_LIST) | column -t -s ':' | sed -e 's/^/ /'

# Default target
.DEFAULT_GOAL := help
