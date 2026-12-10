WAILS := $(shell go env GOPATH)/bin/wails
# Arch/most current distros ship webkit2gtk-4.1; drop the tag if you only have 4.0.
DESKTOP_TAGS := webkit2_41

.PHONY: generate web watch test desktop-dev desktop-build clean

generate:
	go tool templ generate

web: generate
	go run ./cmd/web

# Live-reload templ while hacking on the web version (proxy on :7331).
watch:
	go tool templ generate --watch --proxy="http://localhost:8080" --cmd="go run ./cmd/web"

test: generate
	go vet ./...
	go test ./...

desktop-dev: generate
	cd desktop && $(WAILS) dev -tags $(DESKTOP_TAGS)

desktop-build: generate
	cd desktop && $(WAILS) build -tags $(DESKTOP_TAGS) -s
	@echo "-> desktop/build/bin/goaler"

clean:
	rm -rf desktop/build/bin desktop/frontend goaler.db*
