.PHONY: setup run build test certs apikey keys docker-build up down logs

# Uses certs/ automatically (HTTPS); creates the dev cert first if missing.
run: certs
	go run ./cmd/api

# Fetch plugs from the Tuya cloud, find them on the LAN and write .env
setup:
	go run ./cmd/tuyasetup

build:
	go build -o bin/api ./cmd/api

test:
	go test ./...

# Self-signed certificate for localhost (development only). Valid 1 year.
certs: certs/cert.pem

certs/cert.pem:
	mkdir -p certs
	openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
		-keyout certs/key.pem -out certs/cert.pem \
		-subj "/CN=localhost" \
		-addext "subjectAltName=DNS:localhost,IP:127.0.0.1"
	# Readable by the container's non-root user. Dev cert only – never do this with a real key.
	chmod 644 certs/key.pem

# make apikey NAME=client-a
apikey:
	@test -n "$(NAME)" || (echo "Användning: make apikey NAME=<namn>"; exit 1)
	go run ./cmd/apikey create -name "$(NAME)"

keys:
	go run ./cmd/apikey list

docker-build:
	docker build -t go_api:latest .

up: certs
	docker compose up --build -d

down:
	docker compose down

logs:
	docker compose logs -f api
