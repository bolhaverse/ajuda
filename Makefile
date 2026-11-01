PACKAGES := https://gitlab.gutocarvalho.net/api/v4/projects/open%2Fbolha-ajuda/packages/generic/bolha-ajuda
HOST ?= kuma-claude

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o bolha-ajuda .

# make deploy V=X.Y.Z-BUILD installs a CI build on the host
deploy:
	test -n "$(V)"
	ssh $(HOST) 'curl -fsSL -o /tmp/bolha-ajuda.new $(PACKAGES)/$(V)/bolha-ajuda && sudo install -m 755 /tmp/bolha-ajuda.new /usr/local/bin/bolha-ajuda && rm /tmp/bolha-ajuda.new && sudo systemctl restart bolha-ajuda && bolha-ajuda -version'

.PHONY: build deploy
