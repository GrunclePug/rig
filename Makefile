# rig - shared Linux OS and CLI plumbing library.
# See LICENSE file for copyright and license details.

include config.mk

export CGO_ENABLED = 0

.PHONY: test fmt lint clean

test:
	${GO} test -v ./...

fmt:
	${GO} fmt ./...

lint:
	${GO} vet ./...
	${GO} tool staticcheck ./...

clean:
	rm -rf bin *.out
