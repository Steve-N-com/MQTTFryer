# MQTTFryer

A standalone Go bridge from compatible Philips Airfryers to MQTT. GPL-3.0.

**Experimental:** MQTTFryer detects SPECTRE and Venus 1/2 Airfryer protocols from authenticated local GET responses or FUSION advertised NCP interfaces and telemetry. The HD9285 cloud wake path has received user device testing; other model combinations are simulated only. Remote heating remains disabled by default.

## Quick start

1. Pair the Airfryer with HomeID, determine its local address from your router, or use LAN discovery in the web interface. Retrieve local credentials through the experimental HomeID setup or obtain the device’s own PhilipsCondor client ID and secret (base64) through an authorized credential export. See the [upstream integration](https://github.com/renaudallard/homeassistant_philips_homeid) for firmware-specific credential setup; not all firmware exposes local credentials. Never post credentials or raw device data in an issue.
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

## Logging

MQTTFryer writes timestamped structured logs to standard output (available in Portainer and through `docker service logs`). INFO logs include startup, shutdown, MQTT connection and subscription events, configuration changes, device polling and validated operational state, HTTP request/response status and duration, command outcomes, and HomeID setup/discovery stages. WARN/ERROR logs identify failed operations and retries. No raw device or cloud response bodies, MQTT payloads, complete configuration objects, passwords, client credentials, keys, email addresses, verification codes, authentication headers or session tokens are logged. Configured device labels, local network addresses and operational state can appear in logs; redact these before sharing logs publicly. Configure Docker's logging driver/rotation to retain an appropriate amount of history.

## FUSION cloud relay (experimental)

Cloud-only HD9285 firmware (including 1.6.2/0.6.8) may report no local credentials. Save an Airfryer name and location, sign in with HomeID, select the matching **FUSION cloud relay** entry and confirm. A local host is optional. No migration API is invoked for this option. The relay uses HomeID OAuth refresh and the EU Philips AWS IoT WSS broker, then reads the selected thing's shadow and NCP status port. It publishes the same validated telemetry topics as local mode. Cloud polling is capped at one automatic read per 60 seconds when idle or 20 seconds when cooking (retry at least 30 seconds). For a recognized Airfryer reporting standby, a requested temperature or duration change can wake it without heating. The relay sends one cloud shadow power-on request and waits for acknowledgement and fresh supported NCP ports even if ports were previously advertised; then it uses the detected family’s idle/mainmenu transition if needed. FUSION commands require a separate explicit opt-in (see below). Cloud connectivity and the unofficial vendor protocol are required. Physical verification is limited to the HD9285 cloud wake path.

A writable private configuration directory is required to persist rotated refresh tokens (file mode 0600). The `fusion` adapter uses write-only `cloud_thing` and `cloud_refresh_token` settings; normally these are populated by the HomeID web flow. Each cloud device needs a separate HomeID sign-in. Never commit or share the runtime configuration. Re-run HomeID setup if a token is revoked. Local `spectre` devices continue to work independently.

## Device configuration

Use HTTP for SPECTRE firmware that requires AES-CBC encryption; configure the 16-byte hexadecimal appliance AES key. If the device supports the authenticated `/di/v1/products/0/security` exchange, the optional `allow_http_key_exchange: true` retrieves it into memory. This legacy exchange sends the key over HTTP without transport authentication: use only on an isolated, trusted LAN and leave disabled otherwise. This does not bypass device authentication. HTTPS uses normal certificate validation, or an explicitly configured SHA-256 fingerprint of the appliance's verified certificate for self-signed devices. Never blindly trust an unknown certificate. The local protocol uses the manufacturer's legacy encryption and is not equivalent to modern authenticated TLS. No automatic downgrade from HTTPS occurs.

Credentials are stored only in the mounted configuration, not in source or logs. For web setup, add a device with its location/name and endpoint using the graphical forms, then enter secrets in the masked inputs or use HomeID setup. You can also edit the file directly. Leaving secret inputs blank preserves them; use the clear checkbox to explicitly remove a stored secret. Changing a device endpoint clears the old local credentials unless replacement credentials are supplied. A read-only directory permits viewing but not editing. Use a directory mount rather than a single-file bind mount for atomic saves. Web saves hot-reload MQTT and devices; changing the web listener or editing the file externally requires restart. Password changes take effect immediately.

## HomeID setup and LAN discovery

1. Pair the device in the official HomeID app and complete any account registration and consent there.
2. In the web interface, use **Discover on LAN** or enter the device's address manually. Discovery searches mDNS HTTP/HTTPS advertisements for HD9xxx and NA-series candidate models. Verify the advertised address independently; results are unauthenticated. On Linux, Docker host networking may be needed for multicast: remove the port mapping and add `network_mode: host` to the compose service, keeping the web listener on loopback where possible.
3. Save the device configuration. Configure HTTPS certificate trust or legacy HTTP key handling as described above.
4. Choose the saved device in **HomeID credential setup**, request an email code, and verify it locally. Select the corresponding appliance and save its local credentials. The bridge uses HomeID's public mobile OAuth client and PKCE, authenticating directly with the vendor. For local mode only per-device credentials are written; email, OTP and temporary cloud tokens are discarded. FUSION mode stores a refresh token and thing name in the private configuration. No account data is transmitted to MQTT.
5. Check the bridge status. If the cloud does not return local credentials or authentication fails, use manual credential setup. For eligible IoT registry entries without local credentials, the UI offers a separate confirmation to request credentials via the manufacturer migration API. Its real-world effect is unverified and it may affect cloud registration; use manual setup if you do not accept that risk. For FUSION firmware, select the cloud relay entry instead of migration. Do not send account passwords, OTPs, keys or unredacted logs in public issues.

Discovery and HomeID sign-in are optional and only available in writable mode. Local-mode devices have no continuous cloud connection. The HomeID APIs are unofficial and may change independently of this project.

## MQTT TLS

Use `tls: true` and your broker's TLS port (commonly 8883). By default the broker certificate is verified using the container's system trust store and configured broker hostname. For a private CA, copy **only the public CA certificate(s)** in PEM format into the mounted configuration directory, readable by UID 10001. Example (merge into the existing MQTT configuration):

```yaml
mqtt:
  tls: true
  tls_ca_file: "/config/mqtt-ca.pem"
  tls_server_name: ""
  tls_insecure_skip_verify: false
```

The CA file supplements the system trust store; it is reloaded on each connection attempt and must be an absolute path inside the container (maximum 1 MiB). A missing or invalid file prevents TLS connections until corrected. An optional `tls_server_name` overrides the hostname used for verification and TLS SNI, useful when connecting by IP to a certificate with a DNS name. TLS 1.2 or newer is required. All three options are available in the authenticated web UI. Keep verification enabled; `tls_insecure_skip_verify: true` is an explicit unsafe diagnostic override that permits broker impersonation and credential theft, and produces a startup warning. No plaintext fallback is attempted. Logs and the status UI distinguish untrusted authorities, hostname mismatches, expired/not-yet-valid certificates and CA file errors without printing certificate details or paths. CA changes are picked up when reconnecting; restart to force an already-connected session to use a changed CA.

## MQTT topics

Base: `<topic_prefix>/<location>/<name>`. The default prefix is `airfryer`. Every state topic is retained; missing optional fields clear the old retained value. Use both the bridge and device availability topics to determine whether state is fresh.

| Topic suffix | Payload |
|---|---|
| `available` | `online` / `offline` |
| `state` | JSON snapshot |
| `protocol` | detected transport/family, e.g. fusion/spectre, fusion/venus1, local/venus2 or unknown |
| `capabilities` | JSON array of detected commands enabled by configuration and available telemetry |
| `probe_required` | Venus probe mode flag when reported |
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
| `set_temperature` | experimental integer target in current device unit (40–200 °C or 104–392 °F) |
| `set_duration_seconds` | experimental duration, 60–3600 seconds in whole minutes |
| `start`, `resume` | experimental empty-payload FUSION commands; require both command flags |
| `command_result` | non-retained `<command>: accepted/rejected/unconfirmed` result |

While an available appliance reports `cooking`, the bridge estimates the remaining time between actual device polls and updates the web status, retained `remaining_seconds` topic and retained JSON `state` every second (never below zero). Each device report resynchronizes the estimate; it stops when the appliance is no longer cooking, is unavailable or has no reported remaining time. Reaching zero does not infer a new appliance status or send a command. Device polling intervals and command safety checks are unchanged.

Pause/stop and setting commands first read current device state. Automatic detection selects the following conservative profiles:

| Family | Typical models | Local read endpoint | FUSION read/write ports | Settings / wake |
|---|---|---|---|---|
| SPECTRE | HD920x, HD925x, HD928x | airfryer | Status / Control | setting / idle |
| Venus 1 | HD987x | venus1af | Status / Control, Venus telemetry | precook / mainmenu |
| Venus 2 | HD988x | venusaf | venusaf_s / venusaf_c | precook / mainmenu |

Models are hints, not a command whitelist; compatible observed interfaces and telemetry are required. Ambiguous, contradictory, or unrecognized protocols remain read-only. Local discovery uses authenticated read-only requests, caches the endpoint, and only tries alternative endpoints after HTTP 404/405; it never downgrades TLS or probes with writes. HomeID provisioning selects the transport (local or cloud) and records the model code when supplied. If adapter is omitted in a mounted configuration, complete cloud credentials select FUSION; otherwise local is selected. There is no automatic transport fallback, since credentials cannot be safely interchanged. NA-series discovery is a candidate listing, not a guarantee of compatibility.

FUSION standby settings can wake via a confirmed cloud shadow power-on followed by profile-specific idle/mainmenu, only if the device has a recognized model or has been positively identified by live telemetry. The Venus duration field is total_time; settings omit temp_unit on Venus but confirmation must preserve the reported unit. Venus stop confirms pause before mainmenu when cooking. FUSION writes require advertised matching read and write ports, correlated acknowledgements and fresh confirmed state. Venus auxiliary drawer/probe data is read when advertised and needed, and remote heating requires a confirmed closed drawer and manual non-probe mode. Local Venus non-start writes require fresh confirmation; local heating remains disabled. No heating is started by wake or settings commands.

Set the actual model if known (helpful when waking a sleeping appliance before discovery). Both adapters default to read-only; explicitly opt in per device:

```yaml
devices:
  - model: HD9285
    adapter: fusion
    allow_commands: true
    allow_start_commands: false
    # Keep the existing location, name and private HomeID configuration.
```

Set `allow_start_commands: true` only if you deliberately want remote heating; non-start commands must also be enabled. Start requires the appliance to already be in setting (SPECTRE) or precook (Venus); resume requires pause. Both require a fresh confirmed closed drawer and valid reported temperature, unit and duration; resume also requires valid remaining time. Start/resume never wake the appliance. No keep-warm command is implemented. An ordered settings-plus-start batch can be explicitly requested through the shared command topic below. Both flags are editable in the web interface and cleared on HomeID reprovisioning. Only use remote heating while present and supervising the appliance. Restrict command topics to trusted MQTT clients with broker authentication and ACLs; use verified TLS. Never rely on this integration for safety or emergency stop.

FUSION writes require a correlated NCP acknowledgement with status 0 and a subsequent fresh NCP status read confirming the requested state/value. `unconfirmed` means a write may have taken effect but acknowledgement or state confirmation was missing. Check the physical appliance; do not blindly resend. Local SPECTRE `accepted` indicates a valid HTTP acknowledgement only; local Venus also requires fresh state confirmation. Individual command topics do not retry. Ordered batches retry eligible errors as described below. An uncertain write is never automatically replayed. Broker replays marked retained or duplicate are ignored, and queued commands expire after 10 seconds or broker disconnect. Never publish retained commands (MQTT 3 brokers may forward live retained publishes without the retained flag).

### Ordered device command batches

Publish a non-retained JSON object to `<topic_prefix>/command` (default `airfryer/command`):

```json
{
  "location": {
    "name": {
      "set_temperature": "200",
      "set_duration_seconds": "480",
      "start": ""
    }
  }
}
```

Replace the location and name with the configured device identifiers. Command values are strings, including empty strings for start/resume/pause/stop/refresh. Commands within each device object run in **the order transmitted in the JSON**, not alphabetical order. Do not construct this payload with a serializer that sorts keys. Duplicate members, invalid structure, trailing JSON and oversized batches (64 KiB, 64 devices or 16 commands per device) are rejected before anything is queued.

Each device has its own serialized worker and bounded queue; another device's failure does not stop it. A device batch must begin within 10 seconds of receipt and has a five-minute execution limit; it stops on broker disconnect, shutdown or timeout. When a command fails without an uncertain write outcome, it is retried up to five times (six total attempts, one second between attempts). Unsupported/disabled commands, invalid command payloads and unconfirmed writes are not retried. After a final error, the remaining commands for that device are skipped. Already successful commands are not repeated. The usual per-device `command_result` topic reports each executed command's final result. `refresh` requests an immediate read and publishes updated state.

All existing device command permissions and heating interlocks still apply. For the example, both flags must be enabled and the initial settings changes must succeed before start can be attempted. Do not leave a heating command queued unattended. Restrict publish access to the shared command topic to trusted MQTT clients as well as individual command topics.

The bridge publishes `<topic_prefix>/bridge/available` using an MQTT last will. Device availability goes offline on connection or authentication failure. If the bridge crashes, device retained values may remain until it restarts; consult bridge availability. Use unique MQTT client IDs for separately deployed bridge instances. Set `mqtt.retry_seconds` (default 30; 1–86400 seconds) to control the delay between failed connection attempts and after a lost connection. MQTTFryer retries indefinitely, logs an initial attempt, changes in safe failure category and successful recovery, and displays the last connection error in the status UI while disconnected. Idle/cooking/retry polling is configurable in seconds per device.

For openHAB 5.x, create a Generic MQTT Thing and map Number and String channels to these state topics; use `available` for availability and the bridge topic to detect service failure. Do not retain command messages.

## Build and test

Use Go 1.27.5 or newer (the Docker build pins Go 1.27.5 and Alpine 3.25.1, applying available Alpine package updates at build time).

```sh
go mod download
go vet ./...
go test -race ./...
go build ./cmd/mqttfryer
```

The CI workflow runs on branch pushes and external-fork PRs. **Docker release** runs on branch pushes or manual requests and calls the reusable **Docker verification** workflow before publishing. Docker verification also runs for external-fork PRs, using the unversioned `dev` build without publishing or using registry secrets. Same-repository PR verification skips duplicate builds. The verification workflow smoke-tests the native image, including the embedded version, and checks amd64, arm64 and arm/v7 image builds. Only trusted branch builds publish versioned images. Local mode has no cloud runtime dependency; FUSION mode requires Philips cloud access. No application analytics are sent. Keep runtime config, credential exports and unsanitized logs out of Git.

## Vulnerability scans

The **Vulnerability scan** workflow runs automatically when a pull request opens, its commits change, it reopens or it is marked ready for review (including draft and fork pull requests). It can also be started manually. The pull request and manual checks do not publish images, use registry credentials, or require write permissions.

- Go's `govulncheck` analyzes reachable vulnerabilities in the Go standard library and dependencies using the project's Go toolchain; reachable findings fail the check.
- Trivy scans locally built final container images for Alpine OS packages and embedded Go dependencies on Linux amd64, arm64 and arm/v7. All severities are reported. HIGH and CRITICAL findings fail the corresponding check, even when no fix is available. Scanner or build errors also fail the check.
- Each scan uses the current vulnerability databases. Download the Go text report and per-architecture Trivy JSON reports from the workflow run's **Artifacts** section for 30 days; container severity counts appear in the run summary. Findings are not automatically suppressed.

These checks are separate from versioned builds and publishing. To require a successful scan before merging, configure the three container checks and the Go vulnerability check as required status checks in the target branch protection rules.

### Daily vulnerability monitoring

Once the workflow is on the default branch, GitHub Actions also runs it every day at 03:23 UTC, even when no code has changed. Scheduled scans:

- Query the current Go vulnerability database (including module-level findings) and explicitly download a fresh Trivy vulnerability database; no database cache is restored between runs.
- Scan both freshly built images (pulling current base images) and the existing public GHCR `latest` image on amd64, arm64 and arm/v7, without rebuilding the published image.
- Fail on findings of **any severity**, including unfixed vulnerabilities, or on scanner/build failures.
- Create or update one open GitHub issue titled **Daily vulnerability scan requires attention**, assign it to the repository owner when created, and mention the owner with a link to the run and its reports. Failed scheduled runs add a notification until the findings or scanner errors are resolved; close the issue after review. Only this scheduled notification job has issue-write permission.

Enable GitHub web/email notifications in your [notification settings](https://github.com/settings/notifications) to receive these alerts. Scheduled workflows run on the default branch only, and GitHub can delay scheduled jobs or disable them after 60 days without repository activity in public repositories. This is daily monitoring of the current source and published stable image, not continuous monitoring of every historical image tag.

## Automated versions and releases

Every publishing workflow run derives `vMAJOR.MINOR.BUILD`, starting with `v0.0.BUILD`. BUILD is the **Docker release** workflow's monotonically increasing GitHub Actions run number; pull request verification runs have an independent counter and do not consume release build numbers. The original release workflow file (`.github/workflows/docker.yml`) is retained, so numbering continues rather than restarting. Failed/skipped release runs may still leave gaps; previously consumed numbers are not reused. Rerunning the same workflow run preserves its build number and merge-history cutoff. Direct pushes and manual runs do not increment MAJOR or MINOR. The version is embedded in the binary and OCI image label and is printed at startup (`MQTTFryer v0.0.42 starting`) by `mqttfryer -version`, and in the web interface footer. Local unversioned builds report `dev`; use `docker build --build-arg VERSION=v0.0.1 .` to specify a development build version.

Merged pull requests determine the project-wide major/minor version (including squash and rebase merges): each PR merged into `main` increments MINOR; each PR merged into `release` increments MAJOR and resets MINOR to zero. Merge history is evaluated as of the workflow run's creation time. No version file needs editing, and automated Git tags do not trigger another build.

| Branch | Git tags | GHCR image tags | Docker Hub image tags |
| --- | --- | --- | --- |
| Any other branch | `v0.0.42` | `v0.0.42` | None |
| `main` (e.g. first merged PR) | `v0.1.43`, `v0.1`, `v0` | `v0.1.43`, `v0.1`, `v0`, `latest` | Same as GHCR |
| `release` (e.g. first merged release PR) | `v1.0.44`, `v1.0`, `v1` | `v1.0.44`, `v1.0`, `v1`, `latest` | Same as GHCR |

Numbers are illustrative. Full version tags identify a specific build/source commit; short Git and registry tags are movable aliases. Older retries cannot roll back newer stable aliases. Stable publication is serialized across `main` and `release`. The `latest` alias tracks the highest stable version, not development builds. A failed publishing run can be retried from Actions to repair a partial publication.

Stable builds publish to `ghcr.io/steve-n-com/mqttfryer` and `docker.io/stevencom/mqttfryer`. The workflow also synchronizes the Docker Hub repository overview with this README (relative links become absolute). Configure repository Actions secrets `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` with a Docker Hub personal access token authorized for pushing and editing the repository overview (the description action requires read/write/delete scope). GitHub Actions must be permitted to create Git tags and publish GHCR packages. Use PRs for version increments and merge to `release` when a major release is intended; keep the two stable branches synchronized as appropriate. Do not manually move the workflow-managed version tags.

See [LICENSE](LICENSE) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
