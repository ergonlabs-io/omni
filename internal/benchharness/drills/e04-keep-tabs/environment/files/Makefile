PKG := ./...

build:
	go build $(PKG)

test:
	go vet $(PKG)
	go test -count=1 $(PKG)

clean:
	rm -rf bin
