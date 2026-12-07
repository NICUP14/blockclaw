# BlockClaw: build, test and install targets.
#
# The kernel is one statically linked Go binary: no C toolchain is needed
# and nothing has to be installed next to it.

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X blockclaw/internal/kernel.Version=$(VERSION)
BINARY  := bin/claw

.PHONY: build test test-all test-model debug lint install package

build: ## build bin/claw
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) ./cmd/claw

test: ## unit tests, with the race detector; the output also in logs/
	@tools/test/go-test.sh test -race -short ./...

# Every test run keeps its whole output in logs/ (tools/test/go-test.sh,
# tools/log.sh). test-all shows one line per package, then the failed
# tests: a failing real-Incus test prints its build logs, far more than a
# terminal keeps. internal/kernel alone takes 20 minutes or more.
test-all: ## also the tests that create real Incus instances (needs the incus group); the whole output in logs/
	@tools/test/go-test.sh test-all --brief -race -timeout 90m ./...

# The fast model's helpers against the real model (docs/development.md,
# "Tests against a real model"). systemd unseals the gateway's key for this
# one run, as it does for the service, so it asks for sudo; the tests run
# as you. CASES picks them, such as CASES=TestModelClassifier/approved.
MODEL_KEY      ?= litellm_key
CASES          ?= TestModel
MODEL_PACKAGES := ./internal/evals ./internal/base/memory ./internal/base/jobs

# Its output is kept in logs/, like the host scripts' (tools/log.sh): the
# folder 700, the file 600, as it holds the cases' texts.
TEST_MODEL_LOG := logs/test-model-$(shell date +%Y-%m-%d-%H%M).log

test-model: ## the helpers' judgements against the real model (sudo unseals the gateway key; a few cents)
	@mkdir -p logs && chmod 700 logs && (umask 077 && touch $(TEST_MODEL_LOG))
	sudo systemd-run --quiet --pipe --wait --collect --same-dir --uid=$$(id -u) --gid=$$(id -g) \
		-p ImportCredential=claw.$(MODEL_KEY) \
		-E HOME=$$HOME -E PATH=$$PATH -E CLAW_TEST_MODEL=1 $(if $(CLAW_ETC),-E CLAW_ETC=$(CLAW_ETC)) \
		go test -count=1 -timeout 30m -v -run '$(CASES)' $(MODEL_PACKAGES) 2>&1 | tee -a $(TEST_MODEL_LOG)
	@echo; grep -E '^(SUMMARY|        failed:)' $(TEST_MODEL_LOG) || true
	@echo "logged in $(TEST_MODEL_LOG)"
	@! grep -q '^FAIL' $(TEST_MODEL_LOG)

# What Claw did in the last HOURS, read-only (tools/debug/debug-report.sh).
# The databases are the claw user's, so it asks for sudo; the report is
# printed and kept in logs/.
HOURS ?= 3

debug: ## a report of what Claw did in the last HOURS (default 3; sudo, reads only)
	sudo tools/debug/debug-report.sh $(HOURS)

lint: ## formatting and static checks
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)
	go vet ./...
	bash -n tools/package/*.sh tools/package/scripts/*.sh tools/test/*.sh internal/abilities/*.sh tools/deploy/host-prep.sh tools/deploy/host-update.sh tools/deploy/litellm/run tools/log.sh tools/debug/debug-report.sh blocks/install blocks/uninstall blocks/receipt.sh boxes/*/recipe.sh blocks/*/box/recipe.sh blocks/*/install.sh etc/skills/retention/scripts/retention.sh etc/skills/claw-guide/templates/recipe.sh etc/skills/claw-guide/templates/block/box/recipe.sh etc/skills/claw-guide/templates/block/install.sh

install: build ## set this host up from the freshly built binary (needs sudo)
	sudo $(BINARY) bootstrap

# The .deb and the Arch package, built from this tree into dist/
# (tools/package/nfpm.yaml). PKG_VERSION is the release's version: the
# tag without its v on a tagged commit; after it, the tag, the commits
# since and the commit (0.1.0+3.gabc1234); with no tag, 0.0.0+g<commit>.
# Uncommitted changes add .dirty. The release workflow sets it from the tag.
PKG_VERSION ?= $(shell tools/package/version.sh)

package: ## the .deb and the Arch package of this tree, into dist/
	rm -rf dist && mkdir -p dist
	CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -X blockclaw/internal/kernel.Version=$(PKG_VERSION)' -o dist/claw ./cmd/claw
	tools/package/stage.sh dist/claw dist/stage
	cd tools/package && for packager in deb archlinux; do \
		VERSION=$(PKG_VERSION) go tool nfpm package --config $(CURDIR)/dist/nfpm.yaml --packager $$packager --target $(CURDIR)/dist/ || exit 1; \
	done
	rm -rf dist/stage dist/claw dist/nfpm.yaml
	@ls -l dist/
