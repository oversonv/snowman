# QUAL-13: local entrypoints mirroring CI (.github/workflows/ci.yml) so a
# contributor runs the same gates CI runs, without reading ci.yml first.
# Keep these commands in sync with ci.yml when a gate changes there.
#
# Targets:
#   make check         hard gates bundled in CI's test/vuln jobs:
#                      test (with coverage floor) + vet + fmt-check + vuln
#   make test          go test with coverprofile + coverage floor (CI test job)
#   make cover         same run, printing the per-function coverage report
#   make vet           go vet ./...
#   make fmt-check     gofmt check over git-tracked .go files (CI test job)
#   make lint          pinned staticcheck (CI lint job). INFORMATIONAL in CI
#                      (continue-on-error, known backlog in ci.yml); locally
#                      this target reports the same findings and exits
#                      non-zero if any exist -- `make check` excludes it for
#                      exactly the reason CI does.
#   make vuln          pinned govulncheck (CI vuln job, hard gate)
#   make race          go test -race (CI race job; linux/amd64 + CGO)
#   make fuzz          10s fuzz smoke x3 (CI fuzz job)
#   make check-release scripts/check-release-version.sh without a tag
#                      (snowman.json vs README badge; QUAL-06)
#   make floor-check   scripts/check-go120-floor.sh (QUAL-07): fail fast on
#                      post-Go-1.20 stdlib packages/symbols, which a newer
#                      local toolchain silently accepts. Run it before
#                      pushing; CI's 1.20.x legs remain the authoritative
#                      floor check. Deliberately not part of `check` above
#                      (existing targets unchanged); run it explicitly.
#
# Platform honesty: race and fuzz are unsupported on android/arm64 (the dev
# device). Those targets print an explicit SKIP line there instead of
# silently passing. Toolchain notes mirror ci.yml: staticcheck@v0.8.2 needs
# Go >= 1.26 and govulncheck@v1.2.0 needs Go >= 1.25 for the *tool* (go run
# fetches a newer toolchain automatically under GOTOOLCHAIN=auto); shipped
# and tested code stays on the go 1.20 floor in go.mod, guarded locally by
# `make floor-check` and in CI by the 1.20.x legs plus the latest-Go leg
# (QUAL-07; see scripts/check-go120-floor.sh).

COVERAGE_MIN ?= 42.0

.PHONY: all check test cover vet fmt-check lint vuln race fuzz check-release floor-check

all: check

check: test vet fmt-check vuln

test:
	go test -coverprofile=cover.out ./...
	total=$$(go tool cover -func=cover.out | awk '/^total:/ { gsub("%", "", $$3); print $$3 }'); \
	echo "Total coverage: $$total% (minimum: $(COVERAGE_MIN)%)"; \
	awk -v total="$$total" -v min="$(COVERAGE_MIN)" \
	  'BEGIN { if (total + 0 < min + 0) { print "FAIL: coverage " total "% is below minimum " min "%"; exit 1 } }'

cover: test
	go tool cover -func=cover.out

vet:
	go vet ./...

fmt-check:
	if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then \
	  test -z "$$(gofmt -l $$(git ls-files '*.go'))" || { gofmt -l $$(git ls-files '*.go'); echo "FAIL: gofmt (run: gofmt -w <files above>)"; exit 1; }; \
	else \
	  test -z "$$(gofmt -l .)" || { gofmt -l .; echo "FAIL: gofmt (run: gofmt -w <files above>)"; exit 1; }; \
	fi

lint:
	go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.2.0 ./...

race:
	@case "$$(go env GOOS)" in \
	android) echo "SKIP race: -race is unsupported on android (needs linux/amd64 + CGO; see CI race job) -- not run locally, not passed silently" ;; \
	*) CGO_ENABLED=1 go test -race ./... ;; \
	esac

fuzz:
	@case "$$(go env GOOS)" in \
	android) echo "SKIP fuzz: go test -fuzz is unsupported on android (see CI fuzz job); seed corpus still runs under make test" ;; \
	*) go test -run '^$$' -fuzz '^FuzzTomlParse$$' -fuzztime=10s ./internal/toml/ && \
	    go test -run '^$$' -fuzz '^FuzzParseSettingsTOML' -fuzztime=10s ./internal/settingsformat/ && \
	    go test -run '^$$' -fuzz '^FuzzParseProfileTOML' -fuzztime=10s ./internal/settingsformat/ ;; \
	esac

check-release:
	sh scripts/check-release-version.sh

floor-check:
	sh scripts/check-go120-floor.sh
