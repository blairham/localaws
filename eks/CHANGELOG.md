# Changelog

## [0.3.0](https://github.com/localcloud-io/localcloud-aws/compare/eks/v0.2.0...eks/v0.3.0) (2026-12-30)


### Added

* **provider:** the kind-aws provider installs cert-manager on clusters it makes ([#90](https://github.com/localcloud-io/localcloud-aws/issues/90)) ([c20bb36](https://github.com/localcloud-io/localcloud-aws/commit/c20bb367224e6f938c5fadd47d0e86247b96e227)), closes [#89](https://github.com/localcloud-io/localcloud-aws/issues/89)

## [0.2.0](https://github.com/localcloud-io/localcloud-aws/compare/eks/v0.1.0...eks/v0.2.0) (2026-12-30)


### Added

* **eks:** servicesOnly, the eks add-on's data services alone in a namespace ([#86](https://github.com/localcloud-io/localcloud-aws/issues/86)) ([d67c087](https://github.com/localcloud-io/localcloud-aws/commit/d67c087263559571c1c631509bee3705769435fa))

## 0.1.0 (2026-12-30)


### ⚠ BREAKING CHANGES

* **eks:** an existing kind-aws cluster's or services instance's S3 data is not carried over. The next install replaces SeaweedFS with the gateway on the same claim; the admin's keys are kept and the buckets in s3.buckets are created again, but SeaweedFS's buckets and objects are not migrated (its files stay on the claim until it is deleted). The same holds when a cluster gains the localaws add-on.

### Added

* **eks:** the S3 stand-in is localcloud-aws's S3, replacing SeaweedFS ([#72](https://github.com/localcloud-io/localcloud-aws/issues/72)) ([15fae5f](https://github.com/localcloud-io/localcloud-aws/commit/15fae5fbeb23154583de5fad07704d33175eb81c))
* **engines:** RDS, ElastiCache and MSK engines on Kubernetes through the eks stack ([#69](https://github.com/localcloud-io/localcloud-aws/issues/69)) ([659c0f1](https://github.com/localcloud-io/localcloud-aws/commit/659c0f12b7b67793f64e8b3e475fe558c30b5764))
* **plugins:** the localaws and eks add-ons and the kind-aws provider, with a kind E2E ([#71](https://github.com/localcloud-io/localcloud-aws/issues/71)) ([bb1d250](https://github.com/localcloud-io/localcloud-aws/commit/bb1d2506c4e42e134cf8d2d563fddee869e520a7))


### Chores

* **eks:** release the eks module at the repository's version ([#74](https://github.com/localcloud-io/localcloud-aws/issues/74)) ([7a8abdb](https://github.com/localcloud-io/localcloud-aws/commit/7a8abdb413ebf37ebf957eb8ae32e5016d317fd3))
