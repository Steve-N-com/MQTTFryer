# Security

## Reporting a vulnerability

MQTTFryer is experimental. The automated checks below cover current source and the published stable `latest` image; they do not guarantee that older builds are secure. Report suspected vulnerabilities through GitHub's private vulnerability reporting if available. Otherwise, open an issue requesting a private reporting channel without posting exploit details, credentials, private configuration or unsanitized device logs. Do not include authentication secrets or personal data in any public report.

## Vulnerability scans

The **Vulnerability scan** workflow runs automatically when a pull request opens, its commits change, it reopens or it is marked ready for review (including draft and fork pull requests). It can also be started manually. The pull request and manual checks do not publish images, use registry credentials, or require write permissions.

- Go's `govulncheck` analyzes reachable vulnerabilities in the Go standard library and dependencies using the project's Go toolchain; reachable findings fail the check. Manual and scheduled runs additionally scan the application’s Go dependency modules, including findings outside reachable code.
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

See [CONTRIBUTING.md](CONTRIBUTING.md) for build and test instructions and [RELEASING.md](RELEASING.md) for release versioning.
