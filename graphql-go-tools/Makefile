ifeq ($(CI),true)
 FORMAT := github-actions
else
 FORMAT := pkgname
endif

.PHONY: test
test:
	gotestsum -f $(FORMAT) --format-hide-empty-pkg --hide-summary=skipped -- -race ./...

# First we test, then we benchmark. Otherwise we would get noisy output from testing logs.
.PHONY: test-quick
test-quick:
	gotestsum -f $(FORMAT) --format-hide-empty-pkg --hide-summary=skipped -- ./...
	go test -run=^$$ -bench=. -benchtime=1x ./...

# update-fixtures will update all! golden fixtures
.PHONY: update-fixtures
update-fixtures:
	GOLDIE_UPDATE=1 go test -count=1 ./pkg/...

.PHONY: format
format:
	golangci-lint fmt

.PHONY: lint
lint:
	golangci-lint run

.PHONY: lint-fix
lint-fix:
	golangci-lint run --fix

.PHONY: prepare-merge
prepare-merge: format test
