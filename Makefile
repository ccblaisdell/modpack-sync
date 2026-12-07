.PHONY: build test vet addon-bundle

build:
	CGO_ENABLED=0 go build -o bin/packshare-server ./cmd/packshare-server

test:
	go test ./...

vet:
	go vet ./...

# Copies the Go source into the add-on folder so the folder is self-contained
# and can be copied to the Pi's /addons as-is.
addon-bundle:
	rm -rf addon/packshare/src
	mkdir -p addon/packshare/src
	cp go.mod addon/packshare/src/
	if [ -f go.sum ]; then cp go.sum addon/packshare/src/; fi
	cp -R cmd internal addon/packshare/src/
