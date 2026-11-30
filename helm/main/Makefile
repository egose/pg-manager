SHELL := /usr/bin/env bash

NAME := pg-manager
NAMESPACE ?= default
IMAGE_TAG ?=
VALUES_FILE ?=

VALUES_ARGS = $(if $(VALUES_FILE),--values "$(VALUES_FILE)") $(if $(IMAGE_TAG),--set-string image.tag="$(IMAGE_TAG)")
RELEASE_ARGS = "$(NAME)" . --namespace "$(NAMESPACE)" $(VALUES_ARGS)

.PHONY: help install upgrade lint uninstall template

help:
	@echo "Targets: install, upgrade, lint, uninstall, template"
	@echo "Overrides: NAME, NAMESPACE, IMAGE_TAG, VALUES_FILE"

install:
	helm install $(RELEASE_ARGS) --wait

upgrade:
	helm upgrade --install $(RELEASE_ARGS) --wait

lint:
	helm lint --strict . --namespace "$(NAMESPACE)" $(VALUES_ARGS)

uninstall:
	helm uninstall "$(NAME)" --namespace "$(NAMESPACE)"

template:
	@helm template $(RELEASE_ARGS)
