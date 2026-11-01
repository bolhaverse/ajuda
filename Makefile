ARTIFACT := https://gitlab.gutocarvalho.net/api/v4/projects/open%2Fbolha%2Fajuda/jobs/artifacts/main/raw/bolha-ajuda?job=build
HOST ?= kuma-claude

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o bolha-ajuda .

# make deploy installs the latest CI build on the host
deploy:
	ssh $(HOST) "curl -fsSL -o /tmp/bolha-ajuda.new '$(ARTIFACT)' && sudo install -m 755 /tmp/bolha-ajuda.new /usr/local/bin/bolha-ajuda && rm /tmp/bolha-ajuda.new && sudo systemctl restart bolha-ajuda && bolha-ajuda -version"

.PHONY: build deploy
