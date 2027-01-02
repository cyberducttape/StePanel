APP := stepanel
GO ?= go
LDFLAGS := -s -w -X github.com/cyberducttape/StePanel.Commit=$${GIT_COMMIT:-dev} -X github.com/cyberducttape/StePanel.BuildDate=$$(date -u +%Y-%m-%dT%H:%M:%SZ)

.PHONY: all build build-panel build-cli evaluate test test-race fmt fmt-check vet coverage coverage-check fuzz-smoke api-generate api-check shell-contract-check check recovery-drill mixed-load production-gate audit release-check clean

# The test suite exercises SQLite workers and helper subprocesses. Keep the
# default local targets within a modest process budget so a developer's host
# does not fail before the actual tests run. Override these variables only when
# deliberately testing with more concurrency.
TEST_PARALLELISM ?= 1
TEST_PROCS ?= 2
RACE_PROCS ?= 1
TEST_TIMEOUT ?= 10m
RACE_TIMEOUT ?= 10m

all: check build

build:
	$(MAKE) build-panel
	$(GO) build -trimpath -o stepanel-root ./cmd/stepanel-root
	$(MAKE) build-cli

build-cli:
	$(GO) build -trimpath -o stepanelctl ./cmd/stepanelctl

build-panel:
	$(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(APP) ./cmd/stepanel

# A no-host-mutation, loopback-only UI evaluation. This mode has no login and
# must never be used for customer data or exposed beyond the local machine.
evaluate:
	bash scripts/evaluate-local.sh

test:
	GOMAXPROCS=$(TEST_PROCS) $(GO) test -p $(TEST_PARALLELISM) -timeout $(TEST_TIMEOUT) ./...

test-race:
	GOMAXPROCS=$(RACE_PROCS) GO_RACE_PACKAGE_TIMEOUT=$(RACE_TIMEOUT) bash scripts/run-race-tests.sh

fmt:
	$(GO) fmt ./...

fmt-check:
	@test -z "$$($(GO)fmt -l .)"

coverage:
	GOMAXPROCS=$(TEST_PROCS) $(GO) test -p $(TEST_PARALLELISM) -timeout $(TEST_TIMEOUT) ./... -coverprofile=coverage.out -covermode=atomic

coverage-check: coverage
	bash scripts/check-coverage.sh coverage.out

fuzz-smoke:
	GOMAXPROCS=1 GOFLAGS=-p=1 $(GO) test -run=^$$ -fuzz=FuzzSafeUser -fuzztime=10s .
	GOMAXPROCS=1 GOFLAGS=-p=1 $(GO) test -run=^$$ -fuzz=FuzzValidBackupName -fuzztime=10s .
	GOMAXPROCS=1 GOFLAGS=-p=1 $(GO) test -run=^$$ -fuzz=FuzzManagedDatabaseIdentifier -fuzztime=10s .
	GOMAXPROCS=1 GOFLAGS=-p=1 $(GO) test -run=^$$ -fuzz=FuzzValidateRequest -fuzztime=10s ./internal/rootbroker
	GOMAXPROCS=1 GOFLAGS=-p=1 $(GO) test -run=^$$ -fuzz=FuzzValidateFilePath -fuzztime=10s ./internal/rootbroker

vet:
	$(GO) vet ./...

api-generate:
	python3 scripts/generate-api-artifacts.py

api-check:
	python3 scripts/generate-api-artifacts.py --check

shell-contract-check:
	python3 scripts/test-capacity-profile-selinux.py
	python3 deploy/lab/test_project_quota_report.py
	bash scripts/test-install-journal.sh
	bash scripts/test-install-apache-selinux-labels.sh
	bash scripts/test-apache-reload-liveness.sh
	bash scripts/test-helper-failed-listings.sh
	bash scripts/test-helper-rollback-labels.sh
	bash scripts/test-caddy-view-namespace-policy.sh
	bash scripts/test-caddy-stopped-migration-and-cleanup.sh
	bash scripts/test-caddy-mount-lifecycle-failures.sh
	bash scripts/test-apache-config-scan.sh
	bash scripts/test-caddy-route-rollback.sh
	bash -n deploy/integrations/stepanel-apache-lifecycle.sh deploy/integrations/stepanel-apache-reload deploy/integrations/stepanel-vhostctl deploy/integrations/stepanel-proxyctl deploy/integrations/stepanel-certbot
	bash scripts/test-upgrade-scheduled-backup.sh
	bash scripts/test-task-apply-publication-order.sh
	bash scripts/test-task-apply-transient-retry.sh
	bash scripts/test-task-disable-failures.sh
	bash scripts/test-install-appctl-preflight.sh
	bash scripts/test-appctl-delete-transaction.sh
	bash scripts/test-install-caddy-home-isolation.sh
	bash scripts/test-caddy-service-run.sh
	bash scripts/test-upgrade-login-diagnostics.sh
	python3 scripts/test_install_state.py
	bash scripts/test-lab-credentials.sh
	bash -n deploy/integrations/stepanel-appctl
	bash -n deploy/lab/test-credentials.sh deploy/lab/install-smoke.sh deploy/lab/site-package-cgroup-smoke.sh deploy/lab/upgrade-vm.sh deploy/lab/local-kvm-certification.sh
	python3 scripts/test-filectl-revisions.py
	bash scripts/test-site-package-cgroups.sh
	bash scripts/test-node-runtime-resolution.sh
	bash scripts/test-appctl-unit-ownership.sh
	bash scripts/test-userctl-interrupted-creation.sh
	bash scripts/test-env-exec.sh
	bash scripts/test-install-support-tier.sh
	bash scripts/test-install-cache-flags.sh
	bash scripts/test-install-guided-preflight-order.sh
	bash scripts/test-install-doctor.sh
	bash scripts/test-install-offsite-preflight.sh
	bash scripts/test-install-host-inventory.sh
	bash scripts/test-install-service-activation.sh
	bash scripts/test-install-service-quiescence.sh
	bash scripts/test-install-tenant-egress.sh
	bash scripts/test-driftctl.sh
	bash scripts/test-publish-slice.sh
	bash scripts/test-install-change-plan.sh
	bash scripts/test-install-db-admin-caddy.sh
	bash scripts/test-install-confirm-plan.sh
	bash scripts/test-prebuilt-binaries.sh
	bash scripts/test-enable-quotas.sh
	bash scripts/test-install-build-preflight.sh
	bash scripts/test-install-systemd-preflight.sh
	bash scripts/test-install-quota-preflight.sh
	bash scripts/test-install-package-preflight.sh
	bash scripts/test-install-database-version-preflight.sh
	bash -n scripts/install-guided.sh scripts/install-host-preflight.sh scripts/test-install-guided-preflight-order.sh scripts/test-install-doctor.sh scripts/test-install-offsite-preflight.sh scripts/test-install-guided.sh scripts/test-install-cache-flags.sh scripts/go-toolchain.sh scripts/evaluate-local.sh
	bash scripts/test-install-guided.sh
	bash scripts/test-evaluation-bootstrap.sh
	bash scripts/test-install-env-file.sh
	bash scripts/test-install-guided-settings.sh
	bash scripts/test-install-first-login.sh
	bash scripts/test-evaluation-entrypoint.sh
	bash -n scripts/get-stepanel.sh scripts/enable-quotas.sh deploy/integrations/install-wp-cli.sh scripts/evaluation-lock.sh scripts/run-race-tests.sh scripts/evaluate.sh
	bash scripts/test-get-stepanel.sh
	bash scripts/test-bootstrap-doctor.sh
	bash scripts/test-install-leftovers.sh

check: fmt-check api-check shell-contract-check vet test

recovery-drill:
	bash deploy/lab/run-recovery-drills.sh "$${RECOVERY_DRILL_OUTPUT:-/tmp/stepanel-recovery-drills.md}"

mixed-load: build
	bash scripts/e2e-mixed-load-test.sh ./$(APP)

production-gate:
	bash scripts/production-gate.sh

audit: fmt-check vet test test-race recovery-drill release-check

release-check:
	./scripts/check-release.sh

clean:
	rm -f $(APP) stepanel-root stepanelctl coverage.out
