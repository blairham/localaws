# Changelog

## 0.0.0 (2026-12-29)


### ⚠ BREAKING CHANGES

* the AWS cloud pack; the gateway is its own binary and the CLI moves to localcloud ([#53](https://github.com/localcloud-io/localcloud-aws/issues/53))
* move to github.com/localcloud-io/localcloud-aws ([#52](https://github.com/localcloud-io/localcloud-aws/issues/52))

### Added

* **cli:** run localaws in a kind cluster ([#4](https://github.com/localcloud-io/localcloud-aws/issues/4)) ([75a0a68](https://github.com/localcloud-io/localcloud-aws/commit/75a0a686055d07e0b72e5f0db4cbc8d3bb5288c3))
* **cli:** user-wide defaults in ~/.config/localaws/config.yaml ([#29](https://github.com/localcloud-io/localcloud-aws/issues/29)) ([d5780fa](https://github.com/localcloud-io/localcloud-aws/commit/d5780fa76e7d56e77c37a611012d3fd731c9612b))
* **console:** a web console at /_localaws/ui/, built on Cloudscape ([#14](https://github.com/localcloud-io/localcloud-aws/issues/14)) ([621374a](https://github.com/localcloud-io/localcloud-aws/commit/621374ae311669f322116c7ef89ccbf4ec5cb06c))
* **console:** AWS-style list pages with property filter, pagination and preferences ([#39](https://github.com/localcloud-io/localcloud-aws/issues/39)) ([8d2109d](https://github.com/localcloud-io/localcloud-aws/commit/8d2109d5809515aef741f6b85ddb05e783d68639))
* **console:** AWS-style top bar, Services panel, All services and Console Home ([#38](https://github.com/localcloud-io/localcloud-aws/issues/38)) ([9bb199d](https://github.com/localcloud-io/localcloud-aws/commit/9bb199df84ff801a6aeb7142c3eeb940e7d45ccb))
* **console:** EventBridge pages ([#34](https://github.com/localcloud-io/localcloud-aws/issues/34)) ([675198e](https://github.com/localcloud-io/localcloud-aws/commit/675198ed2e38cd8f1b105b13f5924f0edb198bae))
* **console:** IAM, KMS and SNS pages ([#23](https://github.com/localcloud-io/localcloud-aws/issues/23)) ([16aea54](https://github.com/localcloud-io/localcloud-aws/commit/16aea54045005ff097009a6a180a9da4f4c6c3bd)), closes [#13](https://github.com/localcloud-io/localcloud-aws/issues/13)
* **console:** Lambda functions page ([#31](https://github.com/localcloud-io/localcloud-aws/issues/31)) ([23bfc8d](https://github.com/localcloud-io/localcloud-aws/commit/23bfc8d9a1c906c027af2f7c665d0af1fe563946))
* **console:** Secrets Manager and Parameter Store pages ([#19](https://github.com/localcloud-io/localcloud-aws/issues/19)) ([fd0b3c9](https://github.com/localcloud-io/localcloud-aws/commit/fd0b3c9096bf3461ba7329ac5ec7d38ecb74abde))
* **console:** serve the console at the root URL ([#15](https://github.com/localcloud-io/localcloud-aws/issues/15)) ([246f270](https://github.com/localcloud-io/localcloud-aws/commit/246f27069384a5e830ad78e58583d2e290216c2a))
* **console:** service search, Services menu and per-service navigation ([#37](https://github.com/localcloud-io/localcloud-aws/issues/37)) ([a994149](https://github.com/localcloud-io/localcloud-aws/commit/a99414911e799b9a3f25a810f693fa402d552b1d))
* **console:** SQS and DynamoDB pages ([#18](https://github.com/localcloud-io/localcloud-aws/issues/18)) ([01348e8](https://github.com/localcloud-io/localcloud-aws/commit/01348e822e312d5eded6d18538028c3990d94562))
* **ec2:** EC2 networking API with a default VPC per region, and VPC console pages ([#41](https://github.com/localcloud-io/localcloud-aws/issues/41)) ([3f4b45b](https://github.com/localcloud-io/localcloud-aws/commit/3f4b45b54c934781c812952fd550832abd07e302))
* **events:** EventBridge buses, rules, patterns and SQS/SNS targets ([#33](https://github.com/localcloud-io/localcloud-aws/issues/33)) ([221d021](https://github.com/localcloud-io/localcloud-aws/commit/221d0213f177fa5f8f4b1410bc83c61f289dc25b))
* **gateway:** run only the services a project needs, and change them live ([#16](https://github.com/localcloud-io/localcloud-aws/issues/16)) ([6400b41](https://github.com/localcloud-io/localcloud-aws/commit/6400b41c7d358a6c0ba84f2a323246142f21f6fe))
* **iam:** emulate IAM's control plane ([#9](https://github.com/localcloud-io/localcloud-aws/issues/9)) ([2ac9b41](https://github.com/localcloud-io/localcloud-aws/commit/2ac9b4174a2a77cdc4e1729f872f48072c610b26))
* initial localaws, a local AWS emulator on one port ([f91db76](https://github.com/localcloud-io/localcloud-aws/commit/f91db767c54ae6df40d0dec57366a1615d873f74))
* **kinesis:** Kinesis Data Streams ([#35](https://github.com/localcloud-io/localcloud-aws/issues/35)) ([3e7df18](https://github.com/localcloud-io/localcloud-aws/commit/3e7df18f995ff6f8a331ecc11c0a47ceffa563a5))
* **kms:** emulate KMS with real cryptography ([#11](https://github.com/localcloud-io/localcloud-aws/issues/11)) ([a8da761](https://github.com/localcloud-io/localcloud-aws/commit/a8da7616df1400857eb23e45bd1757ac9391179a))
* **lambda:** run zip functions through the Lambda Runtime API ([#25](https://github.com/localcloud-io/localcloud-aws/issues/25)) ([ed55c7e](https://github.com/localcloud-io/localcloud-aws/commit/ed55c7edb0a2461872e258d9aadf881eb8284b15))
* **logs:** emulate CloudWatch Logs ([#12](https://github.com/localcloud-io/localcloud-aws/issues/12)) ([03e3039](https://github.com/localcloud-io/localcloud-aws/commit/03e30395bafa7cc9ab8e0708e172d9d8cdcc7b6c))
* run only the services a project needs, and change them live ([6400b41](https://github.com/localcloud-io/localcloud-aws/commit/6400b41c7d358a6c0ba84f2a323246142f21f6fe))
* the AWS cloud pack; the gateway is its own binary and the CLI moves to localcloud ([#53](https://github.com/localcloud-io/localcloud-aws/issues/53)) ([0aafb55](https://github.com/localcloud-io/localcloud-aws/commit/0aafb559bc5297034fd079fc3590888e8d4e8873))


### Fixed

* **cli:** refuse a second background instance instead of taking over its pid file ([#22](https://github.com/localcloud-io/localcloud-aws/issues/22)) ([8a4dcea](https://github.com/localcloud-io/localcloud-aws/commit/8a4dcea25589626fae7fdbcc7449ac60b57778f0)), closes [#17](https://github.com/localcloud-io/localcloud-aws/issues/17)
* **gateway:** escape the requested service name in the unknown-service reply ([#30](https://github.com/localcloud-io/localcloud-aws/issues/30)) ([b8be5ef](https://github.com/localcloud-io/localcloud-aws/commit/b8be5ef73ca6369340432edcc6d2fb2084e5587e))
* **gateway:** keep request data out of log structure and HTML sniffing ([#26](https://github.com/localcloud-io/localcloud-aws/issues/26)) ([9881802](https://github.com/localcloud-io/localcloud-aws/commit/9881802b726aae0d55f62aabd2682fab1a2393f0))
* **gateway:** log a disabled service's status without reading it back from the response ([#28](https://github.com/localcloud-io/localcloud-aws/issues/28)) ([9e928b5](https://github.com/localcloud-io/localcloud-aws/commit/9e928b503741f0bc48de6d96e6eaaa7290d33468))
* **ssm:** return a SecureString as ciphertext unless asked for plaintext ([#21](https://github.com/localcloud-io/localcloud-aws/issues/21)) ([3f9d868](https://github.com/localcloud-io/localcloud-aws/commit/3f9d868bd4b1c567b89b91c65e75246279763ca5)), closes [#20](https://github.com/localcloud-io/localcloud-aws/issues/20)


### Refactoring

* move to github.com/localcloud-io/localcloud-aws ([#52](https://github.com/localcloud-io/localcloud-aws/issues/52)) ([c10d471](https://github.com/localcloud-io/localcloud-aws/commit/c10d4710fe9e83054125dfe12eaf7e05d39e8083))

## Changelog
