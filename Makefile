VERSION := $(shell git describe --tags --always --dirty)

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w -X main.version=$(VERSION)' -o bolha-ajuda .

.PHONY: build
