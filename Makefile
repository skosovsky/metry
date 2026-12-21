export GOWORK := off
# Keep partial find output out of both verification and the release inventory.
define discover_modules
paths=$$(find . -type d \( -name '.*' ! -name '.' -o -name vendor \) -prune -o -name go.mod -print) && \
	printf '%s\n' "$$paths" | while IFS= read -r path; do \
		test -f "$$path" && test ! -L "$$path" || exit 1; \
		case "$$path" in ./go.mod) echo . ;; \
			./*/go.mod) dir=$${path%/go.mod}; dir=$${dir#./}; \
				case "$$dir" in *[!A-Za-z0-9_/-]*) exit 1 ;; esac; printf '%s\n' "$$dir" ;; \
			*) exit 1 ;; esac; \
	done || echo :error:
endef
discovered := $(shell $(discover_modules))
ifneq ($(filter :error:,$(discovered)),)
$(error module discovery failed)
endif
ifeq ($(filter .,$(discovered)),)
$(error module discovery failed to find root)
endif
MODULES := $(sort $(discovered))

.PHONY: test test-integration test-e2e test-live cover bench fuzz
.PHONY: lint fix modules vuln release-abandon
.PHONY: release-patch release release-inspect release-resume release-finish

test test-integration test-e2e test-live:
	@case "$@" in \
	  test) tag='' prefix='' ;; test-integration) tag=integration prefix=TestIntegration ;; \
	  test-e2e) tag=e2e prefix=TestE2E ;; test-live) tag=live prefix=TestLive ;; \
	esac; \
	for module in $(MODULES); do \
		echo "[$@] $$module"; \
		(cd "$$module" && python3 "$(CURDIR)/scripts/profile.py" "$$tag" "$$prefix") || exit $$?; \
	done

vuln:
	@go version -m "$$(command -v govulncheck)" | awk '$$1=="mod" && $$2=="golang.org/x/vuln" && $$3=="v1.11.0"{ok=1} END{exit !ok}'
	@report=$$(govulncheck -db https://vuln.go.dev -version) || exit $$?; \
	printf '%s\n' "$$report"; \
	printf '%s\n' "$$report" | grep -q '^DB updated: [0-9]' || { echo 'Database timestamp unavailable' >&2; exit 1; }; \
	status=0; \
	for module in $(MODULES); do \
		echo "[vuln] $$module"; \
		(cd "$$module" && govulncheck -db https://vuln.go.dev ./...) || status=$$?; \
	done; exit $$status

release-abandon:
	@./scripts/release.sh abandon

# Discover names for every profile and verify results in each module.
cover bench fuzz:
	@for module in $(MODULES); do \
		echo "[$@] $$module"; \
		(cd "$$module" && python3 "$(CURDIR)/scripts/profile.py" "$@" "") || exit $$?; \
	done

# Check formatting and lint without modifying files.
lint:
	@golangci-lint config verify
	@for module in $(MODULES); do \
		printf '\n[lint] %s\n' "$$module"; \
		(cd "$$module" && golangci-lint fmt --diff && golangci-lint run --allow-serial-runners ./...) || exit $$?; \
	done

# Apply Go fixes, formatting and automatic lint fixes.
fix:
	@for module in $(MODULES); do \
		printf '\n[fix] %s\n' "$$module"; \
		(cd "$$module" && go fix ./... && golangci-lint fmt && golangci-lint run --fix ./...) || exit $$?; \
	done

# List all discovered modules used by tests and releases.
modules:
	@printf '%s\n' $(MODULES)

# Prepare and publish the next patch release after confirmation.
release-patch:
	@./scripts/release.sh patch '$(RELEASE_SOURCE)'

# Prepare a breaking release; v2+ requires an import-path migration.
release:
	@./scripts/release.sh break '$(RELEASE_SOURCE)'

# Inspect the saved release and remote refs.
release-inspect:
	@./scripts/release.sh inspect

# Resume the saved release without changing its version or candidate.
release-resume:
	@./scripts/release.sh resume

# Archive a successfully published and verified release.
release-finish:
	@./scripts/release.sh finish

# setup installs tools in this checkout only. Keep paths absolute for submodules.
export PATH := $(CURDIR)/.tools/bin:$(CURDIR)/.tools/go/bin:$(PATH)

.PHONY: setup build vet fmt check run
setup:
	@bash scripts/setup.sh

build vet:
	@for module in $(MODULES); do \
		echo "[$@] $$module"; \
		(cd "$$module" && go $@ ./...) || exit $$?; \
	done

fmt:
	@for module in $(MODULES); do \
		(cd "$$module" && golangci-lint fmt ./...) || exit $$?; \
	done

check: build vet lint test

run:
	@go run ./examples/enrich
