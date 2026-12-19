.PHONY: build run test tidy lint docker

build:
	go build -o bin/gateway ./cmd/gateway

run:
	go run ./cmd/gateway -config config.yaml

test:
	go test ./...

tidy:
	go mod tidy

docker:
	docker compose up --build

smoke:
	curl -sS http://127.0.0.1:8080/v1/chat/completions \
		-H 'Authorization: Bearer sk-gw-dev-0001' \
		-H 'Content-Type: application/json' \
		-d '{"model":"fast","messages":[{"role":"user","content":"hello"}]}'
