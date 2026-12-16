# CueLABS™ standard Makefile — compose-driven local development + terraform deploy.
# Run `make help` to list targets.
.DEFAULT_GOAL := help

DEPS ?= postgres clickhouse kafka kafka-init redis seaweedfs otel-collector probe
.PHONY: help up down build rebuild logs ps restart clean mobile-goldens tf-init tf-plan tf-apply tf-destroy \
        deps-up run-common run-query run-observability run-analytics run-web run-web-mock \
        check-dd-version check-env-reads test-env-reads-check verify verify-common verify-query verify-observability verify-analytics verify-probe verify-web test-web-e2e

help: ## List available targets
	@grep -E '^[a-zA-Z_-]+:.*## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN{FS=":.*## "};{printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'

up: ## Build and start the full stack (detached)
	docker compose up --build -d

down: ## Stop and remove the stack
	docker compose down

build: ## Build all service images
	docker compose build

rebuild: ## Rebuild images from scratch (no cache)
	docker compose build --no-cache

logs: ## Follow logs from all services
	docker compose logs -f

ps: ## Show service status
	docker compose ps

restart: ## Restart all services
	docker compose restart

clean: ## Stop the stack and remove volumes + orphans
	docker compose down -v --remove-orphans

check-env-reads: ## Fail (exit 3) when a service reads an env name deploy/service-env-reads.json does not list
	@python3 scripts/check-env-reads.py

test-env-reads-check: ## Plant an env read, then require the check to fail on it
	@python3 scripts/check-env-reads.py --self-test

check-dd-version: ## Fail when a workflow's gcloud run deploy does not set DD_VERSION
	./scripts/check-dd-version.sh

mobile-goldens: ## Regenerate mobile CI goldens on Linux when mobile is implemented
	@test -x mobile/flutter/tool/update_goldens.sh || (echo "mobile-goldens is unavailable until mobile/flutter/tool/update_goldens.sh exists" >&2; exit 2)
	cd mobile/flutter && ./tool/update_goldens.sh

tf-init: ## Init terraform (deploy/terraform)
	terraform -chdir=deploy/terraform init

tf-plan: tf-init ## Preview the Kubernetes deployment
	terraform -chdir=deploy/terraform plan

tf-apply: tf-init ## Deploy the helm chart to the kubeconfig cluster
	terraform -chdir=deploy/terraform apply

tf-destroy: ## Tear down the deployed release
	terraform -chdir=deploy/terraform destroy

deps-up: ## Start only the stores, the collector and the probe detached from compose
	docker compose up -d $(DEPS)

api/%/.env:
	cp api/$*/.env.example $@

run-common: api/common/.env ## Run api/common natively
	cd api/common && go run ./cmd/server

run-query: ## Run api/query natively (reads its environment from the shell)
	cd api/query && go run ./cmd/server

run-observability: api/observability/.env ## Run api/observability natively
	cd api/observability && npm install && npm run dev

run-analytics: api/analytics/.env ## Run api/analytics natively on :8082
	cd api/analytics && pip install -r requirements.txt && uvicorn app.main:app --port 8082

run-web: ## Run the web app natively on :3000
	cd web && npm install && npm run dev

run-web-mock: ## Run the web app in TEST_MODE
	cd web && npm install && NEXT_PUBLIC_TEST_MODE=true npm run dev

verify: verify-common verify-query verify-observability verify-analytics verify-probe verify-web ## Run every unit's tests

verify-common: ## Test api/common (needs TEST_DATABASE_URL)
	cd api/common && go test ./...

verify-query: ## Test api/query
	cd api/query && go test ./...

verify-observability: ## Test api/observability
	cd api/observability && npm test

verify-analytics: ## Test api/analytics
	cd api/analytics && pytest

verify-probe: ## Test functions/probe
	cd functions/probe && pytest

verify-web: ## Test the web app
	cd web && npm test

test-web-e2e: ## Run the web end-to-end suite
	cd web && npm run test:e2e
