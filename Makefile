.PHONY: build test vet fmt clean

build:
	CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o bin/migrate-check ./cmd/migrate-check

test:
	CGO_ENABLED=1 go test ./...

vet:
	CGO_ENABLED=1 go vet ./...

fmt:
	gofmt -l .

clean:
	rm -rf bin
