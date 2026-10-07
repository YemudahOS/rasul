.DEFAULT_GOAL := build

APP_DIR ?= app/rasul
RASUL_BIN ?= ./bin/rasul
RASUL_ARGS ?=

.PHONY: build build-app build-backend run-prod run-app run-backend

build: build-app build-backend

build-app:
	@echo "Building Rasul dashboard..."
	cd $(APP_DIR) && npm ci && npm run build

build-backend:
	@echo "Building Rasul backend..."
	mkdir -p $(dir $(RASUL_BIN))
	CGO_ENABLED=0 go build -trimpath -o $(RASUL_BIN) .

# Production: Go serves the compiled dashboard and API on the same origin.
# Build artifacts once with `make build` or during the Docker image build.
run-prod:
	@test -f $(APP_DIR)/dist/index.html || { echo "Dashboard missing: run make build-app first."; exit 1; }
	@test -x $(RASUL_BIN) || { echo "Backend missing: run make build-backend first."; exit 1; }
	@echo "Starting Rasul and its dashboard..."
	exec $(RASUL_BIN) $(RASUL_ARGS)

# Optional development frontend. Run the backend in another terminal.
run-app:
	cd $(APP_DIR) && npm ci && npm run dev -- --host 0.0.0.0

run-backend:
	exec $(RASUL_BIN) $(RASUL_ARGS)
