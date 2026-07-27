.PHONY: build install uninstall test check deploy clean

# `gh extension install .` symlinks this directory, so `gh media` runs ./gh-media.
# That binary is whatever `go build` last produced: rebuild after every Go change.
build:
	go build -o gh-media .

install: build
	@gh extension list | grep -q '^gh media' \
		|| gh extension install .
	@echo "gh media -> $(CURDIR)/gh-media"

uninstall:
	gh extension remove media

test:
	go test ./...
	go vet ./...
	bun run check

check: test

deploy:
	bun run deploy

clean:
	rm -f gh-media
