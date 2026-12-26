SHELL := /bin/sh
.DEFAULT_GOAL := build

GO ?= go
GOFMT ?= gofmt
NODE ?= node
VERSION ?= dev
OUTPUT ?= bin/agenta
PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin
DESTDIR ?=
TAG ?=
TARGET ?=

# Quote settings in recipes without exporting defaults to nested Make calls.
shell-quote = '$(subst ','"'"',$(1))'

.PHONY: build install update uninstall fmt-check vet test check release clean help

build:
	@mkdir -p -- "$$(dirname -- $(call shell-quote,$(OUTPUT)))"
	$(GO) build -trimpath -ldflags $(call shell-quote,-X=main.version=$(VERSION)) -o $(call shell-quote,$(OUTPUT)) ./cmd/agenta

# An existing symbolic link may belong to another installation.
define check-install-path
	test -n $(call shell-quote,$(BINDIR)) || { echo 'BINDIR must be nonempty' >&2; exit 1; }; \
	directory=$(call shell-quote,$(DESTDIR)$(BINDIR)); \
	destination="$$directory/agenta"; \
	if [ -L "$$destination" ]; then \
		printf 'Refusing to replace or remove a symbolic link at %s\n' "$$destination" >&2; \
		exit 1; \
	fi; \
	if [ -e "$$destination" ] && [ ! -f "$$destination" ]; then \
		printf 'Expected a regular file at %s\n' "$$destination" >&2; \
		exit 1; \
	fi
endef

install: build
	@set -eu; \
	$(check-install-path); \
	mkdir -p -- "$$directory"; \
	temporary=$$(mktemp -- "$$directory/.agenta.XXXXXXXX"); \
	trap 'rm -f -- "$$temporary"' EXIT; \
	install -m 0755 -- $(call shell-quote,$(OUTPUT)) "$$temporary"; \
	mv -f -- "$$temporary" "$$destination"

update: install

uninstall:
	@set -eu; \
	$(check-install-path); \
	rm -f -- "$$destination"

fmt-check:
	@set -eu; \
	unformatted=$$($(GOFMT) -l cmd internal); \
	if [ -n "$$unformatted" ]; then \
		printf 'Run gofmt on the following files\n%s\n' "$$unformatted" >&2; \
		exit 1; \
	fi

vet:
	$(GO) vet ./...

test:
	$(GO) test -race ./...
	$(NODE) --test internal/adapter/extensions/lifecycle_test.mjs scripts/tests/*.test.mjs

check: fmt-check vet test

release:
	TAG=$(call shell-quote,$(TAG)) TARGET=$(call shell-quote,$(TARGET)) $(NODE) scripts/package.mjs

clean:
	rm -f -- bin/agenta
	rm -rf -- dist

help:
	@printf '%s\n' \
		'make build        Build bin/agenta (override with OUTPUT and VERSION)' \
		'make install      Build and install into BINDIR (default ~/.local/bin)' \
		'make update       Rebuild and replace the local installation' \
		'make uninstall    Remove only the installed binary' \
		'make check        Check formatting, run go vet, and run tests' \
		'make release TAG=v1.2.3  Package a release (optional TARGET=linux-amd64)' \
		'make clean        Remove bin/agenta and dist/' \
		'Set PREFIX or BINDIR for a custom install path and DESTDIR for staging.'
