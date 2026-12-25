# Contributing to MQTTFryer

Contributions, bug reports and compatibility test results are welcome. Read the [README](README.md) for appliance setup and usage. Keep runtime configuration, credential exports and unsanitized logs out of Git. For security-sensitive reports, see [SECURITY.md](SECURITY.md).

## Build and test

Use Go 1.27.5 or newer (the Docker build pins Go 1.27.5 and Alpine 3.25.1, applying available Alpine package updates at build time).

```sh
go mod download
go vet ./...
go test -race ./...
go build ./cmd/mqttfryer
```

The CI workflow runs on branch pushes and external-fork PRs. **Docker release** runs on branch pushes or manual requests and calls the reusable **Docker verification** workflow before publishing. Docker verification also runs for external-fork PRs, using the unversioned `dev` build without publishing or using registry secrets. Same-repository PR verification skips duplicate builds. The verification workflow smoke-tests the native image, including the embedded version, and checks amd64, arm64 and arm/v7 image builds. Only trusted branch builds publish versioned images. Keep runtime config, credential exports and unsanitized logs out of Git.

See [RELEASING.md](RELEASING.md) for automated versioning and image publication.

## Code documentation

Use standard [Go documentation comments](https://go.dev/doc/comment): package comments explain responsibilities, and exported types, functions and methods should have comments beginning with the declared name. Document units, unknown values, ownership, error semantics, security boundaries and non-obvious decisions; use inline comments for implementation details.

The standard-library generator reads the Go declarations in `cmd/` and `internal/`, including internal packages that are not public APIs. It produces indexed Markdown and HTML references and fails when an exported declaration or package is missing documentation. It does not read runtime configuration, contact appliances or expose private credentials.

Generate and open the reference locally:

```sh
go run -mod=readonly ./scripts/gendocs -out docs/generated
```

Open `docs/generated/index.html`, or read `docs/generated/README.md`. The output is ignored by Git; the source comments are authoritative. The [Documentation workflow](https://github.com/Steve-N-com/MQTTFryer/actions/workflows/documentation.yml) builds and uploads the `api-reference` artifact on branch pushes, external-fork pull requests and manual runs. Same-repository PR runs skip duplicate work.

### Optional GitHub Pages publishing

To publish the generated HTML automatically, choose **GitHub Actions** as the publishing source in the repository's **Settings → Pages**, and create the repository Actions variable `DOCS_PAGES_ENABLED` with value `true` (Settings → Secrets and variables → Actions → Variables). The workflow publishes only from the default branch and never from a pull request. The API reference is then available at the repository's Pages URL. Documentation artifacts are produced even if Pages is not enabled.
