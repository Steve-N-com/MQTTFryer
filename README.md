# MQTTFryer

A standalone Go bridge from compatible Philips Airfryers to MQTT. GPL-3.0.

**Experimental: local SPECTRE API for HD9285/HD9280/HD9255, tested with simulated HTTP/TLS appliances only. No physical appliance or firmware compatibility has been verified.** Cloud-only firmware, automatic discovery and HomeID sign-in are not implemented. Remote heating and setting changes are deliberately unsupported pending hardware verification.

## Quick start

1. Pair the Airfryer with HomeID, obtain its own local PhilipsCondor client ID and secret (base64) through an authorized credential export, and determine its local address from your router. See the [upstream integration](https://github.com/renaudallard/homeassistant_philips_homeid) for firmware-specific credential setup; not all firmware exposes local credentials. Never post credentials or raw device data in an issue.
2. Copy `config.example.yaml` to `config/config.yaml`. Configure your MQTT broker and add an entry from the commented device example.
3. Build the image: `docker compose build`. Generate an admin bcrypt hash without passing the password as a command argument:

   ```bash
   read -rs -p "Admin password: " password; echo
   printf '%s\n' "$password" | docker compose run --rm -T mqttfryer -hash-password
   unset password
   ```

   Use a strong password of 12–72 bytes; paste the output in `web.password_hash`. Older SHA-256 hashes must be replaced. The UI is locked without a bcrypt hash.
4. For Docker set `web.listen: "0.0.0.0:8080"`, and ensure the mounted directory and file are accessible to container UID 10001. Restrict configuration permissions to the service owner (directory 0700, file 0600). The compose example exposes the port on host loopback only.
5. `docker compose up -d`; open http://localhost:8080 locally. For remote administration use an authenticated HTTPS reverse proxy or SSH tunnel, never expose Basic Auth over a public plaintext connection.

## Device configuration

Use HTTP for SPECTRE firmware that requires AES-CBC encryption; configure the 16-byte hexadecimal appliance AES key. If the device supports the authenticated `/di/v1/products/0/security` exchange, the optional `allow_http_key_exchange: true` retrieves it into memory. This legacy exchange sends the key over HTTP without transport authentication: use only on an isolated, trusted LAN and leave disabled otherwise. This does not bypass device authentication. HTTPS uses normal certificate validation, or an explicitly configured SHA-256 fingerprint of the appliance's verified certificate for self-signed devices. Never blindly trust an unknown certificate. The local protocol uses the manufacturer's legacy encryption and is not equivalent to modern authenticated TLS. No automatic downgrade from HTTPS occurs.

Credentials are stored only in the mounted configuration, not in source or logs. For web setup, enter the device location/name and secrets in the masked inputs. You can also edit the file directly. Leaving secret inputs blank preserves them; changing a device endpoint clears the old local credentials unless replacement credentials are supplied. A read-only directory permits viewing but not editing. Use a directory mount rather than a single-file bind mount for atomic saves. Web saves hot-reload MQTT and devices; changing the web listener or editing the file externally requires restart. Password changes take effect immediately.

## MQTT topics

Base: `<topic_prefix>/<location>/<name>`. The default prefix is `airfryer`. Every state topic is retained; missing optional fields clear the old retained value. Use both the bridge and device availability topics to determine whether state is fresh.

| Topic suffix | Payload |
|---|---|
| `available` | `online` / `offline` |
| `state` | JSON snapshot |
| `status` | appliance status, e.g. standby, idle, cooking, pause, finish |
| `temperature` | target temperature in the appliance-reported unit |
| `current_temperature` | current temperature, when available |
| `fahrenheit` | true = Fahrenheit, false = Celsius; missing = unknown |
| `duration_seconds` | configured time in seconds |
| `remaining_seconds` | remaining time in seconds |
| `program` | numeric preset |
| `drawer_open` | true / false when reported |
| `refresh` | command: request immediate poll (non-retained) |
| `pause`, `stop` | experimental empty-payload commands; require `allow_commands: true` |
| `command_result` | non-retained accepted/rejected result, not a physical confirmation |

Pause/stop first read current device state. Start, resume, keep-warm and temperature/duration changes are intentionally not implemented; control is disabled by default. Never rely on this integration as a safety mechanism. Use the appliance's physical controls when necessary. Retained commands and messages marked duplicate are ignored. Commands are not retried automatically.

The bridge publishes `<topic_prefix>/bridge/available` using an MQTT last will. Device availability goes offline on connection or authentication failure. If the bridge crashes, device retained values may remain until it restarts; consult bridge availability. Use unique MQTT client IDs for separately deployed bridge instances. Idle/cooking/retry polling is configurable in seconds per device.

For openHAB 5.x, create a Generic MQTT Thing and map Number and String channels to these state topics; use `available` for availability and the bridge topic to detect service failure. Do not retain command messages.

## Build and test

```sh
go mod download
go vet ./...
go test -race ./...
go build ./cmd/mqttfryer
```

The CI workflow runs on PRs and pushes to main. Tagged releases build multi-architecture images for GHCR. This project has no cloud runtime dependency or telemetry. Keep runtime config, credential exports and unsanitized logs out of Git.

See [LICENSE](LICENSE) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
