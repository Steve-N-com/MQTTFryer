# MQTTFryer

Open-source Philips Airfryer to MQTT bridge, written in Go. Licensed under GPL-3.0.

> **Development status: foundation / pre-alpha. The Philips HD9285 communication protocol and HomeID authorization are NOT implemented. This version does not control an Airfryer or publish live device telemetry.**

## Included

- Configurable MQTT connection with reconnection, TLS flag and retained publishing.
- File-based YAML configuration mounted at `/config/config.yaml`, with atomic writes.
- Browser-based JSON configuration editor; read-only mounts are view-only.
- HTTP Basic authentication gate; the web UI is locked by default until credentials are configured.
- Multi-device configuration model and adapter interface for future device support.
- Multi-stage Docker build, GitHub Actions CI and GHCR image publishing on version tags.
- Automated configuration and web endpoint tests.

## Start

1. Create a local `config` directory and copy `config.example.yaml` to `config/config.yaml`.
2. Configure the MQTT broker host and port. Set `web.listen` to `0.0.0.0:8080` for Docker port mapping.
3. For the preliminary web authentication scheme, compute `sha256:` followed by the lowercase hexadecimal SHA-256 of a strong password and enter it as `web.password_hash`. **This SHA-256 scheme is a temporary scaffold and must be replaced with a password-hardening KDF before production use.** Access the UI only via loopback or HTTPS reverse proxy.
4. `docker compose up --build`; visit http://localhost:8080.

The UI editor saves configuration but **does not apply settings without restart**. Device configuration is held for future protocol support. MQTT connectivity currently starts once and does not reconnect after an initial startup failure; automatic reconnect applies only after a successful initial connection. No appliance-control commands are accepted.

## Privacy

No network identifiers, account credentials or personal environment names are committed. The example uses generic localhost values. Never commit `config/`, credentials or runtime logs.

## Philips protocol

See the [Philips HomeID Home Assistant integration](https://github.com/renaudallard/homeassistant_philips_homeid) for upstream research (BSD-2-Clause). Any adapted code must preserve applicable license notices. **Some HD9285 firmware may require cloud-based control, so purely local control must be verified before adding implementation.**

## Security

The web UI is not suitable for exposure to the public internet. Restrict its network access, use HTTPS and a strong password. Remote heating controls must be disabled by default when implemented. No telemetry is enabled.

## Contributing

Issues and pull requests welcome. Please do not include device serial numbers, private IP addresses, tokens, credentials or unsanitized logs.
