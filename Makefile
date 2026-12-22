# The desktop client draws with OpenGL; novulkan skips Gio's Vulkan backend
# (it needs the Vulkan headers to build and gains nothing here).
DESKTOP_TAGS := novulkan

.PHONY: generate web watch test desktop desktop-build clean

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

desktop:
	go run -tags $(DESKTOP_TAGS) ./desktop

desktop-build:
	go build -tags $(DESKTOP_TAGS) -trimpath -ldflags='-s -w' -o desktop/build/bin/goaler ./desktop
	@echo "-> desktop/build/bin/goaler"

clean:
	rm -rf desktop/build/bin goaler.db* blobs
