VERSION ?= v0.6.1
IMAGE ?= frp-ingress-controller:$(VERSION)
PLATFORMS ?= linux/amd64,linux/arm64
GOPROXY ?= https://proxy.golang.org,direct
LINT_VALUES = --set-string image.repository=example.com/frp-ingress-controller \
	--set-string domainSuffix=k8s.example.com --set watchNamespaces={demo} \
	--set-string frp.serverAddr=frps.example.com

.PHONY: test test-integration lint build image image-push package

test:
	go test ./...

test-integration:
	@test -n "$$FRP_TEST_BIN_DIR" || { printf '%s\n' 'Set FRP_TEST_BIN_DIR to the directory containing frpc and frps v0.72.0'; exit 1; }
	go test -count=1 -v -run 'TunnelWithRenderedConfig' ./internal/routing

lint:
	go vet ./...
	helm lint ./deploy/chart
	helm lint ./deploy/chart $(LINT_VALUES)
	helm lint ./deploy/chart -f examples/gateways.yaml
	helm lint ./deploy/chart $(LINT_VALUES) --set certificate.certManager.enabled=true \
		--set-string certificate.certManager.issuerRef.name=letsencrypt
	helm lint ./deploy/chart --set-string image.repository=example.com/frp-ingress-controller --set-string domainSuffix=k8s.example.com --set-string frp.serverAddr=frps.example.com --set watchAllNamespaces=true
	helm lint ./deploy/chart $(LINT_VALUES) --set frp.mode=stcp
	helm lint ./deploy/chart -f ./deploy/edge/stcp/helm-values.yaml \
		--set-string image.repository=example.com/frp-ingress-controller

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" -o bin/frp-ingress-controller ./cmd/frp-ingress-controller

image:
	docker build --build-arg "GOPROXY=$(GOPROXY)" -t "$(IMAGE)" .

image-push:
	docker buildx build --platform "$(PLATFORMS)" --build-arg "GOPROXY=$(GOPROXY)" -t "$(IMAGE)" --push .

package:
	mkdir -p dist
	helm package ./deploy/chart --destination dist
