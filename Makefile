.PHONY: build test vet addon-bundle dist

build:
	CGO_ENABLED=0 go build -o bin/packshare-server ./cmd/packshare-server

test:
	go test ./...

vet:
	go vet ./...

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
