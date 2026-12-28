# Changelog

All notable changes to LUM are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses [Semantic Versioning](https://semver.org/). Release notes are also generated on GitHub for each tag.

## [0.2.1] - 2026-12-28

### Changed

- Updated Go module `github.com/coder/websocket` to 1.8.17.
- Updated web dependencies (`dompurify` 3.5.2, `marked` 18.4.4, Svelte, SvelteKit, Vite and related tooling).
- Updated TypeScript to 7.1.2 and added `@sveltejs/ts-content-mapper` for `svelte-check` compatibility.
- Updated `golangci/golangci-lint-action` to v10.0.0.

## [0.2.0] - 2026-12-27

### Added

- GitLab upstream: `upstream.type: gitlab` reads releases and tags from the GitLab REST API v4 (`repo: namespace/project`, optional `gitlab.url` for self-hosted instances, default `https://gitlab.com`; optional `gitlab.token` with the `read_api` scope for private projects; `gitlab.cache_ttl`). The web UI links GitLab apps to the configured instance.

## [0.1.3] - 2026-12-16

### Changed

- CI: Go tests run with the race detector, action versions are pinned to commit SHAs, obsolete runs are cancelled, and vulnerability scanning moved to a scheduled `Security` workflow with a pinned `govulncheck`.
- Release: tagged releases run the full CI first, attach an SBOM and build provenance attestations, and upload checksums for every artifact.
- Dependabot: groups GitHub Actions updates, labels dependency PRs, and auto-merges minor/patch updates once required checks pass.
- Repository: issue forms, pull request template, code owners, changelog and code of conduct added.

## [0.1.2] - 2026-12-16

### Changed

- Updated Go to 1.26.12 and vulnerable Go modules.
- Updated web dependencies (minor group) and vitest to 5.1.2.
- Updated GitHub Actions to their latest major versions.
- Added a standalone agent self-update script and systemd timer.

## [0.1.1] - 2026-10-30

### Fixed

- Version comparison for two-segment versions (for example `4.0`).

## [0.1.0] - 2026-10-25

### Added

- First public release: version dashboard, GitHub release/tag detection, installed version detection (app API or agent command), notifications (ntfy, webhook, Telegram), one-click updates through the app API or checksum-verified scripts run by the agent, Proxmox snapshots and automatic rollback, OIDC authentication, audit log, Prometheus metrics and the Svelte web UI.

### Fixed

- Updated Go to 1.26.10 and vulnerable `x/net` / `quic-go` modules; made check timestamp ordering deterministic.

[Unreleased]: https://github.com/Wolfx56/lum/compare/v0.2.1...main
[0.2.1]: https://github.com/Wolfx56/lum/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/Wolfx56/lum/compare/v0.1.3...v0.2.0
[0.1.3]: https://github.com/Wolfx56/lum/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/Wolfx56/lum/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/Wolfx56/lum/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/Wolfx56/lum/releases/tag/v0.1.0
