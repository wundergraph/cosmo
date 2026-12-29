# Change Log
Binaries are attached to the github release otherwise all images can be found [here](https://github.com/orgs/wundergraph/packages?repo_name=cosmo)

All notable changes to this project will be documented in this file.
See [Conventional Commits](https://conventionalcommits.org) for commit guidelines.

## [0.70.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.69.2...@wundergraph/composition@0.70.0) (2026-12-27)

### Features

* **composition:** derive interface scopes from the implementations ([#3628](https://github.com/wundergraph/cosmo/issues/3628)) ([584ab90](https://github.com/wundergraph/cosmo/commit/584ab90775eaa93d16efacecf6b4345df63bd323)) (@devsergiy)
* **composition:** propagate authorization between matching interface and object fields ([#3631](https://github.com/wundergraph/cosmo/issues/3631)) ([df5b4ba](https://github.com/wundergraph/cosmo/commit/df5b4bad3b2a3ef82d583b0204fc1c8b4334b295)) (@devsergiy)
* **composition:** validate and compose [@policy](https://github.com/policy) ([#3629](https://github.com/wundergraph/cosmo/issues/3629)) ([0ebeb53](https://github.com/wundergraph/cosmo/commit/0ebeb536b6722c9f55f99025d33f60a68d795fc7)) (@devsergiy)
* write [@policy](https://github.com/policy) requirements into the router configuration ([#3630](https://github.com/wundergraph/cosmo/issues/3630)) ([38e1102](https://github.com/wundergraph/cosmo/commit/38e1102f4a2ae76eb6a37a96cc9ad84b809c472d)) (@devsergiy)

### Bug Fixes

* **composition:** validate nested scope lists in base graphs and contracts ([#3627](https://github.com/wundergraph/cosmo/issues/3627)) ([a1abccd](https://github.com/wundergraph/cosmo/commit/a1abccd0a4e904f49bc49674d3184ef0669a32b5)) (@devsergiy)

## [0.69.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.69.1...@wundergraph/composition@0.69.2) (2026-12-19)

### Bug Fixes

* __typename is a valid selection on [@requires](https://github.com/requires) that returns Union ([#3823](https://github.com/wundergraph/cosmo/issues/3823)) ([2368d96](https://github.com/wundergraph/cosmo/commit/2368d962c28f0b588e0ba16ce1f61a7b3665bf59)) (@Aenimus)

## [0.69.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.69.0...@wundergraph/composition@0.69.1) (2026-12-11)

**Note:** Version bump only for package @wundergraph/composition

## [0.69.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.68.3...@wundergraph/composition@0.69.0) (2026-12-08)

### Features

* **composition:** support cacheTag on entities ([#3341](https://github.com/wundergraph/cosmo/issues/3341)) ([581a0e7](https://github.com/wundergraph/cosmo/commit/581a0e7cf4af675455b1d67d6d8444de09e563b9)) (@ysmolski)

## [0.68.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.68.2...@wundergraph/composition@0.68.3) (2026-12-02)

**Note:** Version bump only for package @wundergraph/composition

## [0.68.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.68.1...@wundergraph/composition@0.68.2) (2026-11-18)

### Bug Fixes

* **deps:** address wgc security advisories ([#3552](https://github.com/wundergraph/cosmo/issues/3552)) ([9c5cdcb](https://github.com/wundergraph/cosmo/commit/9c5cdcbb2a2c3cff282fff3db940306b5710563d)) (@comatory)

## [0.68.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.68.0...@wundergraph/composition@0.68.1) (2026-11-16)

**Note:** Version bump only for package @wundergraph/composition

## [0.68.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.67.1...@wundergraph/composition@0.68.0) (2026-11-12)

### Features

* **composition:** add `deliveryGuarantees` field to `[@edfs](https://github.com/edfs)__kafkaSubscribe` ([#3415](https://github.com/wundergraph/cosmo/issues/3415)) ([ab4500b](https://github.com/wundergraph/cosmo/commit/ab4500b0d5dd46d679d9c55882c0669c214d2bef)) (@dkorittki)

### Bug Fixes

* fix validation of [@interface](https://github.com/interface)Object field arguments ([#3522](https://github.com/wundergraph/cosmo/issues/3522)) ([29fb17d](https://github.com/wundergraph/cosmo/commit/29fb17d6222486baf30f8d3aad810cf465d0d08c)) (@Aenimus)
* return error if implemented arg is not federated ([#3506](https://github.com/wundergraph/cosmo/issues/3506)) ([d2db43f](https://github.com/wundergraph/cosmo/commit/d2db43fec5f04930b4314f32b1e2a8a5de84f24c)) (@Aenimus)

## [0.67.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.67.0...@wundergraph/composition@0.67.1) (2026-11-10)

**Note:** Version bump only for package @wundergraph/composition

## [0.67.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.66.3...@wundergraph/composition@0.67.0) (2026-11-09)

### Features

* **composition:** support [@cache](https://github.com/cache)Tag on root fields ([#3131](https://github.com/wundergraph/cosmo/issues/3131)) ([cc790f2](https://github.com/wundergraph/cosmo/commit/cc790f20a8f7c701438038941bdf00543e91c29c)) (@SkArchon)

### Bug Fixes

* client schema should remove invalid field arguments ([#3489](https://github.com/wundergraph/cosmo/issues/3489)) ([d0bdafd](https://github.com/wundergraph/cosmo/commit/d0bdafd4e782ac80e4b56f0147800fef9af42d14)) (@Aenimus)

## [0.66.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.66.2...@wundergraph/composition@0.66.3) (2026-11-09)

**Note:** Version bump only for package @wundergraph/composition

## [0.66.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.66.1...@wundergraph/composition@0.66.2) (2026-11-05)

### Bug Fixes

* remove [@defer](https://github.com/defer) defs/refs from schemas ([#3473](https://github.com/wundergraph/cosmo/issues/3473)) ([d1139d3](https://github.com/wundergraph/cosmo/commit/d1139d3b2417f8cf7b433ba2857fc8cd0d4a0057)) (@Aenimus)

## [0.66.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.66.0...@wundergraph/composition@0.66.1) (2026-10-21)

### Bug Fixes

* dropped client enum value descriptions ([#3388](https://github.com/wundergraph/cosmo/issues/3388)) ([eaf9ef1](https://github.com/wundergraph/cosmo/commit/eaf9ef1bba2a7f509759f3c4993c47731bba2835)) (@Aenimus)

## [0.66.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.65.2...@wundergraph/composition@0.66.0) (2026-10-19)

### Features

* descriptive error for inconsistent enums used as input and output ([#3313](https://github.com/wundergraph/cosmo/issues/3313)) ([73f0017](https://github.com/wundergraph/cosmo/commit/73f001743fc0216a53f3e4d367ccc5af10be9aa9)) (@alepane21)

## [0.65.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.65.1...@wundergraph/composition@0.65.2) (2026-09-28)

### Bug Fixes

* strip context arguments and internal scalars from federated schemas ([#3229](https://github.com/wundergraph/cosmo/issues/3229)) ([3f52fcc](https://github.com/wundergraph/cosmo/commit/3f52fcc9b321baedcdf4e984d09532abe7d786f5)) (@gausie)

## [0.65.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.65.0...@wundergraph/composition@0.65.1) (2026-09-16)

### Bug Fixes

* restore lint autofix ([#3242](https://github.com/wundergraph/cosmo/issues/3242)) ([cd65459](https://github.com/wundergraph/cosmo/commit/cd654597c46d77fcbc0c44b2352fef177f6ccec6)) (@comatory)

# [0.65.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.64.1...@wundergraph/composition@0.65.0) (2026-09-14)

### Features

* wgc router compose supports contracts ([#3240](https://github.com/wundergraph/cosmo/issues/3240)) ([4311d09](https://github.com/wundergraph/cosmo/commit/4311d097529e24038391f9897070482c100dec12)) (@Aenimus)

## [0.64.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.64.0...@wundergraph/composition@0.64.1) (2026-09-09)

### Bug Fixes

* add repeatable to [@context](https://github.com/context) ([#3228](https://github.com/wundergraph/cosmo/issues/3228)) ([a19b871](https://github.com/wundergraph/cosmo/commit/a19b8712067806871f82ef033ea376a8679651fa)) (@Aenimus)

# [0.64.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.63.4...@wundergraph/composition@0.64.0) (2026-09-09)

### Features

* add minimal support for newer federation directives ([#3223](https://github.com/wundergraph/cosmo/issues/3223)) ([adade22](https://github.com/wundergraph/cosmo/commit/adade22b3745a6645961ab5330214ab1e9c1b68b)) (@Aenimus)

## [0.63.4](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.63.3...@wundergraph/composition@0.63.4) (2026-09-08)

**Note:** Version bump only for package @wundergraph/composition

## [0.63.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.63.2...@wundergraph/composition@0.63.3) (2026-08-11)

### Bug Fixes

* allow fields marked with `[@inaccessible](https://github.com/inaccessible)` to be used in `SubscriptionFilter` ([#3142](https://github.com/wundergraph/cosmo/issues/3142)) ([a3621f9](https://github.com/wundergraph/cosmo/commit/a3621f97e318b4684b85c7f753c2f4856332af8d)) (@wilsonrivera)

## [0.63.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.63.1...@wundergraph/composition@0.63.2) (2026-07-29)

### Bug Fixes

* executable directive definitions missing in client schema ([#3123](https://github.com/wundergraph/cosmo/issues/3123)) ([207203b](https://github.com/wundergraph/cosmo/commit/207203bd28d93baf63707d62e70a3e4ff06b5675)) (@comatory)

## [0.63.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.63.0...@wundergraph/composition@0.63.1) (2026-07-14)

### Bug Fixes

* **composition:** change how interface field selections are validated… ([#3027](https://github.com/wundergraph/cosmo/issues/3027)) ([0b32412](https://github.com/wundergraph/cosmo/commit/0b324123adc6007136b74b528be29b6bc0f913ca)) (@Aenimus)

# [0.63.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.62.2...@wundergraph/composition@0.63.0) (2026-07-02)

### Features

* **composition:** support [@provides](https://github.com/provides) on fields returning a Union type ([#3026](https://github.com/wundergraph/cosmo/issues/3026)) ([8fd5a7c](https://github.com/wundergraph/cosmo/commit/8fd5a7c3dba68178ad2704d84e7ec6d9e1ae35c4)) (@Aenimus)

## [0.62.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.62.0...@wundergraph/composition@0.62.2) (2026-06-26)

### Bug Fixes

* patch bump published npm packages ([#3021](https://github.com/wundergraph/cosmo/issues/3021)) ([f144989](https://github.com/wundergraph/cosmo/commit/f144989f69d58983fea7f74077c1a393395b1a4c)) (@gmas)

# [0.62.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.61.0...@wundergraph/composition@0.62.0) (2026-06-25)

### Features

* **composition:** support in/exclude contract tags simultaneously ([#3016](https://github.com/wundergraph/cosmo/issues/3016)) ([c132b32](https://github.com/wundergraph/cosmo/commit/c132b32192db217ca058b5f50f1b8c56613af63e)) (@Aenimus)

# [0.61.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.60.0...@wundergraph/composition@0.61.0) (2026-06-23)

### Features

* **composition:** [@openfed](https://github.com/openfed)__cachePopulate directive (3/5) ([#2984](https://github.com/wundergraph/cosmo/issues/2984)) ([a8cc2af](https://github.com/wundergraph/cosmo/commit/a8cc2afa7767c35b71ac4ebd18e2a9e1cc381a66)) (@SkArchon)

# [0.60.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.59.2...@wundergraph/composition@0.60.0) (2026-06-22)

### Features

* **composition:** [@openfed](https://github.com/openfed)__cacheInvalidate directive (2/5) ([#2983](https://github.com/wundergraph/cosmo/issues/2983)) ([19bbbe5](https://github.com/wundergraph/cosmo/commit/19bbbe5659011ef4536fe43edbb1ae313bda91e3)) (@SkArchon)
* **composition:** [@openfed](https://github.com/openfed)__entityCache directive (1/5) ([#2980](https://github.com/wundergraph/cosmo/issues/2980)) ([2075164](https://github.com/wundergraph/cosmo/commit/2075164f18ee0cf953effdef2a031c59b3e8d112)) (@SkArchon)

## [0.59.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.59.1...@wundergraph/composition@0.59.2) (2026-06-19)

### Bug Fixes

* **composition:** composed directive versions should not override dir… ([#2992](https://github.com/wundergraph/cosmo/issues/2992)) ([6cb341b](https://github.com/wundergraph/cosmo/commit/6cb341bd2bb5f687fa462627b4e5cb623a73b89a)) (@Aenimus)

## [0.59.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.59.0...@wundergraph/composition@0.59.1) (2026-06-18)

### Bug Fixes

* **composition:** propagate composed directives regardless of subgrap… ([#2981](https://github.com/wundergraph/cosmo/issues/2981)) ([04f5d0a](https://github.com/wundergraph/cosmo/commit/04f5d0a51013e1bee181ae5fc07b5e92dd78ce36)) (@Aenimus)

# [0.59.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.58.4...@wundergraph/composition@0.59.0) (2026-05-18)

### Features

* support dot-path in slicingArguments ([#2801](https://github.com/wundergraph/cosmo/issues/2801)) ([aec1738](https://github.com/wundergraph/cosmo/commit/aec1738c071e028893239b6c4f9bf492cf175f36)) (@ysmolski)

## [0.58.4](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.58.3...@wundergraph/composition@0.58.4) (2026-05-14)

### Bug Fixes

* **composition:** apply subscription filters on union and interface return types ([#2797](https://github.com/wundergraph/cosmo/issues/2797)) ([4c91d4f](https://github.com/wundergraph/cosmo/commit/4c91d4fd7420b19b2e9aa0dd382ba7e1c95b85a3)) (@jensneuse)

## [0.58.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.58.2...@wundergraph/composition@0.58.3) (2026-05-07)

**Note:** Version bump only for package @wundergraph/composition

## [0.58.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.58.1...@wundergraph/composition@0.58.2) (2026-05-01)

### Bug Fixes

* import set methods explicitly ([#2812](https://github.com/wundergraph/cosmo/issues/2812)) ([aa5cae1](https://github.com/wundergraph/cosmo/commit/aa5cae10723fef95fceaa89995233529c39dbc01)) (@Aenimus)

## [0.58.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.58.0...@wundergraph/composition@0.58.1) (2026-05-01)

**Note:** Version bump only for package @wundergraph/composition

# [0.58.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.57.0...@wundergraph/composition@0.58.0) (2026-04-29)

### Features

* centralize TS dependency management via catalogs ([#2782](https://github.com/wundergraph/cosmo/issues/2782)) ([a6a6956](https://github.com/wundergraph/cosmo/commit/a6a69565727f01a942a16e6d560d0fedabcb531e)) (@comatory)
* **router:** support costs on arguments of directives ([#2781](https://github.com/wundergraph/cosmo/issues/2781)) ([b70a55b](https://github.com/wundergraph/cosmo/commit/b70a55b85b3f50468e3d1218d6746d51cc1b4733)) (@ysmolski)

# [0.57.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.56.0...@wundergraph/composition@0.57.0) (2026-04-24)

### Features

* update `lodash` and `lodash-es` ([#2780](https://github.com/wundergraph/cosmo/issues/2780)) ([bbf1e38](https://github.com/wundergraph/cosmo/commit/bbf1e38b3a346363fe742801f2982dbafb267454)) (@wilsonrivera)

# [0.56.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.55.1...@wundergraph/composition@0.56.0) (2026-04-15)

### Features

* allow string kind enum default values ([#2767](https://github.com/wundergraph/cosmo/issues/2767)) ([addfbc6](https://github.com/wundergraph/cosmo/commit/addfbc6747114b5afb8720426c30874a42ab7efa)) (@Aenimus)

## [0.55.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.55.0...@wundergraph/composition@0.55.1) (2026-04-14)

### Bug Fixes

* allow interface subtype for implemented interface fields ([#2764](https://github.com/wundergraph/cosmo/issues/2764)) ([8fe04a8](https://github.com/wundergraph/cosmo/commit/8fe04a835ce0bbb8f1ab9ded2ed3ef93fe59ee10)) (@Aenimus)
* short-circuit before propagating non-fully validated resolvabili… ([#2759](https://github.com/wundergraph/cosmo/issues/2759)) ([b39e30e](https://github.com/wundergraph/cosmo/commit/b39e30ee72fe594c94f65445c1d362345ca54f63)) (@Aenimus)

# [0.55.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.54.1...@wundergraph/composition@0.55.0) (2026-04-02)

### Features

* fix long composition errors ([#2728](https://github.com/wundergraph/cosmo/issues/2728)) ([d376585](https://github.com/wundergraph/cosmo/commit/d37658546d5678e9f5a6e8a386e297a6061c57f6)) (@wilsonrivera)

## [0.54.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.54.0...@wundergraph/composition@0.54.1) (2026-03-18)

**Note:** Version bump only for package @wundergraph/composition

# [0.54.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.53.0...@wundergraph/composition@0.54.0) (2026-03-17)

### Features

* expose costs ([#2470](https://github.com/wundergraph/cosmo/issues/2470)) ([d43aa40](https://github.com/wundergraph/cosmo/commit/d43aa40f2429fbb212e5618cd5586774e1b6ae7e)) (@ysmolski)

# [0.53.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.52.0...@wundergraph/composition@0.53.0) (2026-03-10)

### Features

* add composition options ([#2595](https://github.com/wundergraph/cosmo/issues/2595)) ([1cba9ab](https://github.com/wundergraph/cosmo/commit/1cba9ab997a64e8bea18a7f6f01507f2ec2dd82b)) (@Aenimus)

# [0.52.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.51.2...@wundergraph/composition@0.52.0) (2026-03-05)

### Features

* add format script + optional git hooks ([#2579](https://github.com/wundergraph/cosmo/issues/2579)) ([edabd2b](https://github.com/wundergraph/cosmo/commit/edabd2bd8f775c5717ca785f16616cff6f7ae039)) (@comatory)

## [0.51.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.51.1...@wundergraph/composition@0.51.2) (2026-02-28)

### Bug Fixes

* handle fully external, unresolvable entity keys ([#2568](https://github.com/wundergraph/cosmo/issues/2568)) ([3168ab0](https://github.com/wundergraph/cosmo/commit/3168ab04eba3ca2c8ba353a8e7e6419fd62ae1c7)) (@Aenimus)

## [0.51.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.51.0...@wundergraph/composition@0.51.1) (2026-02-12)

### Bug Fixes

* do not re-evaluate internal graph nodes if all its descendants a… ([#2499](https://github.com/wundergraph/cosmo/issues/2499)) ([2fa2dfd](https://github.com/wundergraph/cosmo/commit/2fa2dfd35b78b0e84fa18dcb99590cdee5abec08)) (@Aenimus)

# [0.51.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.50.0...@wundergraph/composition@0.51.0) (2026-02-09)

### Features

* update @graphql-tools/utils version to 11.0.0 ([#2495](https://github.com/wundergraph/cosmo/issues/2495)) ([526b1a4](https://github.com/wundergraph/cosmo/commit/526b1a498ae709b67ec37626bfc665babafd8aa8)) (@thisisnithin)

# [0.50.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.49.2...@wundergraph/composition@0.50.0) (2026-01-20)

### Features

* add an explanation on how to deal when adding a value to a shared enum ([#2456](https://github.com/wundergraph/cosmo/issues/2456)) ([57dc1b9](https://github.com/wundergraph/cosmo/commit/57dc1b90e07d09a25f8887c46eb73622362ff752)) (@alepane21)

## [0.49.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.49.1...@wundergraph/composition@0.49.2) (2026-01-16)

### Bug Fixes

* operation validation false positives ([#2460](https://github.com/wundergraph/cosmo/issues/2460)) ([057e762](https://github.com/wundergraph/cosmo/commit/057e7621c777b961854bd0472e73a5da0e9e5186)) (@Aenimus)

## [0.49.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.49.0...@wundergraph/composition@0.49.1) (2026-01-09)

**Note:** Version bump only for package @wundergraph/composition

# [0.49.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.48.5...@wundergraph/composition@0.49.0) (2025-12-15)

### Features

* add coverage for other services with tests ([#2405](https://github.com/wundergraph/cosmo/issues/2405)) ([a53bb35](https://github.com/wundergraph/cosmo/commit/a53bb351336dc400b8b28b235a28725704a83919)) (@SkArchon)

## [0.48.5](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.48.4...@wundergraph/composition@0.48.5) (2025-11-20)

### Bug Fixes

* support __typename in field sets ([#2348](https://github.com/wundergraph/cosmo/issues/2348)) ([c25f3f3](https://github.com/wundergraph/cosmo/commit/c25f3f3f0ab282976dcae1852695326f92b48ca7)) (@Aenimus)

## [0.48.4](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.48.3...@wundergraph/composition@0.48.4) (2025-11-17)

**Note:** Version bump only for package @wundergraph/composition

## [0.48.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.48.2...@wundergraph/composition@0.48.3) (2025-11-13)

**Note:** Version bump only for package @wundergraph/composition

## [0.48.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.48.1...@wundergraph/composition@0.48.2) (2025-11-12)

### Bug Fixes

* revert propagating schema extension node to router ([#2328](https://github.com/wundergraph/cosmo/issues/2328)) ([dcb6b3b](https://github.com/wundergraph/cosmo/commit/dcb6b3b680dfc616f6e86968f62c6494f83ee8ed)) (@Aenimus)

## [0.48.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.48.0...@wundergraph/composition@0.48.1) (2025-11-12)

**Note:** Version bump only for package @wundergraph/composition

# [0.48.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.47.2...@wundergraph/composition@0.48.0) (2025-11-11)

### Features

* initial support for field resolvers in connect ([#2290](https://github.com/wundergraph/cosmo/issues/2290)) ([6f28c5d](https://github.com/wundergraph/cosmo/commit/6f28c5d203ef4fd95db83dfe22143e565df6d463)) (@Noroth)

## [0.47.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.47.1...@wundergraph/composition@0.47.2) (2025-10-29)

**Note:** Version bump only for package @wundergraph/composition

## [0.47.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.47.0...@wundergraph/composition@0.47.1) (2025-10-23)

### Bug Fixes

* handle internal graph edge case with shared root field and nested entities ([#2298](https://github.com/wundergraph/cosmo/issues/2298)) ([3a50788](https://github.com/wundergraph/cosmo/commit/3a50788408b268e914d17b1f4a16e252022d2306)) (@wilsonrivera)

# [0.47.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.46.4...@wundergraph/composition@0.47.0) (2025-10-17)

### Features

* expose subgraph defined directives ([#2287](https://github.com/wundergraph/cosmo/issues/2287)) ([d77a760](https://github.com/wundergraph/cosmo/commit/d77a760fc42d9d537ce2a9af9144a2fd05bb5bf6)) (@wilsonrivera)

## [0.46.4](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.46.3...@wundergraph/composition@0.46.4) (2025-10-16)

**Note:** Version bump only for package @wundergraph/composition

## [0.46.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.46.2...@wundergraph/composition@0.46.3) (2025-10-10)

### Bug Fixes

* propagate [@openfed](https://github.com/openfed)__requireFetchReasons on Interfaces ([#2256](https://github.com/wundergraph/cosmo/issues/2256)) ([2a31f95](https://github.com/wundergraph/cosmo/commit/2a31f95f2c184bab5f9b02fef27ba2961c9f9e8c)) (@Aenimus)

## [0.46.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.46.1...@wundergraph/composition@0.46.2) (2025-10-03)

**Note:** Version bump only for package @wundergraph/composition

## [0.46.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.46.0...@wundergraph/composition@0.46.1) (2025-10-01)

### Bug Fixes

* internal graph bugs ([#2240](https://github.com/wundergraph/cosmo/issues/2240)) ([7f2e3f4](https://github.com/wundergraph/cosmo/commit/7f2e3f46a777640e3146f5950cac6b6d46688b17)) (@Aenimus)

# [0.46.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.45.0...@wundergraph/composition@0.46.0) (2025-09-22)

### Bug Fixes

* print client schema with select directives ([#2232](https://github.com/wundergraph/cosmo/issues/2232)) ([fe41836](https://github.com/wundergraph/cosmo/commit/fe4183640a008b328807f6d0f8a6557ec7b03245)) (@Aenimus)

### Features

* add [@one](https://github.com/one)Of composition support ([#2225](https://github.com/wundergraph/cosmo/issues/2225)) ([9a55be8](https://github.com/wundergraph/cosmo/commit/9a55be87e97c2f130cb783873f069eb5bda9ceb1)) (@Aenimus)

# [0.45.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.44.0...@wundergraph/composition@0.45.0) (2025-09-16)

### Features

* add [@semantic](https://github.com/semantic)NonNull support ([#2221](https://github.com/wundergraph/cosmo/issues/2221)) ([933d9f7](https://github.com/wundergraph/cosmo/commit/933d9f784c09ab7c396c48e469bdf73089a9e4ce)) (@Aenimus)

# [0.44.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.43.3...@wundergraph/composition@0.44.0) (2025-09-10)

### Features

* implement openfed__requireFetchReasons ([#2170](https://github.com/wundergraph/cosmo/issues/2170)) ([cfb097f](https://github.com/wundergraph/cosmo/commit/cfb097fb6ccc29a81cfca55fec6b71fdf6e1b61c)) (@Aenimus)

## [0.43.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.43.2...@wundergraph/composition@0.43.3) (2025-08-18)

### Bug Fixes

* propagate [@external](https://github.com/external) interface object fields ([#2145](https://github.com/wundergraph/cosmo/issues/2145)) ([783f875](https://github.com/wundergraph/cosmo/commit/783f875850e83f13bccb8b89faf2a87e69304537)) (@Aenimus)

## [0.43.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.43.1...@wundergraph/composition@0.43.2) (2025-08-07)

**Note:** Version bump only for package @wundergraph/composition

## [0.43.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.43.0...@wundergraph/composition@0.43.1) (2025-08-06)

### Bug Fixes

* interface object implementing entity interface ([#2117](https://github.com/wundergraph/cosmo/issues/2117)) ([e999a8c](https://github.com/wundergraph/cosmo/commit/e999a8c8e34dd39f5e6718503e2f5f6bd1903f3e)) (@Aenimus)

# [0.43.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.42.2...@wundergraph/composition@0.43.0) (2025-07-21)

### Features

* add disable resolvability validation flag ([#2065](https://github.com/wundergraph/cosmo/issues/2065)) ([0c920cc](https://github.com/wundergraph/cosmo/commit/0c920cc95065099667fc378b50e9278e8a99c286)) (@Aenimus)

## [0.42.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.42.1...@wundergraph/composition@0.42.2) (2025-07-03)

**Note:** Version bump only for package @wundergraph/composition

## [0.42.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.42.0...@wundergraph/composition@0.42.1) (2025-07-03)

**Note:** Version bump only for package @wundergraph/composition

# [0.42.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.41.1...@wundergraph/composition@0.42.0) (2025-06-30)

### Features

* add isVersionTwo to SubgraphConfig ([#1997](https://github.com/wundergraph/cosmo/issues/1997)) ([09baaa8](https://github.com/wundergraph/cosmo/commit/09baaa8a3d4c963f1278fe672b3d55bce1346294)) (@wilsonrivera)

## [0.41.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.41.0...@wundergraph/composition@0.41.1) (2025-06-26)

### Bug Fixes

* force release ([#1991](https://github.com/wundergraph/cosmo/issues/1991)) ([ea07353](https://github.com/wundergraph/cosmo/commit/ea07353b82fcbecedfe07b97bef109f28b2e286c)) (@alepane21)

# [0.41.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.40.0...@wundergraph/composition@0.41.0) (2025-06-26)

### Features

* add redis pubsub support to EDFS ([#1810](https://github.com/wundergraph/cosmo/issues/1810)) ([8f294b6](https://github.com/wundergraph/cosmo/commit/8f294b62c14e9cae7e1ad85e65b0ca3ada0bcfbb)) (@alepane21)

# [0.40.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.39.2...@wundergraph/composition@0.40.0) (2025-06-02)

### Features

* add named type kind to data ([#1921](https://github.com/wundergraph/cosmo/issues/1921)) ([cfda0ae](https://github.com/wundergraph/cosmo/commit/cfda0aed8214a073ebd040a07290304095b9d26d)) (@Aenimus)

## [0.39.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.39.1...@wundergraph/composition@0.39.2) (2025-05-24)

### Bug Fixes

* multiple interface object implementations ([#1892](https://github.com/wundergraph/cosmo/issues/1892)) ([1d0229c](https://github.com/wundergraph/cosmo/commit/1d0229c1b625c7ed275fac73a7a9e7fc32e7ee59)) (@Aenimus)

## [0.39.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.39.0...@wundergraph/composition@0.39.1) (2025-05-02)

### Bug Fixes

* vite vulnerability ([#1823](https://github.com/wundergraph/cosmo/issues/1823)) ([05d5300](https://github.com/wundergraph/cosmo/commit/05d53004612958fe1dab2c292ec89ac4ac686b61)) (@JivusAyrus)

# [0.39.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.38.1...@wundergraph/composition@0.39.0) (2025-04-15)

### Features

* track subgraph names for unions and scalars ([#1788](https://github.com/wundergraph/cosmo/issues/1788)) ([de8ae0c](https://github.com/wundergraph/cosmo/commit/de8ae0cfcbdfc296cbfc54448a540c4613fcb632)) (@thisisnithin)

## [0.38.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.38.0...@wundergraph/composition@0.38.1) (2025-03-28)

### Bug Fixes

* authorization directive cascading ([#1733](https://github.com/wundergraph/cosmo/issues/1733)) ([0199fb5](https://github.com/wundergraph/cosmo/commit/0199fb5f88104a585b74a79638f54f1a3b812436)) (@Aenimus)

# [0.38.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.37.3...@wundergraph/composition@0.38.0) (2025-03-25)

### Features

* add map of key field sets to which some key field coords contri… ([#1717](https://github.com/wundergraph/cosmo/issues/1717)) ([02f05e2](https://github.com/wundergraph/cosmo/commit/02f05e28e76078a098ddc4a8562d392faa74e1f9)) (@Aenimus)

## [0.37.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.37.2...@wundergraph/composition@0.37.3) (2025-03-19)

### Bug Fixes

* meta data upsertion ([#1707](https://github.com/wundergraph/cosmo/issues/1707)) ([42649f2](https://github.com/wundergraph/cosmo/commit/42649f2c81d787fcb364329f70d15d27fe8e1cbf)) (@Aenimus)

## [0.37.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.37.1...@wundergraph/composition@0.37.2) (2025-03-11)

**Note:** Version bump only for package @wundergraph/composition

## [0.37.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.37.0...@wundergraph/composition@0.37.1) (2025-02-27)

### Bug Fixes

* ignore [@external](https://github.com/external) on entity extension key fields ([#1611](https://github.com/wundergraph/cosmo/issues/1611)) ([b10cf69](https://github.com/wundergraph/cosmo/commit/b10cf69a7df2c5305e66fe744514a605c9a06505)) (@Aenimus)

# [0.37.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.36.1...@wundergraph/composition@0.37.0) (2025-02-17)

### Features

* add composition versioning ([#1575](https://github.com/wundergraph/cosmo/issues/1575)) ([ee32cbb](https://github.com/wundergraph/cosmo/commit/ee32cbb3dbe7c46fa984920bbd95e4a00d01c9c3)) (@Aenimus)

## [0.36.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.36.0...@wundergraph/composition@0.36.1) (2025-02-06)

### Bug Fixes

* allow integer to Float input coercion ([#1572](https://github.com/wundergraph/cosmo/issues/1572)) ([51c3d8e](https://github.com/wundergraph/cosmo/commit/51c3d8e11b6360f583f1809e2360c652a91659c6)) (@Aenimus)

# [0.36.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.35.0...@wundergraph/composition@0.36.0) (2025-02-05)

### Features

* implement [@openfed](https://github.com/openfed)__configureDescription ([#1568](https://github.com/wundergraph/cosmo/issues/1568)) ([28398c1](https://github.com/wundergraph/cosmo/commit/28398c19afb33dfad816c3779024d6edb5047c84)) (@Aenimus)

# [0.35.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.34.0...@wundergraph/composition@0.35.0) (2025-01-24)

### Features

* add compatibility handshake between router and execution config ([#1534](https://github.com/wundergraph/cosmo/issues/1534)) ([4b8d60a](https://github.com/wundergraph/cosmo/commit/4b8d60ac48e1777069d68407ce72ea1d813155ca)) (@Aenimus)

# [0.34.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.33.1...@wundergraph/composition@0.34.0) (2025-01-08)

### Features

* expose type data and record subgraphs for enums ([#1495](https://github.com/wundergraph/cosmo/issues/1495)) ([9e13f28](https://github.com/wundergraph/cosmo/commit/9e13f28c0a90b0d2f335c9b31f35e728c4a1799c)) (@thisisnithin)

## [0.33.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.33.0...@wundergraph/composition@0.33.1) (2024-12-18)

### Bug Fixes

* edfs__NatsStreamConfiguration validation ([#1456](https://github.com/wundergraph/cosmo/issues/1456)) ([d453eab](https://github.com/wundergraph/cosmo/commit/d453eab5c72dedcb4d9d1c3f5adb11865f7017af)) (@alepane21)

# [0.33.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.32.1...@wundergraph/composition@0.33.0) (2024-12-17)

### Features

* edfs nats create bespoke consumer ([#1443](https://github.com/wundergraph/cosmo/issues/1443)) ([af97af7](https://github.com/wundergraph/cosmo/commit/af97af71af0eb2de20dd5a0e0bc8cc454f1b0e38)) (@alepane21)

## [0.32.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.32.0...@wundergraph/composition@0.32.1) (2024-12-06)

### Bug Fixes

* update packages to address vulnerabilities ([#1411](https://github.com/wundergraph/cosmo/issues/1411)) ([7e84900](https://github.com/wundergraph/cosmo/commit/7e84900ed705164d69c99afcf5a698b3298fb6ad)) (@JivusAyrus)

# [0.32.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.31.1...@wundergraph/composition@0.32.0) (2024-11-21)

### Features

* add validation for V2 [@external](https://github.com/external) directive ([#1392](https://github.com/wundergraph/cosmo/issues/1392)) ([d2a8f73](https://github.com/wundergraph/cosmo/commit/d2a8f73e1c47b62a435ddacc3ceffd7d7abd7b9f)) (@Aenimus)

## [0.31.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.31.0...@wundergraph/composition@0.31.1) (2024-11-14)

### Bug Fixes

* add validation for edfs arguments ([#1368](https://github.com/wundergraph/cosmo/issues/1368)) ([3a90563](https://github.com/wundergraph/cosmo/commit/3a90563346a74e574c70848474aec3d5ce811b61)) (@alepane21)

# [0.31.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.30.1...@wundergraph/composition@0.31.0) (2024-11-13)

### Features

* add subgraph property to Warnings ([#1355](https://github.com/wundergraph/cosmo/issues/1355)) ([cacc0f3](https://github.com/wundergraph/cosmo/commit/cacc0f3c01673b7bf1ea8d20305d04939ca3351e)) (@Aenimus)

## [0.30.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.30.0...@wundergraph/composition@0.30.1) (2024-11-07)

**Note:** Version bump only for package @wundergraph/composition

# [0.30.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.29.4...@wundergraph/composition@0.30.0) (2024-10-28)

### Features

* add missing indexes, upgrade drizzle ([#1309](https://github.com/wundergraph/cosmo/issues/1309)) ([5b022e5](https://github.com/wundergraph/cosmo/commit/5b022e51ca6c9378377a7fb35fc4b2ddaad1ad06)) (@StarpTech)

## [0.29.4](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.29.3...@wundergraph/composition@0.29.4) (2024-10-24)

**Note:** Version bump only for package @wundergraph/composition

## [0.29.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.29.2...@wundergraph/composition@0.29.3) (2024-10-16)

### Bug Fixes

* another case for ancestor tag propagation ([#1273](https://github.com/wundergraph/cosmo/issues/1273)) ([2ad85b0](https://github.com/wundergraph/cosmo/commit/2ad85b0d042acbbbfd3b92983ce68053a5e3945d)) (@Aenimus)

## [0.29.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.29.1...@wundergraph/composition@0.29.2) (2024-10-15)

### Bug Fixes

* propagate ancestor exclude tags ([#1272](https://github.com/wundergraph/cosmo/issues/1272)) ([b008d45](https://github.com/wundergraph/cosmo/commit/b008d4510ca004839c2d746d05f4e3173b01d748)) (@Aenimus)

## [0.29.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.29.0...@wundergraph/composition@0.29.1) (2024-10-14)

**Note:** Version bump only for package @wundergraph/composition

# [0.29.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.28.5...@wundergraph/composition@0.29.0) (2024-09-19)

### Features

* add graph pruning ([#1133](https://github.com/wundergraph/cosmo/issues/1133)) ([b5718cd](https://github.com/wundergraph/cosmo/commit/b5718cd66bc7f0d14cb16b3d0a6d395e846968e4)) (@JivusAyrus)

## [0.28.5](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.28.4...@wundergraph/composition@0.28.5) (2024-09-12)

**Note:** Version bump only for package @wundergraph/composition

## [0.28.4](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.28.3...@wundergraph/composition@0.28.4) (2024-08-28)

### Bug Fixes

* allow entity extensions in EDGs ([#1111](https://github.com/wundergraph/cosmo/issues/1111)) ([080e98a](https://github.com/wundergraph/cosmo/commit/080e98a34a86b5b0998aa0b6ee55d3a23ddbdcfa)) (@Aenimus)

## [0.28.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.28.2...@wundergraph/composition@0.28.3) (2024-08-14)

**Note:** Version bump only for package @wundergraph/composition

## [0.28.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.28.1...@wundergraph/composition@0.28.2) (2024-08-10)

**Note:** Version bump only for package @wundergraph/composition

## [0.28.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.28.0...@wundergraph/composition@0.28.1) (2024-08-01)

### Bug Fixes

* provides with non-entity ([#989](https://github.com/wundergraph/cosmo/issues/989)) ([99f2101](https://github.com/wundergraph/cosmo/commit/99f210100af7ae3c8e68510457ded3f24403f2cd)) (@Aenimus)

# [0.28.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.27.2...@wundergraph/composition@0.28.0) (2024-07-31)

### Features

* rewrite resolvability checker ([#964](https://github.com/wundergraph/cosmo/issues/964)) ([c323f01](https://github.com/wundergraph/cosmo/commit/c323f01d52a853b04a3b130627a969313eceaf65)) (@Aenimus)

## [0.27.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.27.1...@wundergraph/composition@0.27.2) (2024-07-18)

**Note:** Version bump only for package @wundergraph/composition

## [0.27.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.27.0...@wundergraph/composition@0.27.1) (2024-07-09)

**Note:** Version bump only for package @wundergraph/composition

# [0.27.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.26.2...@wundergraph/composition@0.27.0) (2024-07-03)

### Features

* feature flags ([#853](https://github.com/wundergraph/cosmo/issues/853)) ([5461bb5](https://github.com/wundergraph/cosmo/commit/5461bb5a529decd51a1b22be0a5301936b8ad392)) (@JivusAyrus)

## [0.26.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.26.1...@wundergraph/composition@0.26.2) (2024-06-20)

### Bug Fixes

* inaccessible enum values should not cause enum inconsistency errors ([#878](https://github.com/wundergraph/cosmo/issues/878)) ([910e214](https://github.com/wundergraph/cosmo/commit/910e214878636cba5516e296e304d45862aba095)) (@Aenimus)

## [0.26.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.26.0...@wundergraph/composition@0.26.1) (2024-06-07)

### Bug Fixes

* entity field edge cases ([#860](https://github.com/wundergraph/cosmo/issues/860)) ([e4f553f](https://github.com/wundergraph/cosmo/commit/e4f553f1b586aad3bff2ac2e1897e22479dce068)) (@Aenimus)

# [0.26.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.25.1...@wundergraph/composition@0.26.0) (2024-06-06)

### Features

* handle creating, publishing, and updating Event-Driven Graphs ([#855](https://github.com/wundergraph/cosmo/issues/855)) ([fc2a8f2](https://github.com/wundergraph/cosmo/commit/fc2a8f20b97a17d0927c589f81df66ff7abf78c5)) (@Aenimus)

## [0.25.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.25.0...@wundergraph/composition@0.25.1) (2024-05-24)

**Note:** Version bump only for package @wundergraph/composition

# [0.25.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.24.0...@wundergraph/composition@0.25.0) (2024-05-21)

### Features

* implement subscription filter ([#780](https://github.com/wundergraph/cosmo/issues/780)) ([444a766](https://github.com/wundergraph/cosmo/commit/444a766b07de1998df52174a5a2e65086605e14c)) (@Aenimus)

# [0.24.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.23.2...@wundergraph/composition@0.24.0) (2024-05-14)

### Features

* refactor edfs and add kafka support ([#770](https://github.com/wundergraph/cosmo/issues/770)) ([d659067](https://github.com/wundergraph/cosmo/commit/d659067fd1d094621788f42bac6d121b0831ebb7)) (@StarpTech)

## [0.23.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.23.1...@wundergraph/composition@0.23.2) (2024-05-10)

**Note:** Version bump only for package @wundergraph/composition

## [0.23.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.23.0...@wundergraph/composition@0.23.1) (2024-05-06)

### Bug Fixes

* ignore unknown router execution config fields ([#767](https://github.com/wundergraph/cosmo/issues/767)) ([649a0e1](https://github.com/wundergraph/cosmo/commit/649a0e1349820642491469890f9eaa7b1134e430)) (@Aenimus)

# [0.23.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.22.1...@wundergraph/composition@0.23.0) (2024-05-03)

### Features

* support inaccessible and add foundation for contracts ([#764](https://github.com/wundergraph/cosmo/issues/764)) ([08a7db2](https://github.com/wundergraph/cosmo/commit/08a7db222ce1763ffe8062d3792c41e0c54b4224)) (@Aenimus)

## [0.22.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.22.0...@wundergraph/composition@0.22.1) (2024-04-23)

### Reverts

* Revert "chore(release): Publish [skip ci]" ([feaf2ef](https://github.com/wundergraph/cosmo/commit/feaf2ef49321388daff7c4d9f4558cdda78b5744)) (@StarpTech)

# [0.22.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.21.0...@wundergraph/composition@0.22.0) (2024-04-11)

### Features

* support entity targets (implicit keys) ([#724](https://github.com/wundergraph/cosmo/issues/724)) ([4aa2c86](https://github.com/wundergraph/cosmo/commit/4aa2c86961384d913e964437b7ea369accb891c7)) (@Aenimus)

# [0.21.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.20.3...@wundergraph/composition@0.21.0) (2024-04-09)

### Features

* support edfs subscription stream/consumer; multiple subjects ([#685](https://github.com/wundergraph/cosmo/issues/685)) ([c70b2ae](https://github.com/wundergraph/cosmo/commit/c70b2aefd39c45b5f98eae8a3c43f639d56064b2)) (@Aenimus)

## [0.20.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.20.2...@wundergraph/composition@0.20.3) (2024-04-03)

**Note:** Version bump only for package @wundergraph/composition

## [0.20.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.20.1...@wundergraph/composition@0.20.2) (2024-03-21)

### Bug Fixes

* if root type is renamed, also rename all references ([#661](https://github.com/wundergraph/cosmo/issues/661)) ([d4252fa](https://github.com/wundergraph/cosmo/commit/d4252faae8fb30a03e77b9c73999cae8f976cbdc)) (@Aenimus)

## [0.20.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.20.0...@wundergraph/composition@0.20.1) (2024-03-16)

**Note:** Version bump only for package @wundergraph/composition

# [0.20.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.19.0...@wundergraph/composition@0.20.0) (2024-03-13)

### Features

* add edfs validation; add event source name keys to config ([#624](https://github.com/wundergraph/cosmo/issues/624)) ([bf03bb8](https://github.com/wundergraph/cosmo/commit/bf03bb8fca1838fefebcb150f8924ec52fb8bdb5)) (@Aenimus)

# [0.19.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.18.5...@wundergraph/composition@0.19.0) (2024-03-11)

### Features

* add configurable schema linting ([#596](https://github.com/wundergraph/cosmo/issues/596)) ([c662485](https://github.com/wundergraph/cosmo/commit/c66248529c5bc13e795725c82ba50dbad79451ae)) (@JivusAyrus)

## [0.18.5](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.18.4...@wundergraph/composition@0.18.5) (2024-03-06)

**Note:** Version bump only for package @wundergraph/composition

## [0.18.4](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.18.2...@wundergraph/composition@0.18.4) (2024-02-27)

**Note:** Version bump only for package @wundergraph/composition

## [0.18.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.18.2...@wundergraph/composition@0.18.3) (2024-02-23)

### Bug Fixes

* validate schema definition/extension directives only... ([#571](https://github.com/wundergraph/cosmo/issues/571)) ([af76e4a](https://github.com/wundergraph/cosmo/commit/af76e4aaba98f8acab9d071edaaefdac105abe30)) (@Aenimus)

## [0.18.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.18.1...@wundergraph/composition@0.18.2) (2024-02-20)

### Bug Fixes

* regression composition of external directive applied to key fields ([#560](https://github.com/wundergraph/cosmo/issues/560)) ([d0a092a](https://github.com/wundergraph/cosmo/commit/d0a092a61b75489dc0c482905feb46dc8e0af364)) (@devsergiy)

## [0.18.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.18.0...@wundergraph/composition@0.18.1) (2024-02-19)

**Note:** Version bump only for package @wundergraph/composition

# [0.18.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.17.1...@wundergraph/composition@0.18.0) (2024-02-05)

### Features

* add authorization directive support for interfaces and interfac… ([#492](https://github.com/wundergraph/cosmo/issues/492)) ([0fc0cac](https://github.com/wundergraph/cosmo/commit/0fc0cac055b708209128c081a4643f85b9936766)) (@Aenimus)

## [0.17.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.17.0...@wundergraph/composition@0.17.1) (2024-02-02)

### Bug Fixes

* edge case where [@external](https://github.com/external) impacted field shareability checks ([#483](https://github.com/wundergraph/cosmo/issues/483)) ([b48bcb0](https://github.com/wundergraph/cosmo/commit/b48bcb0b091c4bb539e04e3861b07b210320d2af)) (@Aenimus)

# [0.17.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.16.0...@wundergraph/composition@0.17.0) (2024-01-30)

### Features

* implement authorization directives ([#448](https://github.com/wundergraph/cosmo/issues/448)) ([181d89d](https://github.com/wundergraph/cosmo/commit/181d89d8e7dbf8eb23cddfa0b6c91c840a2986b0)) (@Aenimus)

# [0.16.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.15.0...@wundergraph/composition@0.16.0) (2024-01-21)

### Features

* implement key resolvable false and implicit entities ([#445](https://github.com/wundergraph/cosmo/issues/445)) ([5685a43](https://github.com/wundergraph/cosmo/commit/5685a439c7a467e8f195948a5021a5511d91c870)) (@Aenimus)

# [0.15.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.14.0...@wundergraph/composition@0.15.0) (2024-01-09)

### Features

* add support of interface objects ([#407](https://github.com/wundergraph/cosmo/issues/407)) ([3d7b0e1](https://github.com/wundergraph/cosmo/commit/3d7b0e1f55fd8087945923a8e4f5e7d66f6b559a)) (@Aenimus)

# [0.14.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.13.0...@wundergraph/composition@0.14.0) (2023-12-19)

### Features

* add NATS to the router ([#333](https://github.com/wundergraph/cosmo/issues/333)) ([9c8303b](https://github.com/wundergraph/cosmo/commit/9c8303ba6d49a3dea682ff598210b2891a8dd29c)) (@fiam)

# [0.13.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.12.2...@wundergraph/composition@0.13.0) (2023-12-15)

### Features

* implement warnings foundation ([#373](https://github.com/wundergraph/cosmo/issues/373)) ([e8cdc0a](https://github.com/wundergraph/cosmo/commit/e8cdc0a1c3917ffc00804b6ad6c5b27cdcd8da5a)) (@Aenimus)

## [0.12.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.12.1...@wundergraph/composition@0.12.2) (2023-12-14)

### Bug Fixes

* accept specifiedBy directive ([#367](https://github.com/wundergraph/cosmo/issues/367)) ([49926da](https://github.com/wundergraph/cosmo/commit/49926daa7f9d17434f2b42893ec6a8b613e5731e)) (@Aenimus)

## [0.12.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.12.0...@wundergraph/composition@0.12.1) (2023-12-13)

### Bug Fixes

* if a type has already been overridden, add the new field names t… ([#363](https://github.com/wundergraph/cosmo/issues/363)) ([fd0110d](https://github.com/wundergraph/cosmo/commit/fd0110d0069ff27a51a442ad8dc4133351f894af)) (@Aenimus)
* return error if override source and target are equivalent ([#362](https://github.com/wundergraph/cosmo/issues/362)) ([e12e4fa](https://github.com/wundergraph/cosmo/commit/e12e4fad0e9d7415e62d7ddbfb0fbafb9025251c)) (@Aenimus)

# [0.12.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.11.3...@wundergraph/composition@0.12.0) (2023-12-12)

### Features

* implement foundations for entity interfaces ([#359](https://github.com/wundergraph/cosmo/issues/359)) ([e2fcec7](https://github.com/wundergraph/cosmo/commit/e2fcec7aa3f286159a1ad21d606ead41cf1c883e)) (@Aenimus)

## [0.11.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.11.2...@wundergraph/composition@0.11.3) (2023-11-29)

**Note:** Version bump only for package @wundergraph/composition

## [0.11.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.11.1...@wundergraph/composition@0.11.2) (2023-11-29)

### Bug Fixes

* fixed bug in path finding logic ([#312](https://github.com/wundergraph/cosmo/issues/312)) ([14ae242](https://github.com/wundergraph/cosmo/commit/14ae24268cca5418f0b049aba946cf71c4a391bc)) (@Aenimus)
* handle missing query root type without fields ([#311](https://github.com/wundergraph/cosmo/issues/311)) ([6334fac](https://github.com/wundergraph/cosmo/commit/6334facd66a925fa07e8444570031b644979e9a3)) (@Aenimus)

## [0.11.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.11.0...@wundergraph/composition@0.11.1) (2023-11-28)

### Bug Fixes

* remove federation fields from renamed root types ([#304](https://github.com/wundergraph/cosmo/issues/304)) ([659cbaf](https://github.com/wundergraph/cosmo/commit/659cbaf9647075a16f3d00fb7c0ae2239a0174b7)) (@Aenimus)

# [0.11.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.10.1...@wundergraph/composition@0.11.0) (2023-11-10)

### Features

* implement [@override](https://github.com/override) ([#246](https://github.com/wundergraph/cosmo/issues/246)) ([b6d0448](https://github.com/wundergraph/cosmo/commit/b6d044861e918f7c82931e1d5374fc7f6fc01daa)) (@Aenimus)

## [0.10.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.10.0...@wundergraph/composition@0.10.1) (2023-10-26)

**Note:** Version bump only for package @wundergraph/composition

# [0.10.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.9.0...@wundergraph/composition@0.10.0) (2023-10-09)

### Features

* use metric data for dashboard stats ([#169](https://github.com/wundergraph/cosmo/issues/169)) ([e25fe32](https://github.com/wundergraph/cosmo/commit/e25fe32cdc053d658b0b0cdcd819b039be3341e6)) (@StarpTech)

# [0.9.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.8.1...@wundergraph/composition@0.9.0) (2023-09-26)

### Features

* allow arguments in [@requires](https://github.com/requires) and [@provides](https://github.com/provides) ([#122](https://github.com/wundergraph/cosmo/issues/122)) ([2925f23](https://github.com/wundergraph/cosmo/commit/2925f23ba70dda5485f33c6950e979d956f46775)) (@Aenimus)

## [0.8.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.8.0...@wundergraph/composition@0.8.1) (2023-09-20)

### Bug Fixes

* composition false flag ([#97](https://github.com/wundergraph/cosmo/issues/97)) ([a25cc7f](https://github.com/wundergraph/cosmo/commit/a25cc7f13adbf6f8e29113f49d364fc1f8bb9e81)) (@Aenimus)

# [0.8.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.7.1...@wundergraph/composition@0.8.0) (2023-09-19)

### Features

* account for extension field arguments ([#94](https://github.com/wundergraph/cosmo/issues/94)) ([3ae8cbe](https://github.com/wundergraph/cosmo/commit/3ae8cbef79e9b5de9140f201cb867d05b9da7d31)) (@Aenimus)

## [0.7.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.7.0...@wundergraph/composition@0.7.1) (2023-09-18)

### Bug Fixes

* consider nested entity keys to be shareable ([#86](https://github.com/wundergraph/cosmo/issues/86)) ([98b68a1](https://github.com/wundergraph/cosmo/commit/98b68a1bcbd40fc2c5ec0b9866218b6854cf95ee)) (@Aenimus)

# [0.7.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.6.2...@wundergraph/composition@0.7.0) (2023-09-15)

### Features

* refactor FieldSet ([#71](https://github.com/wundergraph/cosmo/issues/71)) ([45224d6](https://github.com/wundergraph/cosmo/commit/45224d6b6a2d5a2689fd034947a1acd69572e9c6)) (@Aenimus)

## [0.6.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.6.1...@wundergraph/composition@0.6.2) (2023-09-11)

**Note:** Version bump only for package @wundergraph/composition

## [0.6.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.6.0...@wundergraph/composition@0.6.1) (2023-09-08)

### Bug Fixes

* fix migration issues ([#47](https://github.com/wundergraph/cosmo/issues/47)) ([048398a](https://github.com/wundergraph/cosmo/commit/048398a3b5c4effaa1d7f6387c4ca02fbd28700c)) (@Aenimus)

# [0.6.0](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.5.3...@wundergraph/composition@0.6.0) (2023-09-06)

### Features

* add argument configuration ([#10](https://github.com/wundergraph/cosmo/issues/10)) ([48d909f](https://github.com/wundergraph/cosmo/commit/48d909f4de954c2401b557ed6a9f58915388f679)) (@Aenimus)
* move to new connectrpc packages ([#32](https://github.com/wundergraph/cosmo/issues/32)) ([4c8423b](https://github.com/wundergraph/cosmo/commit/4c8423bf377b63af6a42a42d7d5fc1ce2db1f09e)) (@StarpTech)

## [0.5.3](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.5.2...@wundergraph/composition@0.5.3) (2023-08-31)

### Bug Fixes

* add caching for multigraph node paths ([#29](https://github.com/wundergraph/cosmo/issues/29)) ([106810b](https://github.com/wundergraph/cosmo/commit/106810b4f24118a707d1798c20d1c7e8975c9a8e)) (@Aenimus)

## [0.5.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.5.1...@wundergraph/composition@0.5.2) (2023-08-29)

### Bug Fixes

* do not include _Service and _entities in the federated graph ([#19](https://github.com/wundergraph/cosmo/issues/19)) ([97201ed](https://github.com/wundergraph/cosmo/commit/97201ed337205d96e55d1524e471a9116d93a389)) (@JivusAyrus)

## [0.5.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.5.0...@wundergraph/composition@0.5.1) (2023-08-28)

**Note:** Version bump only for package @wundergraph/composition

# 0.5.0 (2023-08-24)

### Features

* prepare release pipeline ([#1](https://github.com/wundergraph/cosmo/issues/1)) ([747aa47](https://github.com/wundergraph/cosmo/commit/747aa47d5e965d1b74862fbb5598bafb2fa05ee2)) (@StarpTech)

## [0.4.2](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.3.0...@wundergraph/composition@0.4.2) (2023-08-24)

**Note:** Version bump only for package @wundergraph/composition

## [0.4.1](https://github.com/wundergraph/cosmo/compare/@wundergraph/composition@0.3.0...@wundergraph/composition@0.4.1) (2023-08-24)

**Note:** Version bump only for package @wundergraph/composition

# 0.4.0 (2023-08-24)

### Features

* prepare release pipeline ([#1](https://github.com/wundergraph/cosmo/issues/1)) ([747aa47](https://github.com/wundergraph/cosmo/commit/747aa47d5e965d1b74862fbb5598bafb2fa05ee2)) (@StarpTech)

# 0.3.0 (2023-08-24)

### Features

* prepare release pipeline ([#1](https://github.com/wundergraph/cosmo/issues/1)) ([747aa47](https://github.com/wundergraph/cosmo/commit/747aa47d5e965d1b74862fbb5598bafb2fa05ee2)) (@StarpTech)

# 0.2.0 (2023-08-24)

### Features

* prepare release pipeline ([#1](https://github.com/wundergraph/cosmo/issues/1)) ([747aa47](https://github.com/wundergraph/cosmo/commit/747aa47d5e965d1b74862fbb5598bafb2fa05ee2)) (@StarpTech)

# 0.1.0 (2023-08-24)

### Features

* prepare release pipeline ([#1](https://github.com/wundergraph/cosmo/issues/1)) ([747aa47](https://github.com/wundergraph/cosmo/commit/747aa47d5e965d1b74862fbb5598bafb2fa05ee2)) (@StarpTech)

# 0.1.0 (2023-08-24)

### Features

* prepare release pipeline ([#1](https://github.com/wundergraph/cosmo/issues/1)) ([747aa47](https://github.com/wundergraph/cosmo/commit/747aa47d5e965d1b74862fbb5598bafb2fa05ee2)) (@StarpTech)
