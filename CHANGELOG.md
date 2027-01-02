# Changelog

## [0.30.0](https://github.com/divmora/code-review-bot/compare/v0.29.0...v0.30.0) (2027-01-01)


### Features

* **review:** review very large changes in parts ([#175](https://github.com/divmora/code-review-bot/issues/175)) ([74aab6d](https://github.com/divmora/code-review-bot/commit/74aab6d7b196aabcc2fe9d2e0e582b96f8a25dba)), refs [#174](https://github.com/divmora/code-review-bot/issues/174)

## [0.29.0](https://github.com/divmora/code-review-bot/compare/v0.28.1...v0.29.0) (2026-12-30)


### Features

* **learn:** say when a rule is only for its own pull request ([#172](https://github.com/divmora/code-review-bot/issues/172)) ([8defafb](https://github.com/divmora/code-review-bot/commit/8defafba39512e2c502af1b903be55e8a49fbb46))

## [0.28.1](https://github.com/divmora/code-review-bot/compare/v0.28.0...v0.28.1) (2026-12-30)


### Bug Fixes

* **review:** count a fix near the reported lines as fixed ([#170](https://github.com/divmora/code-review-bot/issues/170)) ([993abfa](https://github.com/divmora/code-review-bot/commit/993abfab0dd0cef7a1f006e5ec33079b0c7aedbc)), refs [#169](https://github.com/divmora/code-review-bot/issues/169)

## [0.28.0](https://github.com/divmora/code-review-bot/compare/v0.27.4...v0.28.0) (2026-12-30)


### Features

* **review:** set useless PR titles and keep ticket keys ([#167](https://github.com/divmora/code-review-bot/issues/167)) ([165dafa](https://github.com/divmora/code-review-bot/commit/165dafa7975aa9088183b48a569eac27ca020932)), refs [#166](https://github.com/divmora/code-review-bot/issues/166)

## [0.27.4](https://github.com/divmora/code-review-bot/compare/v0.27.3...v0.27.4) (2026-12-30)


### Bug Fixes

* **review:** count files reviewed earlier as part of the change ([#164](https://github.com/divmora/code-review-bot/issues/164)) ([decd8fc](https://github.com/divmora/code-review-bot/commit/decd8fc80ed5aa51e4dd1cb41f52d6b33eae9504)), refs [#163](https://github.com/divmora/code-review-bot/issues/163)

## [0.27.3](https://github.com/divmora/code-review-bot/compare/v0.27.2...v0.27.3) (2026-12-29)


### Bug Fixes

* **review:** recognise a major upgrade when the versions are in different files ([#160](https://github.com/divmora/code-review-bot/issues/160)) ([ec9fbeb](https://github.com/divmora/code-review-bot/commit/ec9fbebf2e189fde4b5706fe8718bd36b61898be)), refs [#159](https://github.com/divmora/code-review-bot/issues/159)
* **vcs:** do a full review after a force-push on GitHub ([#162](https://github.com/divmora/code-review-bot/issues/162)) ([acca420](https://github.com/divmora/code-review-bot/commit/acca42061dcccff52968b81e34fa8838ad71d055)), refs [#157](https://github.com/divmora/code-review-bot/issues/157)

## [0.27.2](https://github.com/divmora/code-review-bot/compare/v0.27.1...v0.27.2) (2026-12-29)


### Bug Fixes

* **vcs:** never take a cut-short list of changed files for the whole change ([#156](https://github.com/divmora/code-review-bot/issues/156)) ([d8f9df7](https://github.com/divmora/code-review-bot/commit/d8f9df700e0801b2aca1ab60f82035c98d009989)), refs [#155](https://github.com/divmora/code-review-bot/issues/155)

## [0.27.1](https://github.com/divmora/code-review-bot/compare/v0.27.0...v0.27.1) (2026-12-28)


### Bug Fixes

* **review:** read .codereview.yaml from the target branch's current head ([#153](https://github.com/divmora/code-review-bot/issues/153)) ([5f03b38](https://github.com/divmora/code-review-bot/commit/5f03b38baeb130c4934cc519fa15480e77b94c0e)), refs [#152](https://github.com/divmora/code-review-bot/issues/152)

## [0.27.0](https://github.com/divmora/code-review-bot/compare/v0.26.1...v0.27.0) (2026-12-28)


### Features

* **review:** approve pull requests that delete an unused library ([#150](https://github.com/divmora/code-review-bot/issues/150)) ([b6c8336](https://github.com/divmora/code-review-bot/commit/b6c83368a6aa4b922cacedaae00900f026b549f5)), refs [#149](https://github.com/divmora/code-review-bot/issues/149)

## [0.26.1](https://github.com/divmora/code-review-bot/compare/v0.26.0...v0.26.1) (2026-12-25)


### Bug Fixes

* **review:** finish the major-upgrade lookups in big repositories ([#147](https://github.com/divmora/code-review-bot/issues/147)) ([db069b8](https://github.com/divmora/code-review-bot/commit/db069b8f0fee8904c141ecbde3b3a84426c5bb83)), refs [#146](https://github.com/divmora/code-review-bot/issues/146)

## [0.26.0](https://github.com/divmora/code-review-bot/compare/v0.25.0...v0.26.0) (2026-12-25)


### Features

* **gitlab:** review files whose diff the API withholds ([#144](https://github.com/divmora/code-review-bot/issues/144)) ([bea6496](https://github.com/divmora/code-review-bot/commit/bea6496e5c26eed77d39ecc3109960706e558c38)), refs [#138](https://github.com/divmora/code-review-bot/issues/138)
* **review:** find calls that a major upgrade breaks, not only removed functions ([#145](https://github.com/divmora/code-review-bot/issues/145)) ([bdf7449](https://github.com/divmora/code-review-bot/commit/bdf744931dff0fbdfc774fd35740eb71d1bedec6))
* **review:** review the riskiest files of a PR over max_files ([#141](https://github.com/divmora/code-review-bot/issues/141)) ([8a056ac](https://github.com/divmora/code-review-bot/commit/8a056acf2dc87ca576585a65e39f3636e436c32c)), refs [#137](https://github.com/divmora/code-review-bot/issues/137)


### Bug Fixes

* **review:** remove score labels when a new commit wasn't reviewed ([#143](https://github.com/divmora/code-review-bot/issues/143)) ([90c0bfa](https://github.com/divmora/code-review-bot/commit/90c0bfa440b08107e11dab77db8374caab20ec69)), refs [#140](https://github.com/divmora/code-review-bot/issues/140)

## [0.25.0](https://github.com/divmora/code-review-bot/compare/v0.24.0...v0.25.0) (2026-12-24)


### Features

* **llm:** support Claude models on Bedrock properly ([#135](https://github.com/divmora/code-review-bot/issues/135)) ([87fab69](https://github.com/divmora/code-review-bot/commit/87fab690030643641b42512453beef01ef745739))

## [0.24.0](https://github.com/divmora/code-review-bot/compare/v0.23.0...v0.24.0) (2026-12-24)


### Features

* **review:** check who reads the state a "goes wrong later" finding rests on ([#131](https://github.com/divmora/code-review-bot/issues/131)) ([cae30e4](https://github.com/divmora/code-review-bot/commit/cae30e4241b7034638e8883129abffeae735120c)), refs [#130](https://github.com/divmora/code-review-bot/issues/130)
* **review:** look up the definitions of constants ([#133](https://github.com/divmora/code-review-bot/issues/133)) ([ed660e2](https://github.com/divmora/code-review-bot/commit/ed660e2f9af29f7e8bd2839876005196b8c84d02))

## [0.23.0](https://github.com/divmora/code-review-bot/compare/v0.22.0...v0.23.0) (2026-12-24)


### Features

* **review:** drop findings that rest on code that doesn't exist ([#125](https://github.com/divmora/code-review-bot/issues/125)) ([65aebbf](https://github.com/divmora/code-review-bot/commit/65aebbf01260a80b9b6434b49e22ea75309862c9))
* **review:** look up what still uses removed definitions ([#127](https://github.com/divmora/code-review-bot/issues/127)) ([8c83988](https://github.com/divmora/code-review-bot/commit/8c83988a9a375f24497954561cd597128a6085f0))

## [0.22.0](https://github.com/divmora/code-review-bot/compare/v0.21.0...v0.22.0) (2026-12-24)


### Features

* **review:** drop findings about files that nothing uses ([#122](https://github.com/divmora/code-review-bot/issues/122)) ([de8e783](https://github.com/divmora/code-review-bot/commit/de8e783886972e8f68b72f97b5990bba0fbf0dce))


### Bug Fixes

* **review:** don't call Go, Java or Ruby files unused because nothing names them ([#124](https://github.com/divmora/code-review-bot/issues/124)) ([3f50211](https://github.com/divmora/code-review-bot/commit/3f50211865ffb0abc5c1d64b40b9b113c157e859))

## [0.21.0](https://github.com/divmora/code-review-bot/compare/v0.20.0...v0.21.0) (2026-12-23)


### Features

* **review:** check replies to earlier findings against the code ([#121](https://github.com/divmora/code-review-bot/issues/121)) ([a3ebd26](https://github.com/divmora/code-review-bot/commit/a3ebd269fac22b13377898a9223cc34b01399b08))


### Bug Fixes

* **review:** count a deleted duplicate as fixed ([#119](https://github.com/divmora/code-review-bot/issues/119)) ([c6ca80c](https://github.com/divmora/code-review-bot/commit/c6ca80c18a4032cd9ff7b64a26b377bcb973f12c))

## [0.20.0](https://github.com/divmora/code-review-bot/compare/v0.19.0...v0.20.0) (2026-12-23)


### Features

* **review:** old problems don't lower the scores ([#116](https://github.com/divmora/code-review-bot/issues/116)) ([1125868](https://github.com/divmora/code-review-bot/commit/11258689339603dafac541124d9437c44d7157e9))


### Bug Fixes

* **review:** ask the verifier again for the findings it skipped ([#118](https://github.com/divmora/code-review-bot/issues/118)) ([cc40366](https://github.com/divmora/code-review-bot/commit/cc40366e795ed0a2c1934c8455021b0d9a3e0e07))

## [0.19.0](https://github.com/divmora/code-review-bot/compare/v0.18.0...v0.19.0) (2026-12-22)


### Features

* **review:** read commit messages, ask fewer questions ([#113](https://github.com/divmora/code-review-bot/issues/113)) ([5e2d1a1](https://github.com/divmora/code-review-bot/commit/5e2d1a1c796100d9d8335d3495356ac4030b8079))
* **review:** show what a change leaves behind and code it cannot see ([#115](https://github.com/divmora/code-review-bot/issues/115)) ([ddc31c1](https://github.com/divmora/code-review-bot/commit/ddc31c193c1524f7a6a52bfec02c08b9236a6f9c))

## [0.18.0](https://github.com/divmora/code-review-bot/compare/v0.17.0...v0.18.0) (2026-12-22)


### Features

* **review:** find uses of functions a major library upgrade removes ([#109](https://github.com/divmora/code-review-bot/issues/109)) ([b8974d9](https://github.com/divmora/code-review-bot/commit/b8974d9a1765bf8d31ee822d2ea1a46d8c5f4993))

## [0.17.0](https://github.com/divmora/code-review-bot/compare/v0.16.2...v0.17.0) (2026-12-22)


### Features

* **review:** review deleted files and deletion-only changes ([#106](https://github.com/divmora/code-review-bot/issues/106)) ([55c7d5d](https://github.com/divmora/code-review-bot/commit/55c7d5d8b876fdc8618e040879c50d73fc506d0f)), refs [#104](https://github.com/divmora/code-review-bot/issues/104)


### Bug Fixes

* **approval:** keep blocking on findings left open by an unrelated push ([#107](https://github.com/divmora/code-review-bot/issues/107)) ([4961f5e](https://github.com/divmora/code-review-bot/commit/4961f5e352fbcfc1fd79020f6d9f1beeca173c34))

## [0.16.2](https://github.com/divmora/code-review-bot/compare/v0.16.1...v0.16.2) (2026-12-22)


### Bug Fixes

* **diagram:** keep whole step text, drop quotes around names and list the command ([#102](https://github.com/divmora/code-review-bot/issues/102)) ([87d03df](https://github.com/divmora/code-review-bot/commit/87d03df10b090bf6d9c4f9950e43240fd9d6faa4))

## [0.16.1](https://github.com/divmora/code-review-bot/compare/v0.16.0...v0.16.1) (2026-12-22)


### Bug Fixes

* **docker:** remove unused pebble binary from the runtime image ([#100](https://github.com/divmora/code-review-bot/issues/100)) ([0621c08](https://github.com/divmora/code-review-bot/commit/0621c0845bbbe90479f277d64b0af1f98be65563))

## [0.16.0](https://github.com/divmora/code-review-bot/compare/v0.15.0...v0.16.0) (2026-12-22)


### Features

* **labels:** preview label settings on a pull request ([#98](https://github.com/divmora/code-review-bot/issues/98)) ([f27f5b3](https://github.com/divmora/code-review-bot/commit/f27f5b35b9ca50ee23fabec0995d5cde777068ff))

## [0.15.0](https://github.com/divmora/code-review-bot/compare/v0.14.0...v0.15.0) (2026-12-22)


### Features

* **labels:** add deny patterns and companion rules ([#97](https://github.com/divmora/code-review-bot/issues/97)) ([29df977](https://github.com/divmora/code-review-bot/commit/29df977a07645b7e6ff7a5c10d76dfb47874f722))
* **labels:** pick the project's own labels for an issue ([#96](https://github.com/divmora/code-review-bot/issues/96)) ([bf9673a](https://github.com/divmora/code-review-bot/commit/bf9673ab545a71de4e0b8a20ef64526c0fdc32ed))


### Bug Fixes

* **approve:** don't approve a PR merged or closed during the review ([#93](https://github.com/divmora/code-review-bot/issues/93)) ([f30523c](https://github.com/divmora/code-review-bot/commit/f30523cf205bd7058de639752eaf56b5db3650a9)), refs [#84](https://github.com/divmora/code-review-bot/issues/84)

## [0.14.0](https://github.com/divmora/code-review-bot/compare/v0.13.0...v0.14.0) (2026-12-21)


### Features

* **llm:** add reasoning_effort and request_fields to model profiles ([#92](https://github.com/divmora/code-review-bot/issues/92)) ([1387a74](https://github.com/divmora/code-review-bot/commit/1387a7414f91f2747d6619e42ec0e72963b4a224)), refs [#86](https://github.com/divmora/code-review-bot/issues/86)
* **review:** share the PR and diff prefix across steps for prompt caching ([#91](https://github.com/divmora/code-review-bot/issues/91)) ([3162ecb](https://github.com/divmora/code-review-bot/commit/3162ecbfbbcddc2623a15b635944327e658ac030)), refs [#86](https://github.com/divmora/code-review-bot/issues/86)


### Bug Fixes

* **llm:** cache only the system prompt on Bedrock and report cache use ([#87](https://github.com/divmora/code-review-bot/issues/87)) ([82b5aa3](https://github.com/divmora/code-review-bot/commit/82b5aa332ac37d0fd7cfd25d17922e8c90ed13cf))

## [0.13.0](https://github.com/divmora/code-review-bot/compare/v0.12.1...v0.13.0) (2026-12-13)


### Features

* **review:** don't post a review when the PR head moved during it ([#82](https://github.com/divmora/code-review-bot/issues/82)) ([851d64d](https://github.com/divmora/code-review-bot/commit/851d64d9f2cea635f79f30d0a62aeeece8b56c9a))

## [0.12.1](https://github.com/divmora/code-review-bot/compare/v0.12.0...v0.12.1) (2026-12-13)


### Bug Fixes

* **review:** check "X is missing" findings against the rest of the PR ([#80](https://github.com/divmora/code-review-bot/issues/80)) ([1ec62b4](https://github.com/divmora/code-review-bot/commit/1ec62b4cd3dcb29892a8b3d76f003c9f74bdf6af)), closes [#79](https://github.com/divmora/code-review-bot/issues/79)

## [0.12.0](https://github.com/divmora/code-review-bot/compare/v0.11.0...v0.12.0) (2026-12-12)


### Features

* **vcs:** report what became of the bot's inline comments ([#77](https://github.com/divmora/code-review-bot/issues/77)) ([ef7b14d](https://github.com/divmora/code-review-bot/commit/ef7b14d26e276cff7cd39deac553bd13c3476afd))

## [0.11.0](https://github.com/divmora/code-review-bot/compare/v0.10.0...v0.11.0) (2026-12-12)


### Features

* **review:** report each finding's verifier verdict and comment link ([#75](https://github.com/divmora/code-review-bot/issues/75)) ([d29471b](https://github.com/divmora/code-review-bot/commit/d29471ba55f099b546b64c03d62fa45809184ebd))

## [0.10.0](https://github.com/divmora/code-review-bot/compare/v0.9.0...v0.10.0) (2026-12-12)


### Features

* **eval:** add codereview eval to measure review quality per model ([#71](https://github.com/divmora/code-review-bot/issues/71)) ([974c0cc](https://github.com/divmora/code-review-bot/commit/974c0cc1436486157d24eb1ddf7487ba157fe585))
* **review:** add cross-file context for reviews and verification ([#74](https://github.com/divmora/code-review-bot/issues/74)) ([0f21f02](https://github.com/divmora/code-review-bot/commit/0f21f020ad59db056a16523c1077c779d0a08edd))


### Bug Fixes

* **docker:** use Ubuntu 26.04 runtime for a patched git (CVE-2026-105437) ([#64](https://github.com/divmora/code-review-bot/issues/64)) ([1a9d252](https://github.com/divmora/code-review-bot/commit/1a9d2523dbb8c3873907258a9d6b17be069a69cf))
* **review:** detect truncated model output and retry instead of a partial review ([#72](https://github.com/divmora/code-review-bot/issues/72)) ([23c755c](https://github.com/divmora/code-review-bot/commit/23c755c43d41381794e660b762b8ec074ab09446)), closes [#67](https://github.com/divmora/code-review-bot/issues/67)
* **review:** tie scores to findings, calibrate severities, check security score before approving ([#73](https://github.com/divmora/code-review-bot/issues/73)) ([bf9c49d](https://github.com/divmora/code-review-bot/commit/bf9c49d50458d4d9e25adbcbec64a336d97c8506))

## [0.9.0](https://github.com/divmora/code-review-bot/compare/v0.8.0...v0.9.0) (2026-11-25)


### ⚠ BREAKING CHANGES

* --commands is removed; set review.commands: true in the operator config instead.
* --approve-block, --approve-min-score and --approve-withdraw are removed; set review.approve.block, min_score and withdraw instead.

### Features

* **config:** let $CODEREVIEW_CONFIG_YAML beat an implicit ./codereview.yaml ([#50](https://github.com/divmora/code-review-bot/issues/50)) ([e430626](https://github.com/divmora/code-review-bot/commit/e430626c0da17e43b69578e833b8cb21eb2591a7)), closes [#49](https://github.com/divmora/code-review-bot/issues/49)
* **config:** set approval, score labels, commit status and fail_on in YAML ([#41](https://github.com/divmora/code-review-bot/issues/41)) ([4d7ba89](https://github.com/divmora/code-review-bot/commit/4d7ba899171273ddd93e506e297905dab1377fef)), closes [#40](https://github.com/divmora/code-review-bot/issues/40)
* move --commands to the operator config (review.commands) ([#48](https://github.com/divmora/code-review-bot/issues/48)) ([d3e66a0](https://github.com/divmora/code-review-bot/commit/d3e66a0bed60ffc2783a0b297de690de555863d6)), closes [#47](https://github.com/divmora/code-review-bot/issues/47)
* remove --approve-block, --approve-min-score and --approve-withdraw ([#44](https://github.com/divmora/code-review-bot/issues/44)) ([15decca](https://github.com/divmora/code-review-bot/commit/15decca54566b5c1bca364712c0bffbe4f8d323f))


### Bug Fixes

* keep learnings from .codereview.yaml ([#54](https://github.com/divmora/code-review-bot/issues/54)) ([59c56c1](https://github.com/divmora/code-review-bot/commit/59c56c1e42b1edcd827007d5b04f7a86f09f438e)), closes [#53](https://github.com/divmora/code-review-bot/issues/53)
* let --profile, --max-comments and --min-severity win over CODEREVIEW_OVERRIDES ([#46](https://github.com/divmora/code-review-bot/issues/46)) ([e4f9f31](https://github.com/divmora/code-review-bot/commit/e4f9f316fe608483bd6a27249f2359689867f153)), closes [#45](https://github.com/divmora/code-review-bot/issues/45)

## [0.8.0](https://github.com/divmora/code-review-bot/compare/v0.7.0...v0.8.0) (2026-11-24)


### Features

* suggest or apply the project's own labels on pull requests ([#38](https://github.com/divmora/code-review-bot/issues/38)) ([12e848a](https://github.com/divmora/code-review-bot/commit/12e848a443531b18ba75a56698f6daaeecc6a04a)), closes [#35](https://github.com/divmora/code-review-bot/issues/35)

## [0.7.0](https://github.com/divmora/code-review-bot/compare/v0.6.1...v0.7.0) (2026-11-24)


### Features

* optional flow diagram of the changed flow in the walkthrough ([#36](https://github.com/divmora/code-review-bot/issues/36)) ([7c49ca9](https://github.com/divmora/code-review-bot/commit/7c49ca963c3e501c8afadbf3c546afaa7427b5b8)), closes [#34](https://github.com/divmora/code-review-bot/issues/34)

## [0.6.1](https://github.com/divmora/code-review-bot/compare/v0.6.0...v0.6.1) (2026-11-23)


### Bug Fixes

* name the web host when the API is reached under another name ([#31](https://github.com/divmora/code-review-bot/issues/31)) ([d0c9d96](https://github.com/divmora/code-review-bot/commit/d0c9d9698202ae2f88b5788120e43d113e30e8b6))

## [0.6.0](https://github.com/divmora/code-review-bot/compare/v0.5.0...v0.6.0) (2026-11-23)


### Features

* only fixed findings raise scores; tell fixed from dismissed ([#24](https://github.com/divmora/code-review-bot/issues/24)) ([dfda305](https://github.com/divmora/code-review-bot/commit/dfda3051e425014229db5b0e326b9480a8eb2632)), closes [#15](https://github.com/divmora/code-review-bot/issues/15)


### Bug Fixes

* give existing score labels their band colour ([#18](https://github.com/divmora/code-review-bot/issues/18)) ([1d97934](https://github.com/divmora/code-review-bot/commit/1d979349ebe634a81ac13abc6e183ff98cde2e22))
* read the walkthrough leniently and don't guess scores when it fails ([#16](https://github.com/divmora/code-review-bot/issues/16)) ([e5a3f06](https://github.com/divmora/code-review-bot/commit/e5a3f06739565901ccd13ad971a0588e404f990d)), closes [#14](https://github.com/divmora/code-review-bot/issues/14)
* **security:** files the review skipped keep the bot from approving ([#27](https://github.com/divmora/code-review-bot/issues/27)) ([7bef50a](https://github.com/divmora/code-review-bot/commit/7bef50ae8cbd768ab85d06faade89ef49d8a4387)), closes [#20](https://github.com/divmora/code-review-bot/issues/20)
* **security:** neutralise GitLab quick actions and mentions in posted text ([#25](https://github.com/divmora/code-review-bot/issues/25)) ([ed3455f](https://github.com/divmora/code-review-bot/commit/ed3455f1175498152a7bc9687ae93f8fe8776caa))
* **security:** read back only the bot's own (or signed) comments as its state ([#28](https://github.com/divmora/code-review-bot/issues/28)) ([d26071f](https://github.com/divmora/code-review-bot/commit/d26071f48fb295d585c32368942e6239af67fc80))
* **security:** send tokens only to their configured host; refuse cross-host redirects ([#29](https://github.com/divmora/code-review-bot/issues/29)) ([4932c78](https://github.com/divmora/code-review-bot/commit/4932c7864952247d3414326008caaf44a67375ba)), closes [#23](https://github.com/divmora/code-review-bot/issues/23)
* **security:** withdraw the bot's approval when a new commit can't be judged ([#26](https://github.com/divmora/code-review-bot/issues/26)) ([0de525e](https://github.com/divmora/code-review-bot/commit/0de525e0e9693f8bcfadee641d9819e3abf9b8e5)), closes [#22](https://github.com/divmora/code-review-bot/issues/22)

## [0.5.0](https://github.com/divmora/code-review-bot/compare/v0.4.1...v0.5.0) (2026-11-23)


### Features

* anchor scores to the previous review so they don't swing between runs ([#12](https://github.com/divmora/code-review-bot/issues/12)) ([f22ebdc](https://github.com/divmora/code-review-bot/commit/f22ebdcb3d8ffd62159ede5abcf4d3846b0a60bc)), closes [#9](https://github.com/divmora/code-review-bot/issues/9)
* approve pull requests when the review passes (--approve) ([#10](https://github.com/divmora/code-review-bot/issues/10)) ([da02e8f](https://github.com/divmora/code-review-bot/commit/da02e8f7a494485c584e2b60331977f06450caae))

## [0.4.1](https://github.com/divmora/code-review-bot/compare/v0.4.0...v0.4.1) (2026-11-22)


### Bug Fixes

* write logs to stdout when CODEREVIEW_RESULT_MARKER is set ([#7](https://github.com/divmora/code-review-bot/issues/7)) ([b10ed4d](https://github.com/divmora/code-review-bot/commit/b10ed4d36a46604b3fd2f19f55b5239b8e17d0fb))

## [0.4.0](https://github.com/divmora/code-review-bot/compare/v0.3.0...v0.4.0) (2026-11-19)


### ⚠ BREAKING CHANGES

* github.com/divmora/code-review-bot/pkg/{llm,config,review,app} are no longer importable. Run the CLI instead; pkg/vcs and pkg/diff remain.

### Features

* drop speculative findings, ask about loosened checks, back scores with findings ([bbda5dc](https://github.com/divmora/code-review-bot/commit/bbda5dc6123afa8f4291e88a3757193dc90742dc))
* make the CLI the only interface and add config validate ([ae5b0f0](https://github.com/divmora/code-review-bot/commit/ae5b0f09a805c994377dfa751751aa3b8137bed1))
* name the bot after the token's user by default ([a2a7467](https://github.com/divmora/code-review-bot/commit/a2a7467554112c20da0248e4fda9c0ffb000f112))
* optional multi-pass reviews; verify repeated findings ([a14704a](https://github.com/divmora/code-review-bot/commit/a14704aa1de5f22c3eb4ed6b299fc8134e782b74))
* team learnings and the learn command ([0af54b4](https://github.com/divmora/code-review-bot/commit/0af54b4e8c4bae6f64ca6ab7adefeb67663482b4))


### Bug Fixes

* skip closed and merged pull requests, keep the description when nothing was reviewed ([eaef244](https://github.com/divmora/code-review-bot/commit/eaef24442c4690d92c10b58fcc20ff7ed2fe8eeb))

## [0.3.0](https://github.com/divmora/code-review-bot/compare/v0.2.0...v0.3.0) (2026-11-19)


### Features

* support Bitbucket Cloud ([1c28e19](https://github.com/divmora/code-review-bot/commit/1c28e1964406fc7dee80ce75659844069c794ce6))

## [0.2.0](https://github.com/divmora/code-review-bot/compare/v0.1.0...v0.2.0) (2026-11-19)


### Features

* initial release of code-review-bot ([78a1cd7](https://github.com/divmora/code-review-bot/commit/78a1cd7a5e2ed9f81f3b803f79ae9d20315efb65))


### Bug Fixes

* satisfy golangci-lint v2 and pin examples to the first release ([30cd3ea](https://github.com/divmora/code-review-bot/commit/30cd3ea3d36a1917071680b5f0aaeae76dd467fc))
