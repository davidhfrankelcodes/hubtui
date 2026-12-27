# Changelog

All notable changes to hubtui are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Until 1.0.0, a
minor version may change key bindings, flags or the JSON output.

## [Unreleased]

## [0.5.0] - 2026-12-27

### Added

- `hubtui check` reads Compose files (names ending in `.yaml` or `.yml`):
  the images of services and of the `x-` templates they merge, honoring a
  service's `platform`. `--write` updates them in place, keeping comments,
  quotes and layout. Images the file builds itself, that use variables or
  that are written in YAML it cannot safely edit are listed as skipped.
- `hubtui check` checks images named by `COPY --from`, and `FROM` lines that
  use build args, taking each `ARG` at its default. `--write` updates the
  `ARG` default when only that `FROM` uses it and the result stays
  overridable with `--build-arg`; otherwise it says what to change by hand.
- `check --json` has a `service` field, empty for Dockerfiles, and a
  `resolved` field with the image after expanding build args, or null.

### Changed

- `hubtui check` without files also checks the Compose file in the current
  directory (`compose.yaml`, `compose.yml`, `docker-compose.yml` or
  `docker-compose.yaml`), so it can now fail, and `--write` can now edit, a
  file it used to ignore. Name the files to check only those.
- `FROM` lines with build args used to be skipped; `hubtui check` now exits 1
  when the image they default to is outdated or unpinned.

## [0.4.0] - 2026-10-18

### Added

- `hubtui check [file ...]` reports which `FROM` images in a Dockerfile are
  outdated (a newer tag in the same version line, as `resolve --latest`
  finds), moved, unpinned or pinned to a single platform's image, with the
  pinned reference to use instead. It exits 1 when anything needs updating,
  so it can run in CI. `--write` updates the files in place, `--major`
  allows newer major versions, `--minor` keeps the minor version and
  `--json` prints each line's result.
- `hubtui resolve --latest --minor` keeps the minor version too:
  `python:3.12.1` resolves to the newest `3.12.x`, never `3.13.0`.

### Changed

- Building from source needs Go 1.27.2 or later; release binaries and the
  container image are built with it.

## [0.3.0] - 2026-10-18

### Added

- `hubtui resolve <image[:tag]>` prints a tag's reference pinned to its
  multi-arch digest. `--latest` picks the newest tag of the same variant and
  version precision within the major version (`postgres:17.4-alpine` to
  `17.11-alpine`), skipping tags that cannot be pinned; `--major` allows a
  newer major. `--arch` and `--json` work as on `tags`. Re-resolving a pinned
  reference notes when its tag has moved.

## [0.2.0] - 2026-10-12

### Changed

- `hubtui search` and `hubtui tags` print a table by default instead of
  failing without `--json`. `--json` prints JSON as before; `--table` asks
  for the table explicitly.

### Added

- Releases are published on GitHub with the archives, `SHA256SUMS` and the
  changelog entry as notes.

## [0.1.1] - 2026-10-12

### Fixed

- Refreshing with `r` no longer moves the cursor onto a different tag when
  tags were pushed since the last load.

### Changed

- Prerelease container images (`vX.Y.Z-rc.N` and similar) are published
  under their own tag only and no longer update `latest`.

## [0.1.0] - 2026-10-03

First release.

### Added

- Search screen: repositories with stars, pulls, an official badge and a
  description.
- Tags screen, opened from search or directly with `hubtui <image>`:
  architectures, compressed size, push time and digest, loaded lazily page by
  page.
- Regex filter (`/`), sort by push date, name or size (`s`), architecture
  filter (`a`), stable-tags filter (`u`) and version grouping by major or
  minor (`v`).
- Tag detail screen with one row per platform and the tag's aliases.
- Yank `image:tag` (`y`), `image:tag@sha256:...` pinned to the index digest
  (`Y`) and `docker pull image:tag` (`p`), over OSC 52 with a native
  clipboard fallback.
- Open the repository or tag page in a browser (`o`), refresh bypassing the
  cache (`r`), and a help overlay (`?`).
- Non-interactive `hubtui search <query> --json` and
  `hubtui tags <image> --json` with `--arch`, `--limit` and `--stable`.
- Optional sign-in with `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN`, which
  lifts the anonymous paging caps and raises the rate limit.
- Request quota in the status bar, and `Retry-After` handling for HTTP 429.
- Release archives for Linux and macOS on amd64 and arm64, and a multi-arch
  container image.

[Unreleased]: https://github.com/davidhfrankelcodes/hubtui/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/davidhfrankelcodes/hubtui/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/davidhfrankelcodes/hubtui/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/davidhfrankelcodes/hubtui/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/davidhfrankelcodes/hubtui/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/davidhfrankelcodes/hubtui/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/davidhfrankelcodes/hubtui/releases/tag/v0.1.0
