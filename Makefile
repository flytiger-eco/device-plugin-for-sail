# device-plugin-for-sail image build/push.
IMG ?= ghcr.io/flytiger-eco/device-plugin-for-sail
VERSION ?= v1.0.0
TAG ?= $(VERSION)

.PHONY: build
build:
	docker build --rm -t $(IMG):$(TAG) .

.PHONY: push
push:
	docker push $(IMG):$(TAG)
