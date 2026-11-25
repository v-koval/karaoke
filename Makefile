.PHONY: test test-go test-worker test-web up down
up:
	docker compose -f deploy/docker-compose.yml up -d postgres minio
down:
	docker compose -f deploy/docker-compose.yml down
test-go:
	go test ./...
test-worker:
	uv run --locked --directory worker pytest -m "not slow"
test-web:
	cd web && npm test && npm run build
test: test-go test-worker test-web
