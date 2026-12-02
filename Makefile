GO ?= go
BIN := bin

.PHONY: all build test vet fmt lint nginx-test tf-validate tf-plan-vpc run-local clean

all: vet test build

build:
	mkdir -p $(BIN)
	$(GO) build -trimpath -o $(BIN)/ ./cmd/...

test:
	$(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -l -w .
	-tofu fmt -recursive terraform

# Validate the Nginx config with the upstream hostnames mapped to loopback.
nginx-test:
	@tmp=$$(mktemp -d); mkdir -p $$tmp/conf.d; \
	sed -E 's/(edge[0-9]+):8080/127.0.0.1:8080/' nginx/nginx.conf | sed "s#pid /tmp/nginx.pid#pid $$tmp/nginx.pid#" > $$tmp/nginx.conf; \
	cp "$$(dirname $$(dirname $$(readlink -f $$(command -v nginx))))/conf/mime.types" $$tmp/ 2>/dev/null || cp /etc/nginx/mime.types $$tmp/; \
	nginx -t -p $$tmp -c $$tmp/nginx.conf -e $$tmp/error.log; rc=$$?; rm -rf $$tmp; exit $$rc

tf-validate:
	cd terraform/envs/prod && tofu init -backend=false -input=false >/dev/null && tofu validate

# Run the full local stack without Docker: 4 backends, the edge, and the DNS server.
run-local: build
	./scripts/run-local.sh

clean:
	rm -rf $(BIN)
