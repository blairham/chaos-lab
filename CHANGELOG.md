# Changelog

## [0.16.0](https://github.com/blairham/chaos-lab/compare/v0.15.0...v0.16.0) (2026-12-31)


### Added

* **bridge:** an embeddable bridge, so an embedding binary is its own ([#149](https://github.com/blairham/chaos-lab/issues/149)) ([d3edfb5](https://github.com/blairham/chaos-lab/commit/d3edfb57ef654f4c12cdbe0af4b1c43d86ad4744)), closes [#97](https://github.com/blairham/chaos-lab/issues/97)
* **exposition:** a public Prometheus text parser with a lenient mode ([#148](https://github.com/blairham/chaos-lab/issues/148)) ([d4cbad4](https://github.com/blairham/chaos-lab/commit/d4cbad410d8ae93efce3ba221c6be5861bc464bf)), closes [#147](https://github.com/blairham/chaos-lab/issues/147)
* **host:** export the run engine as pkg/host and pkg/runstore ([#144](https://github.com/blairham/chaos-lab/issues/144)) ([4f8c4b7](https://github.com/blairham/chaos-lab/commit/4f8c4b7ebd014e542da552a719903d8198c068c4)), closes [#91](https://github.com/blairham/chaos-lab/issues/91)
* **host:** provider SKIPs, required capabilities, caller-owned wording ([#146](https://github.com/blairham/chaos-lab/issues/146)) ([ec2f7eb](https://github.com/blairham/chaos-lab/commit/ec2f7eb1b7c3457d868746d780583bf7cd073eb6)), closes [#145](https://github.com/blairham/chaos-lab/issues/145)


### Fixed

* **kubetarget:** pin a raw chaos-mesh selector to its component's namespace ([#143](https://github.com/blairham/chaos-lab/issues/143)) ([7290e26](https://github.com/blairham/chaos-lab/commit/7290e267e47393c696a63055fa0689cbee3a33f3)), closes [#142](https://github.com/blairham/chaos-lab/issues/142)
* **release:** let a failed release job be re-run ([#138](https://github.com/blairham/chaos-lab/issues/138)) ([c36f1e0](https://github.com/blairham/chaos-lab/commit/c36f1e0769066d3a087e2b785b66692198c8d0e8)), closes [#137](https://github.com/blairham/chaos-lab/issues/137)

## [0.15.0](https://github.com/blairham/chaos-lab/compare/v0.14.0...v0.15.0) (2026-12-31)


### Added

* **dockertarget:** a Target for docker environments ([#129](https://github.com/blairham/chaos-lab/issues/129)) ([63ed420](https://github.com/blairham/chaos-lab/commit/63ed4203bebcd2f187adf0d7287173fbbd17fe43))
* **proto:** generic fault primitives on every Target ([#124](https://github.com/blairham/chaos-lab/issues/124)) ([51dc285](https://github.com/blairham/chaos-lab/commit/51dc285ba9de77c54848e2fe4ef1e22ed2fc9d40)), closes [#123](https://github.com/blairham/chaos-lab/issues/123)


### Fixed

* **ci:** give the kube integration tests a deadline with headroom ([#136](https://github.com/blairham/chaos-lab/issues/136)) ([a98aeeb](https://github.com/blairham/chaos-lab/commit/a98aeeb358c7a530f2c36496521cf596bf6196cc)), closes [#135](https://github.com/blairham/chaos-lab/issues/135)
* **ci:** make E2E (kubernetes)'s absence checks able to fail ([#134](https://github.com/blairham/chaos-lab/issues/134)) ([a6b50be](https://github.com/blairham/chaos-lab/commit/a6b50be8d3e81a23539335d666fcfa79f46a5a03)), closes [#130](https://github.com/blairham/chaos-lab/issues/130)
* **run:** -attach-owner finds a kept environment under its owner ([2a90b2f](https://github.com/blairham/chaos-lab/commit/2a90b2f006164ef0322f7cc1b833c300b580f478))
* **run:** an attach by name reads HTTP ports and ready paths from its -stack files ([2a90b2f](https://github.com/blairham/chaos-lab/commit/2a90b2f006164ef0322f7cc1b833c300b580f478))

## [0.14.0](https://github.com/blairham/chaos-lab/compare/v0.13.0...v0.14.0) (2026-12-29)


### ⚠ BREAKING CHANGES

* environments from backends.yaml through the cluster-providers runtime ([#120](https://github.com/blairham/chaos-lab/issues/120))
* rename RigSpec to Stack, and pin the shared wire with a golden test ([#116](https://github.com/blairham/chaos-lab/issues/116))

### Added

* environments from backends.yaml through the cluster-providers runtime ([#120](https://github.com/blairham/chaos-lab/issues/120)) ([c60afb0](https://github.com/blairham/chaos-lab/commit/c60afb06c0af5bba16f4642adf4a32477a0b5a60))
* rename RigSpec to Stack, and pin the shared wire with a golden test ([#116](https://github.com/blairham/chaos-lab/issues/116)) ([f2c6f05](https://github.com/blairham/chaos-lab/commit/f2c6f05697620a45e48050ded89e8390d1b14f51))
* **sdk:** stackrender renders a scenario's Stack into a stack-spec stack ([#117](https://github.com/blairham/chaos-lab/issues/117)) ([bde3320](https://github.com/blairham/chaos-lab/commit/bde3320623be8478c4d5aa2f15973724efae22a4)), closes [#114](https://github.com/blairham/chaos-lab/issues/114)

## [0.13.0](https://github.com/blairham/chaos-lab/compare/v0.12.0...v0.13.0) (2026-12-23)


### Added

* install chaoslab alongside chaos-lab ([#90](https://github.com/blairham/chaos-lab/issues/90)) ([aa0f89d](https://github.com/blairham/chaos-lab/commit/aa0f89defef33b4108e8580244dde6301b98f9b1))

## [0.12.0](https://github.com/blairham/chaos-lab/compare/v0.11.0...v0.12.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **providers:** a provider on PATH is no longer found. Require it in requires.providers, let chaos-lab fetch it, `chaos-lab dev link` a local build, or pass its path to -provider.

### Added

* **providers:** install providers like Terraform: from the registry, never PATH ([#89](https://github.com/blairham/chaos-lab/issues/89)) ([1034f34](https://github.com/blairham/chaos-lab/commit/1034f341f4ec6ddae5e533505ddec5f38c5cdb00))
* **rig:** a build_secrets knob ([#87](https://github.com/blairham/chaos-lab/issues/87)) ([00985d6](https://github.com/blairham/chaos-lab/commit/00985d628a0c1d5669b15c8a768cd18df305c3f1)), closes [#86](https://github.com/blairham/chaos-lab/issues/86)

## [0.11.0](https://github.com/blairham/chaos-lab/compare/v0.10.0...v0.11.0) (2026-12-21)


### Added

* **host:** tear down with a new provider process when the provider died ([#85](https://github.com/blairham/chaos-lab/issues/85)) ([6190404](https://github.com/blairham/chaos-lab/commit/61904044ae63443df306147005b278c9657a008d))
* **kubetarget:** drive ElastiCache with cluster mode enabled ([#83](https://github.com/blairham/chaos-lab/issues/83)) ([6c6583c](https://github.com/blairham/chaos-lab/commit/6c6583c8a00c88f70b417496c1d199c63e70ca9a))
* **kubetarget:** drive MSK clusters with IAM access control ([#81](https://github.com/blairham/chaos-lab/issues/81)) ([d178548](https://github.com/blairham/chaos-lab/commit/d1785482c6e916c6aea398bed095ff8e705c62d2))
* **rig:** knobs for a Kafka quorum, a readiness probe and a TLS control plane ([#84](https://github.com/blairham/chaos-lab/issues/84)) ([0bc1069](https://github.com/blairham/chaos-lab/commit/0bc1069d5fef13dbca16d60a3325cf1b7a2cbbee))

## [0.10.0](https://github.com/blairham/chaos-lab/compare/v0.9.0...v0.10.0) (2026-12-18)


### Added

* style the top-level help like kind-compose's ([#76](https://github.com/blairham/chaos-lab/issues/76)) ([2fad492](https://github.com/blairham/chaos-lab/commit/2fad4923833a05ed02b8a16c91ef60e8d25fce75))

## [0.9.0](https://github.com/blairham/chaos-lab/compare/v0.8.0...v0.9.0) (2026-12-18)


### Added

* keep downloaded providers in chaos-lab's plugin directory, by name ([#74](https://github.com/blairham/chaos-lab/issues/74)) ([f640044](https://github.com/blairham/chaos-lab/commit/f64004486e70c946e5b09997eeda6c22c7ab884a))

## [0.8.0](https://github.com/blairham/chaos-lab/compare/v0.7.0...v0.8.0) (2026-12-18)


### Added

* an example scenario that times how long a dependency can be lost ([#71](https://github.com/blairham/chaos-lab/issues/71)) ([34958a5](https://github.com/blairham/chaos-lab/commit/34958a55cdd50669a6ddf25c2e28f74e94a50f26))
* resolve providers from the plugin registry ([#73](https://github.com/blairham/chaos-lab/issues/73)) ([735e8ca](https://github.com/blairham/chaos-lab/commit/735e8ca78772cd9236e1527f45465c9d0b4d2a2b))

## [0.7.0](https://github.com/blairham/chaos-lab/compare/v0.6.1...v0.7.0) (2026-12-17)


### Added

* an example scenario for a dependency a component can do without ([#69](https://github.com/blairham/chaos-lab/issues/69)) ([017a4f2](https://github.com/blairham/chaos-lab/commit/017a4f20c1c7eb5b35ea32cab952e515247a3e55))
* check that a scenario's result does not depend on the run mode ([#68](https://github.com/blairham/chaos-lab/issues/68)) ([341ea27](https://github.com/blairham/chaos-lab/commit/341ea27788d7a23fa69c9918d89b6ca8c549e983))

## [0.6.1](https://github.com/blairham/chaos-lab/compare/v0.6.0...v0.6.1) (2026-12-17)


### Fixed

* end the run at once when its provider dies ([#63](https://github.com/blairham/chaos-lab/issues/63)) ([4b1bc9b](https://github.com/blairham/chaos-lab/commit/4b1bc9bf290ff947f9179eaaad91b77c4c479745)), closes [#62](https://github.com/blairham/chaos-lab/issues/62)
* say why when an experiment is not recovered ([#67](https://github.com/blairham/chaos-lab/issues/67)) ([a555c42](https://github.com/blairham/chaos-lab/commit/a555c4230d77f8ff49e726a9e1377c8c71a5a39d)), closes [#61](https://github.com/blairham/chaos-lab/issues/61)

## [0.6.0](https://github.com/blairham/chaos-lab/compare/v0.5.0...v0.6.0) (2026-12-17)


### Added

* plugins exit when their host is killed ([#59](https://github.com/blairham/chaos-lab/issues/59)) ([dea9c55](https://github.com/blairham/chaos-lab/commit/dea9c55a70a31fbb606a11aff19225292ed217ab)), closes [#58](https://github.com/blairham/chaos-lab/issues/58)

## [0.5.0](https://github.com/blairham/chaos-lab/compare/v0.4.0...v0.5.0) (2026-12-17)


### Added

* map advertised Kafka broker names to in-cluster Services (kafka.broker_map) ([#56](https://github.com/blairham/chaos-lab/issues/56)) ([a118bbe](https://github.com/blairham/chaos-lab/commit/a118bbe5ac574061c6152dce44eb4267f4a9dc37)), closes [#55](https://github.com/blairham/chaos-lab/issues/55)


### Fixed

* retry the Prometheus probe, and say why container-usage is missing ([#47](https://github.com/blairham/chaos-lab/issues/47)) ([233c4f0](https://github.com/blairham/chaos-lab/commit/233c4f012496f59340a78c8987f2850808eb3271)), closes [#42](https://github.com/blairham/chaos-lab/issues/42)

## [0.4.0](https://github.com/blairham/chaos-lab/compare/v0.3.0...v0.4.0) (2026-12-17)


### Added

* Kafka and Redis primitives on the kube Target ([#46](https://github.com/blairham/chaos-lab/issues/46)) ([f86dd8b](https://github.com/blairham/chaos-lab/commit/f86dd8b42c703414361e861329bfeb3d77743a97))
* run modes, mapped to providers in a config file ([#44](https://github.com/blairham/chaos-lab/issues/44)) ([e3436ee](https://github.com/blairham/chaos-lab/commit/e3436eeca3631cc3cad333831114e03e361ec012)), closes [#43](https://github.com/blairham/chaos-lab/issues/43)

## [0.3.0](https://github.com/blairham/chaos-lab/compare/v0.2.1...v0.3.0) (2026-12-17)


### Added

* match container usage by container ID, and say why a pod is stuck ([#39](https://github.com/blairham/chaos-lab/issues/39)) ([a0c04a9](https://github.com/blairham/chaos-lab/commit/a0c04a993e9c0ad1ee6470cefb3274d053f80a76))

## [0.2.1](https://github.com/blairham/chaos-lab/compare/v0.2.0...v0.2.1) (2026-12-17)


### Fixed

* HttpReady answers 0 while unreachable, and rigs can expose extra ports ([#38](https://github.com/blairham/chaos-lab/issues/38)) ([2a35850](https://github.com/blairham/chaos-lab/commit/2a35850070fa7d1700eb072cfb6b44cdffff1c36))

## [0.2.0](https://github.com/blairham/chaos-lab/compare/v0.1.0...v0.2.0) (2026-12-16)


### Added

* C# scenario SDK, ChaosLab.Sdk ([#24](https://github.com/blairham/chaos-lab/issues/24)) ([bba06a3](https://github.com/blairham/chaos-lab/commit/bba06a3d1edf815da0b5e8e80af0878e5012b12e))
* implement PodMetric on the kube Target ([#28](https://github.com/blairham/chaos-lab/issues/28)) ([dd7dd6f](https://github.com/blairham/chaos-lab/commit/dd7dd6f31073f722f613ed52e1c18a2fa4db1a20)), closes [#7](https://github.com/blairham/chaos-lab/issues/7)
* measure a component's container CPU and memory (ContainerUsage) ([#30](https://github.com/blairham/chaos-lab/issues/30)) ([24f1b98](https://github.com/blairham/chaos-lab/commit/24f1b98fe09516729ba9dd4c77ad8e72ad4dbcdd)), closes [#29](https://github.com/blairham/chaos-lab/issues/29)
* read container CPU and memory from Prometheus ([#35](https://github.com/blairham/chaos-lab/issues/35)) ([a1bd122](https://github.com/blairham/chaos-lab/commit/a1bd122a21a2dc90fa3c19c987a02816c49d1649)), closes [#34](https://github.com/blairham/chaos-lab/issues/34)
* **release:** host the homebrew bottles on GitHub Packages ([#32](https://github.com/blairham/chaos-lab/issues/32)) ([5637ba6](https://github.com/blairham/chaos-lab/commit/5637ba6decc6d339e37157ee4276db0825ee9769))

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
