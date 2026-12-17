BINARY_NAME := psi-iocost-tuner
CMD_PATH    := ./cmd/tuner
BIN_DIR     := ./bin
BPF_DIR     := ./bpf
GEN_DIR     := ./internal/bpf

GOPATH      := $(shell go env GOPATH)
BPF2GO      := $(GOPATH)/bin/bpf2go
ARCH        := $(shell uname -m | sed 's/x86_64/x86/' | sed 's/aarch64/arm64/')
CFLAGS      := -O2 -g -Wall -Werror -D__TARGET_ARCH_$(ARCH)
BPFTOOL     := /usr/sbin/bpftool

.PHONY: all deps vmlinux generate build clean test

all: build

deps:
	go mod tidy
	go install github.com/cilium/ebpf/cmd/bpf2go

vmlinux:
	@if [ ! -f $(BPF_DIR)/vmlinux.h ]; then \
		echo "Generating vmlinux.h from /sys/kernel/btf/vmlinux..."; \
		$(BPFTOOL) btf dump file /sys/kernel/btf/vmlinux format c > $(BPF_DIR)/vmlinux.h; \
		echo "vmlinux.h is $$(wc -l $(BPF_DIR)/vmlinux.h )"; \
	fi

generate: deps vmlinux
	cd $(GEN_DIR) && $(BPF2GO) -go-package bpf -cc clang -cflags "$(CFLAGS)" -target bpfel iolatency ../../$(BPF_DIR)/iolatency.c -- -I../../$(BPF_DIR)

build: generate
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -ldflags="-s -w" -o $(BIN_DIR)/$(BINARY_NAME) $(CMD_PATH)
	@echo "Build successful: $(BIN_DIR)/$(BINARY_NAME)"

test:
	go test -v ./...

clean:
	rm -rf $(BIN_DIR)
	rm -f $(GEN_DIR)/iolatency_bpf*.go $(GEN_DIR)/iolatency_bpf*.o
	rm -f $(BPF_DIR)/vmlinux.h
