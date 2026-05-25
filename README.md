# wgctl-api

Small host daemon for controlling a WireGuard interface through a fixed
`wg-quick@...service` systemd unit.

The daemon exposes HTTP over a Unix domain socket at `/run/wgctl/wgctl.sock`.
It does not open a TCP port.

## Configuration

The daemon reads configuration from environment variables on startup and logs
the effective values.

| Variable | Default |
| --- | --- |
| `WGCTL_SOCKET_PATH` | `/run/wgctl/wgctl.sock` |
| `WGCTL_INTERFACE` | `wg1` |
| `WGCTL_SYSTEMD_SERVICE` | `wg-quick@wg1.service` |

The socket directory is derived from `WGCTL_SOCKET_PATH`.

With the default configuration, the daemon controls only `wg1`. If these values
are changed, keep `WGCTL_INTERFACE` and `WGCTL_SYSTEMD_SERVICE` aligned.

## API

With the default configuration, allowed requests are:

```text
POST /wg1/up
POST /wg1/down
GET  /wg1/status
```

Query parameters and request bodies are rejected. All other endpoints are rejected.

`POST /wg1/up` runs:

```text
systemctl start wg-quick@wg1.service
```

`POST /wg1/down` runs:

```text
systemctl stop wg-quick@wg1.service
```

`GET /wg1/status` runs:

```text
systemctl is-active wg-quick@wg1.service
```

No shell is used. The command arguments are built from startup configuration,
not from request input.

## State

The daemon keeps one in-memory audit/display value:

```json
{
  "action": "up",
  "time": "2026-05-26T12:34:56Z"
}
```

`lastOperation` is updated only after a successful `up` or `down`. It starts as
`null` after daemon restart.

Example status response:

```json
{
  "activeState": "active",
  "interface": "wg1",
  "lastOperation": {
    "action": "up",
    "time": "2026-05-26T12:34:56Z"
  },
  "systemdService": "wg-quick@wg1.service"
}
```

## Build

```sh
go test ./...
go build -o wgctl-daemon ./cmd/wgctl-daemon
```

Or use Make:

```sh
make test
make build
```

Install the binary on the host:

```sh
sudo install -o root -g root -m 0755 wgctl-daemon /usr/local/sbin/wgctl-daemon
```

Build, install, reload systemd, and enable/start the daemon:

```sh
make deploy
```

## systemd

Create a host group used by the Docker Node app:

```sh
sudo groupadd --system wgctl
```

Install the service unit:

```sh
sudo install -o root -g root -m 0644 packaging/wgctl-daemon.service /etc/systemd/system/wgctl-daemon.service
sudo systemctl daemon-reload
sudo systemctl enable --now wgctl-daemon.service
```

The unit runs as root with primary group `wgctl`, creates `/run/wgctl` with mode
`0750`, and the daemon creates `/run/wgctl/wgctl.sock` with mode `0660`.

The included unit sets the default environment explicitly:

```ini
Environment=WGCTL_SOCKET_PATH=/run/wgctl/wgctl.sock
Environment=WGCTL_INTERFACE=wg1
Environment=WGCTL_SYSTEMD_SERVICE=wg-quick@wg1.service
```

Mount only `/run/wgctl` into the Node container. Do not use privileged mode and
do not mount the Docker socket.

## Node client

See `examples/node-client.js` for HTTP over Unix domain socket calls using only
Node's built-in `http` module. It reads `WGCTL_SOCKET_PATH` and
`WGCTL_INTERFACE`, with the same defaults as the daemon.
