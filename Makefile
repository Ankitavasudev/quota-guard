IMG ?= ghcr.io/ankitavasudev/quota-guard:latest
CONTROLLER_GEN ?= $(shell which controller-gen)
ENVTEST_K8S_VERSION ?= 1.31.x
ENVTEST_ASSETS ?= $(CURDIR)/bin/envtest

.PHONY: help test test-envtest vet fmt lint run build docker-build deploy undeploy demo clean

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-15s\033[0m %s\n", $$1, $$2}'

test: ## Run unit tests (fake client, no cluster)
	go test ./... -count=1

test-envtest: ## Run integration tests against real etcd + kube-apiserver (envtest)
	@mkdir -p $(ENVTEST_ASSETS)
	@echo "resolving envtest $(ENVTEST_K8S_VERSION) binaries..."
	@KUBEBUILDER_ASSETS="$$(go run sigs.k8s.io/controller-runtime/tools/setup-envtest@latest use $(ENVTEST_K8S_VERSION) -p path --bin-dir $(ENVTEST_ASSETS))" \
		go test -tags=integration ./... -count=1

vet: ## Run go vet
	go vet ./...

fmt: ## Fail if any Go file is not gofmt'd
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

build: ## Build the manager binary
	CGO_ENABLED=0 go build -o bin/quota-guard ./cmd/quota-guard

run: ## Run the controller against your current kubeconfig (needs a cluster)
	go run ./cmd/quota-guard

docker-build: ## Build the container image
	docker build -t $(IMG) .

deploy: ## Apply CRD, RBAC and the controller deployment
	kubectl apply -f config/crd/resourcebudgets.guard.ankaita.dev.yaml
	kubectl apply -f config/rbac/rbac.yaml
	kubectl apply -f deploy/deployment.yaml

undeploy: ## Remove the controller
	kubectl delete -f deploy/deployment.yaml --ignore-not-found
	kubectl delete -f config/rbac/rbac.yaml --ignore-not-found

demo-apply: ## Create a sample namespace + budget + pods (kind cluster)
	kubectl create namespace demo --dry-run=client -o yaml | kubectl apply -f -
	kubectl apply -f config/samples/resourcebudget.yaml

demo-watch: ## Watch the budget status update (kubectl get resourcebudgets.guard.ankaita.dev -n demo -w)
	kubectl get resourcebudgets.guard.ankaita.dev -n demo -w

clean: ## Remove build artifacts
	rm -rf bin dist
