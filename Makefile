SHELL := /bin/sh
.DEFAULT_GOAL := build

GO ?= go
GOFMT ?= gofmt
NODE ?= node
BREW ?= brew
VERSION ?=
OUTPUT ?= bin/agenta
TAG ?=
HOSTS ?=
TARGET ?=
CHANNEL := $(or $(VERSION),local)
ifeq ($(CHANNEL),local)
BUILD_VERSION = $(or $(shell sh scripts/local-version.sh),$(error Cannot determine local version))
else
BUILD_VERSION = $(VERSION)
endif

# Quote settings in recipes without exporting defaults to nested Make calls.
shell-quote = '$(subst ','"'"',$(1))'

.PHONY: build install update switch uninstall plugin fmt-check vet test e2e check release clean help

build:
	@mkdir -p -- "$$(dirname -- $(call shell-quote,$(OUTPUT)))"
	$(GO) build -trimpath -ldflags $(call shell-quote,-X=main.version=$(BUILD_VERSION)) -o $(call shell-quote,$(OUTPUT)) ./cmd/agenta

install update switch:
	@case $(call shell-quote,$(CHANNEL)) in local|stable|head) ;; *) echo 'VERSION must be local, stable or head' >&2; exit 2 ;; esac
ifeq ($(CHANNEL),local)
	@if test "$@" != switch; then $(MAKE) build; fi
endif
	@HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_INSTALLED_DEPENDENTS_CHECK=1 \
		$(BREW) ruby scripts/homebrew.rb $@ $(call shell-quote,$(CHANNEL)) $(call shell-quote,$(OUTPUT))

uninstall:
	$(BREW) uninstall tenfyzhong/tap/agenta

plugin:
	$(NODE) scripts/plugin-source.mjs
	$(MAKE) build
	AGENTA_PLUGIN_SOURCE=checkout $(call shell-quote,$(OUTPUT)) install $(foreach host,$(HOSTS),$(call shell-quote,$(host)))

fmt-check:
	@set -eu; \
	unformatted=$$($(GOFMT) -l plugins.go cmd internal); \
	if [ -n "$$unformatted" ]; then \
		printf 'Run gofmt on the following files\n%s\n' "$$unformatted" >&2; \
		exit 1; \
	fi

vet:
	$(GO) vet ./...

test:
	$(GO) test -race ./...
	$(NODE) --test internal/adapter/extensions/lifecycle_test.mjs scripts/tests/*.test.mjs

e2e:
	$(GO) build -o /dev/null ./cmd/agenta
	$(GO) test -count=1 -v -run '^Test(CollaborationEndToEnd|DaemonAutoUpgrade|DaemonDevRebuild|DetachedDaemonAndOwnerStop|PlanLifecycleThroughCLI|RexFixture.*EndToEnd|InstallDesktopClients)$$' ./cmd/agenta

check: fmt-check vet test

release:
	TAG=$(call shell-quote,$(TAG)) TARGET=$(call shell-quote,$(TARGET)) $(NODE) scripts/package.mjs

clean:
	rm -f -- bin/agenta
	rm -rf -- dist

help:
	@printf '%s\n' \
		'make build        Build bin/agenta (override with OUTPUT and VERSION)' \
		'make install      Build and install a local Homebrew keg' \
		'make update       Install and link the selected version' \
		'make switch       Link an installed keg without building or downloading' \
		'                  Set VERSION=local (default), stable or head' \
		'make uninstall    Remove the Homebrew installation' \
		'make plugin       Install host plugins from this branch (optional HOSTS)' \
		'make check        Check formatting, run go vet, and run tests' \
		'make e2e          Run end-to-end tests with local Rex and Codex fixtures' \
		'make release TAG=v1.2.3  Package archives (optional TARGET=linux-amd64)' \
		'make clean        Remove bin/agenta and dist/'
