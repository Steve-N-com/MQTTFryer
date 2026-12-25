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

## Project documentation website

The documentation site is built from the project's README, contributing, security, release and third-party notices Markdown files. Internal Go source declarations are not published as an API reference. Inline Go documentation remains in the source.

To build and preview the site locally, install [Pandoc](https://pandoc.org/installing.html) and run:

```sh
bash scripts/build-docs.sh docs/site
```

Open `docs/site/index.html`. Use a new or empty output directory; generated files are not tracked in Git. The [Documentation workflow](https://github.com/Steve-N-com/MQTTFryer/actions/workflows/documentation.yml) builds and uploads the `project-documentation` artifact on branch pushes, external-fork pull requests and manual runs. Same-repository PR runs skip duplicate work.

### GitHub Pages publishing

Choose **GitHub Actions** as the publishing source in the repository's **Settings → Pages**, and set the repository Actions variable `DOCS_PAGES_ENABLED` to `true` (Settings → Secrets and variables → Actions → Variables). The workflow publishes only from the default branch and never from a pull request. The site is available at [the project documentation URL](https://steve-n-com.github.io/MQTTFryer/). Documentation artifacts are produced even if Pages is not enabled.
