GO ?= go
GOFLAGS_BUILD = -trimpath -ldflags "-s -w"

.PHONY: build test vet install feeders clean

build:
	CGO_ENABLED=0 $(GO) build $(GOFLAGS_BUILD) -o build/glance-lab .
	cd collector && CGO_ENABLED=0 $(GO) build $(GOFLAGS_BUILD) -o ../build/glance-lab-collector .

test:
	$(GO) test ./...
	cd collector && $(GO) test ./...

vet:
	$(GO) vet ./...
	cd collector && $(GO) vet ./...

install:
	deploy/install.sh

feeders:
	deploy/install.sh --feeders

clean:
	rm -rf build
