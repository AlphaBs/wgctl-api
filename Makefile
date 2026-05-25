BIN_NAME := wgctl-daemon
SERVICE_NAME := wgctl-daemon.service
BUILD_DIR := build
INSTALL_BIN := /usr/local/sbin/$(BIN_NAME)
SYSTEMD_UNIT := /etc/systemd/system/$(SERVICE_NAME)
WGCTL_GROUP := wgctl

.PHONY: all test build install group service-reload enable start restart status logs deploy clean

all: build

test:
	go test ./...

build:
	mkdir -p $(BUILD_DIR)
	go build -o $(BUILD_DIR)/$(BIN_NAME) ./cmd/wgctl-daemon

group:
	@if ! getent group $(WGCTL_GROUP) >/dev/null; then \
		sudo groupadd --system $(WGCTL_GROUP); \
	fi

install: build group
	sudo install -o root -g root -m 0755 $(BUILD_DIR)/$(BIN_NAME) $(INSTALL_BIN)
	sudo install -o root -g root -m 0644 packaging/$(SERVICE_NAME) $(SYSTEMD_UNIT)

service-reload:
	sudo systemctl daemon-reload

enable:
	sudo systemctl enable --now $(SERVICE_NAME)

start:
	sudo systemctl start $(SERVICE_NAME)

restart:
	sudo systemctl restart $(SERVICE_NAME)

status:
	systemctl status $(SERVICE_NAME)

logs:
	journalctl -u $(SERVICE_NAME) -f

deploy: test install service-reload enable

clean:
	rm -rf $(BUILD_DIR)
