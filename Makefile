SHELL := /bin/bash

KUBECONFIG ?= /etc/rancher/k3s/k3s.yaml
PUBLIC_URL ?= https://moja.brilliantnarlo.com
TOOLKIT_URL ?= https://toolkit.brilliantnarlo.com
MCM_URL ?= https://mcm.brilliantnarlo.com

.PHONY: run
run:
	@valid_password() { local LC_ALL=C; [ "$${#RASUL_PASSWORD}" -ge 16 ]; }; \
	while ! valid_password; do \
		if ! IFS= read -rsp 'AMDTK password (at least 16 characters): ' RASUL_PASSWORD; then \
			printf '\nA password is required to start AMDTK.\n' >&2; \
			exit 1; \
		fi; \
		printf '\n'; \
		if ! valid_password; then printf 'Password is too short. Try again.\n' >&2; fi; \
	done; \
	export RASUL_PASSWORD; \
	exec go run . \
		-role hub \
		-kubeconfig "$(KUBECONFIG)" \
		-public-url "$(PUBLIC_URL)" \
		-toolkit-url "$(TOOLKIT_URL)" \
		-mcm-url "$(MCM_URL)"


install:
	@echo "Installing dependencies..."
	@sudo apt-get update
	@sudo apt-get upgrade -y
	@sudo apt-get install -y golang-go
	@sudo apt-get install -y nginx
	@echo "Dependencies installed."
