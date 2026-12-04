.PHONY: data-up data-down stack-up run test docs

data-up:
	docker compose -f deploy/compose.yaml up -d postgres redis

stack-up:
	docker compose -f deploy/compose.yaml --profile core up -d --build

data-down:
	docker compose -f deploy/compose.yaml --profile core down

run:
	go run ./cmd/core-backend

test:
	go test ./...

# The OpenAPI document (ADR-0102): swag reads the route annotations into
# .openapi-swag/swagger.json, then internal/openapi/cmd/openapi writes
# internal/openapi/openapi.json (served at /v1/openapi.json). CI runs this
# and fails when the committed file differs.
docs:
	go tool swag init --v3.1 --quiet --generalInfo internal/openapi/openapi.go --dir ./ \
		--output .openapi-swag --outputTypes json --parseInternal
	go run ./internal/openapi/cmd/openapi .openapi-swag/swagger.json internal/openapi/openapi.json
	rm -f .openapi-swag/swagger.json
	rmdir .openapi-swag
