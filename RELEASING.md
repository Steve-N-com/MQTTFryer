# MQTTFryer releases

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

See [CONTRIBUTING.md](CONTRIBUTING.md) for development and build checks, [SECURITY.md](SECURITY.md) for vulnerability monitoring, and [README.md](README.md) for deployment.
