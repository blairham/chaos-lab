# Changelog

## [0.1.0](https://github.com/blairham/chaos-lab/compare/v0.0.1...v0.1.0) (2026-12-16)


### Added

* record each run's backend and why a scenario skipped ([#19](https://github.com/blairham/chaos-lab/issues/19)) ([6c50be7](https://github.com/blairham/chaos-lab/commit/6c50be71cfb2f0e9722ad3162c3c33527cf4140c)), closes [#6](https://github.com/blairham/chaos-lab/issues/6)
* render a scenario's declared environment into a compose project ([#23](https://github.com/blairham/chaos-lab/issues/23)) ([93a1534](https://github.com/blairham/chaos-lab/commit/93a1534bf23b9cc6533a81ef1cb46598092ff18f))

## [0.0.1](https://github.com/blairham/chaos-lab/compare/v0.0.0...v0.0.1) (2026-12-15)


### Fixed

* install the scenario bridge as chaos-lab-exec-scenario ([#16](https://github.com/blairham/chaos-lab/issues/16)) ([ef86381](https://github.com/blairham/chaos-lab/commit/ef8638170a91b048a8d5e51beca42d5be9a39712))
* **kubetarget:** detect Chaos Mesh by its running controller, not CRDs alone ([#18](https://github.com/blairham/chaos-lab/issues/18)) ([257afd3](https://github.com/blairham/chaos-lab/commit/257afd34074e547eb5b10ebaa172caf96f8bd77c)), closes [#3](https://github.com/blairham/chaos-lab/issues/3)

## 0.0.0 (2026-12-15)


### Added

* chaos-lab, a chaos scenario host with pluggable environments ([528c7ea](https://github.com/blairham/chaos-lab/commit/528c7ea42f8f047d03837909e6c492438ae8bece))

## Changelog

All notable changes to chaos-lab are recorded here. A release's notes are its section here.
release-please writes every section, the first (0.0.0) included, from the Conventional Commit
titles of the pull requests it carries (see CONTRIBUTING.md); edit a title, not this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Pre-stable releases (`v0.x.y`)
make no API-stability promise.
