.PHONY: build test vet addon-bundle dist release host

build:
	CGO_ENABLED=0 go build -o bin/packshare-server ./cmd/packshare-server

test:
	go test ./...

vet:
	go vet ./...

# Linux amd64 build of the Minecraft host agent for the host machine (host1).
host:
	mkdir -p dist
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dist/packshare-host-linux-amd64 ./cmd/packshare-host

# Copies the Go source into the add-on folder so the folder is self-contained
# and can be copied to the Pi's /addons as-is.
addon-bundle:
	rm -rf addon/packshare/bin
	mkdir -p addon/packshare/bin
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o addon/packshare/bin/packshare-server-aarch64 ./cmd/packshare-server
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o addon/packshare/bin/packshare-server-amd64 ./cmd/packshare-server

# Release builds of the Pack Share app into dist/ (gitignored), plus the add-on bundle.
# packshare-app.exe is the windowless Windows build that the Startup shortcut runs.
# packshare.exe keeps its console so CLI output still shows.
dist: addon-bundle
	mkdir -p dist
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w" -o dist/packshare.exe ./cmd/packshare
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w -H=windowsgui" -o dist/packshare-app.exe ./cmd/packshare
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "-s -w" -o dist/packshare-darwin-arm64 ./cmd/packshare
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w" -o dist/packshare-darwin-amd64 ./cmd/packshare
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w" -o dist/packshare-linux-amd64 ./cmd/packshare

# Builds every platform with VERSION baked in, signs the manifest with the key in the
# macOS keychain (see tools/release), and publishes a GitHub release that the apps
# pick up by themselves. Usage: make release VERSION=1.0.1
VERSION_PKG = github.com/ccblaisdell/modpack-sync/internal/version
release:
	@test -n "$(VERSION)" || { echo "usage: make release VERSION=1.2.3"; exit 1; }
	rm -rf dist/release && mkdir -p dist/release
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w -X $(VERSION_PKG).Version=$(VERSION)" -o dist/release/packshare-windows-amd64.exe ./cmd/packshare
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w -H=windowsgui -X $(VERSION_PKG).Version=$(VERSION)" -o dist/release/packshare-app-windows-amd64.exe ./cmd/packshare
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "-s -w -X $(VERSION_PKG).Version=$(VERSION)" -o dist/release/packshare-darwin-arm64 ./cmd/packshare
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w -X $(VERSION_PKG).Version=$(VERSION)" -o dist/release/packshare-darwin-amd64 ./cmd/packshare
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w -X $(VERSION_PKG).Version=$(VERSION)" -o dist/release/packshare-linux-amd64 ./cmd/packshare
	go run ./tools/release sign $(VERSION) dist/release
	@if [ -n "$(DRY_RUN)" ]; then echo "dry run: built and signed dist/release, not published"; else \
		gh release create v$(VERSION) dist/release/* --title "Pack Share $(VERSION)" --notes "Pack Share $(VERSION). Installed apps update themselves."; fi
