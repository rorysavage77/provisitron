# provistron — Makefile
.PHONY: build test test-unit vet deploy-kind test-e2e run-scenarios clean

# Build both binaries locally (requires Go toolchain).
build:
	go build -o bin/mock-advisor ./cmd/mock-advisor
	go build -o bin/controller ./cmd/controller

# Run unit tests.
test: test-unit

test-unit:
	go test ./... -count=1

vet:
	go vet ./...

# Load images into a kind cluster and apply manifests.
deploy-kind:
	kind load docker-image provistron/mock-advisor:latest --name provistron
	kind load docker-image provistron/controller:latest --name provistron
	kubectl apply -f deploy/local-crd/computeclass-crd.yaml
	kubectl apply -f deploy/rbac.yaml
	kubectl apply -f deploy/mock-advisor.yaml
	kubectl apply -f deploy/controller.yaml

# Build images, spin up kind, deploy, and run the end-to-end scenario checks.
test-e2e:
	./scripts/test-e2e.sh

# Walk the mock through each scenario and show controller state.
run-scenarios:
	./scripts/run-scenarios.sh

clean:
	rm -rf bin/
