.PHONY: test race vet build docker-build release-candidate publish-candidate security-scan production-rollout-plan production-evidence registry-image-check production-audit production-handoff smoke e2e p0-p1-regression load pressure live-load local-live-load platform-readiness platform-readiness-strict platform-shared-rest-smoke live-regression local-live-regression production-signoff production-signoff-local native-shared-soak-compare native-conformance upstream-fixture-conformance upstream-source-conformance upstream-spec-http-diff upstream-v12-compat upstream-conformance-audit upstream-wai-conformance upstream-wai-conformance-full upstream-wai-conformance-full-build upstream-wai-conformance-full-local upstream-wai-conformance-full-local-smoke conformance container-smoke verify open-source-check clean-generated clean

BIN := bin/shared-rest
IMAGE := shared-rest:local

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/shared-rest

docker-build:
	docker build -t $(IMAGE) .

release-candidate:
	./scripts/release-candidate.sh

publish-candidate:
	./scripts/publish-candidate.sh

security-scan:
	./scripts/security-scan.sh

production-rollout-plan:
	./scripts/production-rollout-plan.sh

production-evidence:
	./scripts/production-evidence-collect.sh

registry-image-check:
	./scripts/registry-image-check.sh

production-audit:
	./scripts/production-completion-audit.sh

production-handoff:
	./scripts/production-handoff.sh

smoke: build
	./scripts/local-smoke.sh

e2e: build
	./scripts/local-postgres-e2e.sh

p0-p1-regression:
	./scripts/local-p0-p1-regression.sh

load: build
	./scripts/local-load.sh

pressure: build
	REQUESTS=$${REQUESTS:-2400} CONCURRENCY=$${CONCURRENCY:-64} P95_MAX_SECONDS=$${P95_MAX_SECONDS:-2.0} P99_MAX_SECONDS=$${P99_MAX_SECONDS:-5.0} ./scripts/local-load.sh

live-load:
	./scripts/live-load.sh

local-live-load: build
	RUN_LIVE_LOAD=true ./scripts/local-live-regression.sh

platform-readiness:
	./scripts/platform-readiness-check.sh

platform-readiness-strict:
	STRICT=true ./scripts/platform-readiness-check.sh

platform-shared-rest-smoke:
	./scripts/platform-shared-rest-smoke.sh

live-regression:
	OUTPUT=$${OUTPUT:-tmp/live-regression-prod.txt} ./scripts/live-data-plane-regression.sh

local-live-regression: build
	./scripts/local-live-regression.sh

production-signoff:
	./scripts/production-signoff.sh

production-signoff-local:
	MODE=local ./scripts/production-signoff.sh

native-shared-soak-compare:
	./scripts/native-shared-soak-compare.sh

native-conformance: build
	./scripts/native-conformance.sh

upstream-fixture-conformance: build
	./scripts/upstream-fixture-conformance.sh

upstream-source-conformance: build
	UPSTREAM_SPEC_HTTP_DIFF=true UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_DIFF=false UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_SOURCE_DIFF=true UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_SKIPPED=true UPSTREAM_SPEC_HTTP_DIFF_REQUIRE_SOURCE_EXPECTATIONS_FOR_ALL=true UPSTREAM_SPEC_HTTP_DIFF_MIN_SOURCE_EXPECTATIONS=510 UPSTREAM_SPEC_HTTP_INCLUDE_SIDE_EFFECTS=true ./scripts/upstream-fixture-conformance.sh

upstream-spec-http-diff: build
	UPSTREAM_SPEC_HTTP_DIFF=true ./scripts/upstream-fixture-conformance.sh

upstream-v12-compat: build
	POSTGREST_COMPAT_PROFILE=v12 SHARED_APP_SETTINGS= UPSTREAM_SPEC_HTTP_DIFF=true UPSTREAM_SPEC_HTTP_DIFF_ONLY=true UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_DIFF=true UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_SOURCE_DIFF=false UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_SKIPPED=true UPSTREAM_SPEC_HTTP_DIFF_REQUIRE_SOURCE_EXPECTATIONS_FOR_ALL=true UPSTREAM_SPEC_HTTP_DIFF_MIN_SOURCE_EXPECTATIONS=510 UPSTREAM_SPEC_HTTP_INCLUDE_SIDE_EFFECTS=true UPSTREAM_SPEC_HTTP_DIFF_REPORT=upstream-v12-compat-report.json ./scripts/upstream-fixture-conformance.sh

upstream-conformance-audit:
	./scripts/upstream-conformance-audit.sh

upstream-wai-conformance:
	./scripts/upstream-wai-conformance.sh

upstream-wai-conformance-full:
	./scripts/upstream-wai-conformance.sh --scope full

upstream-wai-conformance-full-build:
	./scripts/upstream-wai-conformance.sh --scope full --build-only

upstream-wai-conformance-full-local:
	./scripts/upstream-wai-full-local.sh

upstream-wai-conformance-full-local-smoke:
	./scripts/upstream-wai-full-local.sh --smoke-only

conformance: native-conformance upstream-source-conformance upstream-conformance-audit

container-smoke: docker-build
	IMAGE=$(IMAGE) ./scripts/container-smoke.sh

verify: test race vet smoke e2e load container-smoke

open-source-check:
	./scripts/open-source-check.sh

clean-generated:
	rm -rf bin dist tmp coverage.out
	find . -type d -name __pycache__ -prune -exec rm -rf {} +
	find . -type f \( -name '*.pyc' -o -name '*.pyo' \) -delete

clean: clean-generated
