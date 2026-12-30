# Changelog

## [0.2.8](https://github.com/kiongahq/platform/compare/v0.2.7...v0.2.8) (2026-12-26)


### Features

* **console:** configure checked team runs and track verification and repairs ([6cc7b68](https://github.com/kiongahq/platform/commit/6cc7b680ab27d58fd28f11efcb90be8a8f364c6a))
* enable scoped knowledge search for team workers and improve agent evaluation workflows ([751e7aa](https://github.com/kiongahq/platform/commit/751e7aa806de849c5eec7b2c021b455026645766))
* link project datasets from storage and pipelines and check registered locations ([d4b0482](https://github.com/kiongahq/platform/commit/d4b0482a2e3fdb0627685f49e8055202f0e7eef2))
* scope agent knowledge search to indexed project sources and expose admitted worker choices ([2c87ac7](https://github.com/kiongahq/platform/commit/2c87ac71960bac95696f6eb0933e64d95a7623cf))


### Fixes

* **console:** advance the event cursor when resuming a settled team run ([1b68b55](https://github.com/kiongahq/platform/commit/1b68b5531b84c771c2e4aa4d6fc8b96ea7d71482))
* **console:** clear confirmations and recover unavailable runs across transports ([2f38b08](https://github.com/kiongahq/platform/commit/2f38b089d806be23814f5aab7235ceb8d73e9dfc))
* **console:** clear old notices on recovery and verify safety timer cleanup ([5742290](https://github.com/kiongahq/platform/commit/5742290b973183acf9a32c0ea9eabe9f3e9b2992))
* **console:** ignore late team action receipts after access loss ([d0f3d78](https://github.com/kiongahq/platform/commit/d0f3d78332ca0284d24b4a47058b857a01988023))
* **console:** keep incomplete event streams locked and recover ordinary live actions ([df63e2f](https://github.com/kiongahq/platform/commit/df63e2f09c90fe10359afee5cab717dcb80130b7))
* **console:** preserve the initial task and reject redacted report fields ([f44faa6](https://github.com/kiongahq/platform/commit/f44faa667030134b5bc2599a56e40213f8c35c02))
* **console:** restore ordinary run actions after stream fallback ([8486a12](https://github.com/kiongahq/platform/commit/8486a12404e132e0603af5d52a11f87fce8b3eeb))
* **console:** scope confirmation dismissal to its originating dialog ([c078d40](https://github.com/kiongahq/platform/commit/c078d4001ad7809b197b0e21ef3d5c4a394c4961))
* **console:** stop polling and clear stale actions when a run disappears ([91a3d41](https://github.com/kiongahq/platform/commit/91a3d41c028010eae90674c76e59b585d4ab1ef7))
* distinguish repairs during scoring and surface runner capabilities and evidence ([defa8b6](https://github.com/kiongahq/platform/commit/defa8b6e42c2f95d266e27025e6706b0001c2926))
* enforce conditional knowledge and transcript access, extend trial deadlines and scope health checks ([dbde503](https://github.com/kiongahq/platform/commit/dbde503c83a7ae064aea233baa839218466406bd))
* isolate report checks, support saved agent trials and improve console discovery ([a8e77a9](https://github.com/kiongahq/platform/commit/a8e77a9c60d17326ee9d0147e9041daabf447721))
* preserve short answers, deployment confirmation and accurate setup status ([f99a2d1](https://github.com/kiongahq/platform/commit/f99a2d13a1e4b031d4fa73ef2c4e9803baa4102d))
* protect approval details and run replay when knowledge permissions change ([53ddf3e](https://github.com/kiongahq/platform/commit/53ddf3ebcf48504e8553fbd83d086b3d0031f764))
* retain designer saves, version evaluated artifacts and clarify checks, events and setup ([9ed5a57](https://github.com/kiongahq/platform/commit/9ed5a572f05995e1bb0fed8fc26bce409ffa9cb1))

## [0.2.7](https://github.com/kiongahq/platform/compare/v0.2.6...v0.2.7) (2026-12-26)


### Features

* **agents:** add custom personalities, voice playback and parallel swarms ([78f80f8](https://github.com/kiongahq/platform/commit/78f80f84621672a44807c7899dc167c698f46023))
* **agents:** build expressive personas and bounded parallel swarms ([484bbcf](https://github.com/kiongahq/platform/commit/484bbcf13e7df773ac9558ba5eee7488dbd11068))
* build project-scoped RAGs with indexed sources, grounded prompts and citations ([cf92850](https://github.com/kiongahq/platform/commit/cf92850774d5d5feebedb03778b5ec0ef2d55b81))
* **console:** animate agent portraits, active nodes and swarm progress ([61df4b7](https://github.com/kiongahq/platform/commit/61df4b749ac67d71293de048b438c229f165af67))
* **designer:** illustrate a first connection and distinguish approval waits ([c7e4a2b](https://github.com/kiongahq/platform/commit/c7e4a2bfb57214598760f7b7f602dcf4ebb11900))
* discover authorized replacements within a pinned team snapshot ([4879c3a](https://github.com/kiongahq/platform/commit/4879c3aea1494bc2ceeaf25e0696c632440373f9))
* **iam:** enforce resource actions across registry, agents, functions, storage and discovery ([d3aa84c](https://github.com/kiongahq/platform/commit/d3aa84c7e9072579080004c02fe1cb7f1af59b1e))
* **iam:** enforce resource actions and preserve gateway admission boundaries ([136d34c](https://github.com/kiongahq/platform/commit/136d34cdda6ab0c53996a72b6c90cfe0bfda3bb1))
* **iam:** report deny statements that will match resource actions ([81b4686](https://github.com/kiongahq/platform/commit/81b46869b2395c511d814d624a2da170b9494533))
* model verified step dependencies and bounded recovery transitions ([26babf6](https://github.com/kiongahq/platform/commit/26babf6a9c6179f9cd3fa7be609e133bef76f73f))
* prepare and settle text-only solo turns on a single draft worker ([e61f456](https://github.com/kiongahq/platform/commit/e61f4560ef51d1197462decacf6337303fb6b78e))
* settle checked worker reports and queue bounded repair feedback ([267da53](https://github.com/kiongahq/platform/commit/267da539ee91b20dac89b9d782fe9c1c9c8953a6))
* start a reusable agent from a goal with no tool grants ([22e0c40](https://github.com/kiongahq/platform/commit/22e0c40ebe7fc04c21897b65aee1a15f5b9ca59c))
* validate bounded structured reports against closed scalar schemas ([6e00896](https://github.com/kiongahq/platform/commit/6e0089685bb156fc87715fedb0c22e2559f6fc97))


### Fixes

* **agents:** recover interrupted swarms and wait for local voices ([48880e5](https://github.com/kiongahq/platform/commit/48880e5e4669966deec52e941f383ebbf7293997))
* **agents:** stop telling team tools to deploy a name another project may own ([b4c9646](https://github.com/kiongahq/platform/commit/b4c9646075801e58cc5c71c4f1ee68e72bc9cee7))
* commit team run admission, events and audit atomically ([c9c3be6](https://github.com/kiongahq/platform/commit/c9c3be631b5fbc20d484e7d74fcc80787729f1f3))
* **console:** patch Swagger UI dependencies and refresh semver and ws ([c9eaed7](https://github.com/kiongahq/platform/commit/c9eaed7b9e2d17703f0c701bb8e3e0b3803cbfd7))
* **console:** patch Swagger UI dependencies and refresh semver and ws ([24f172c](https://github.com/kiongahq/platform/commit/24f172cd84a5ae9e372c5f30e5dfde3644ff4d5d))
* create workers atomically and reconcile interrupted admissions ([9ebc95c](https://github.com/kiongahq/platform/commit/9ebc95c3d326084997189a7dbb3bfa004d874966))
* **designer:** keep keyboard focus and drops on the starter canvas ([bc463ba](https://github.com/kiongahq/platform/commit/bc463babd499e6f47b4786dead45d7d78c71fdd3))
* fence worker completion and tool receipts with their event writes ([b0a33d0](https://github.com/kiongahq/platform/commit/b0a33d0d8213b82e751829d8481c2e3e9369ddf8))
* **functions:** hide older OpenFaaS gateway answers sent as 500 ([1d82a2e](https://github.com/kiongahq/platform/commit/1d82a2e05594aa8d7fe4a0d691669edfa8f8ba69))
* **functions:** let a pipeline step's deadline replace the invoke client limit ([c337d3f](https://github.com/kiongahq/platform/commit/c337d3f7f35e03bcecac331e771ddbc6758635a6))
* **iam:** close bucket and function pipeline bypasses ([d6e33cc](https://github.com/kiongahq/platform/commit/d6e33cc4857051392d2e299cc3a1593a233cb100))
* **iam:** recheck function ownership on every pipeline attempt ([ee1be12](https://github.com/kiongahq/platform/commit/ee1be123f1d3f7acdefd87ceee33294a8530ec2e))
* **models:** distinguish bundled replacement from Kubernetes canaries ([633bd5e](https://github.com/kiongahq/platform/commit/633bd5ebe94c3963543bf240b2cd2c3994753e71))
* **models:** show canary controls only when the gateway supports traffic splitting ([a308349](https://github.com/kiongahq/platform/commit/a308349b30979d1e1352577e190b0e863a38849e))
* **pipelines:** keep Kubernetes executor errors private and honor cancellation ([0b9fa88](https://github.com/kiongahq/platform/commit/0b9fa887cc7606511f28e1081287660feb6b302a))
* **pipelines:** retry unknown function owners and keep engine errors private ([e93ad0c](https://github.com/kiongahq/platform/commit/e93ad0cc80fcb8eeddf93b40ed8dea19a1ffb3f8))
* **pipelines:** retry unknown function owners and keep engine errors private ([e1d4ba9](https://github.com/kiongahq/platform/commit/e1d4ba9c033eb7cf9fc023af86821c01ebb28ce4))
* preserve verified hand-backs and advance unavailable replacements ([67e80b3](https://github.com/kiongahq/platform/commit/67e80b31c1e950f6cca4a1f22bbb2b007b0e6a5e))
* protect function ownership and sanitize storage errors ([b443245](https://github.com/kiongahq/platform/commit/b4432450780db58cd6bdfe0d30bfdc6c1423c3f0))
* **teams:** align swarm resume controls and reset provider retry timing ([3435058](https://github.com/kiongahq/platform/commit/3435058ff88c4f472f0eb810d819154ff767872f))
* verify Kubernetes function ownership before invoking and deleting ([f196099](https://github.com/kiongahq/platform/commit/f19609947fd5c05aeca80d5c72a4b65708dc444b))


### Documentation

* **access-control:** state which invocations keep the client limit ([d6030a6](https://github.com/kiongahq/platform/commit/d6030a6f711a86e5128cbeb223a3c182c3688a94))


### Automation

* **agent-teams:** cover every gateway file, auth, store and module files ([3e00d67](https://github.com/kiongahq/platform/commit/3e00d67255a1ec1b5da7c230ba71cd515065dccd))
* **agent-teams:** run the smoke when the handlers team tools call change ([c29886a](https://github.com/kiongahq/platform/commit/c29886a2614f2bb9c115d1ed66a783628375658b))
* **agent-teams:** run the smoke when the handlers team tools call change ([1778440](https://github.com/kiongahq/platform/commit/177844034839c91a908e1151c2486a693e19c663))
* retrigger missing CodeQL analysis for RAG workbench ([dd061d0](https://github.com/kiongahq/platform/commit/dd061d0238f7ba6e4f67829f9f14840f15554e79))


### Maintenance

* **cli:** mark the upgrade-check file read as user-named ([0b2b4fe](https://github.com/kiongahq/platform/commit/0b2b4fe03dcc4d209b06a4a07674b3a5700cb3d6))
* **contracts:** pin the merged agent team schemas ([8ef6701](https://github.com/kiongahq/platform/commit/8ef6701c98065307df11bb379ceba90f4f6dba08))

## [0.2.6](https://github.com/kiongahq/platform/compare/v0.2.5...v0.2.6) (2026-12-15)


### Fixes

* **workspaces:** keep access requests out of lifecycle commands ([#176](https://github.com/kiongahq/platform/issues/176)) ([ce2a592](https://github.com/kiongahq/platform/commit/ce2a59210ed3f7184128ad03d9bedbfa486535d9))

## [0.2.5](https://github.com/kiongahq/platform/compare/v0.2.4...v0.2.5) (2026-12-15)


### Fixes

* **security:** upgrade Go to 1.26.12 and x/net to v0.64.0 ([#174](https://github.com/kiongahq/platform/issues/174)) ([63c8df2](https://github.com/kiongahq/platform/commit/63c8df2feeef6014f9e36a869d357e7afff3b2f8))

## [0.2.4](https://github.com/kiongahq/platform/compare/v0.2.3...v0.2.4) (2026-12-06)


### Features

* **functions:** run function schedules on Kubernetes as CronJobs ([#169](https://github.com/kiongahq/platform/issues/169)) ([e97db18](https://github.com/kiongahq/platform/commit/e97db18a13e93cd9a47f67a83ee3019e5348a79c))


### Fixes

* **auth:** count failed local sign-ins in the store every replica shares ([#167](https://github.com/kiongahq/platform/issues/167)) ([b5838f0](https://github.com/kiongahq/platform/commit/b5838f03504fe3d9f02975b8f02e92a7dc256749))
* **gateway:** apply the run, project and component rules to the dashboard ([#171](https://github.com/kiongahq/platform/issues/171)) ([7421e35](https://github.com/kiongahq/platform/commit/7421e35a4dfeed9d61590af4c379b4cbfa183aaf))
* **gateway:** decode sign-in tokens strictly; make the forged-signature test deterministic ([#172](https://github.com/kiongahq/platform/issues/172)) ([a7aac06](https://github.com/kiongahq/platform/commit/a7aac0684e2975d64cc061232d90558d64a73f04))
* **gateway:** serialize runtime changes with pipeline submission ([#168](https://github.com/kiongahq/platform/issues/168)) ([c6cb7c5](https://github.com/kiongahq/platform/commit/c6cb7c5ffcb46464383fb0e6bf8175c035a75c5f))
* **gateway:** serve sso functions through the sign-in edge ([#165](https://github.com/kiongahq/platform/issues/165)) ([b932cc3](https://github.com/kiongahq/platform/commit/b932cc3bede22932aec58d585e6454f5e19e8cc3))
* **gateway:** store the submitter's subject as run owner ([#166](https://github.com/kiongahq/platform/issues/166)) ([7158dfc](https://github.com/kiongahq/platform/commit/7158dfc01486b440a2965614df7d351b09567e7b))

## [0.2.3](https://github.com/kiongahq/platform/compare/v0.2.2...v0.2.3) (2026-11-29)


### Features

* **keyring:** credential key in OpenBao transit ([33a3c89](https://github.com/kiongahq/platform/commit/33a3c89b009039d817466d7a97548b9af3d91259))


### Fixes

* **gateway:** let rewrap --apply raise its snapshot limits ([#164](https://github.com/kiongahq/platform/issues/164)) ([cc82a64](https://github.com/kiongahq/platform/commit/cc82a64acf12e29a629d1e55e3c1560d03c2547f))

## [0.2.2](https://github.com/kiongahq/platform/compare/v0.2.1...v0.2.2) (2026-11-25)


### Features

* **connections:** edit connections and scope registered storage to the project ([8414b56](https://github.com/kiongahq/platform/commit/8414b56658d87faece037cbe892543fea995235c))
* **console:** edit object storage connections and register storage from Langflow ([48b2d62](https://github.com/kiongahq/platform/commit/48b2d62e2b09e013d6c4c9d3eaf539d7b99ab2e5))
* **console:** show agent GPU utilization and prefill the deploy image ([6d9c57b](https://github.com/kiongahq/platform/commit/6d9c57ba775dded54a4b261923799e6a9a10146d))
* **console:** show run owner and trigger in the pipeline run dialog ([ff3e174](https://github.com/kiongahq/platform/commit/ff3e174db9b9bc29333b287e2a6f83a80184e424))
* **gateway:** operator contract alignment, sign-in proxy for sso applications, opt-in blog authoring ([158f756](https://github.com/kiongahq/platform/commit/158f7562718958a269ed703d640a9beb0f63d0cb))
* **gateway:** run owner label and per-pod log resume cursor ([1eb09a5](https://github.com/kiongahq/platform/commit/1eb09a5d963b236c5cddcd326bc2cc3076db51ca))
* **models:** offer a model's own input example in the Test dialog ([1bd5ae3](https://github.com/kiongahq/platform/commit/1bd5ae34f916fa588113517bd172a510f615d24a))
* **operator:** numeric user for applications and functions, and a clear failure for images that run as root ([490e2e1](https://github.com/kiongahq/platform/commit/490e2e1fcbcb444f6213293ae6e4a0089f503ada))
* **workspaces:** start and stop JupyterLab and the IDE from the console ([6a8859a](https://github.com/kiongahq/platform/commit/6a8859af400c002cfffe6ebb536d45e5dc414d6b))


### Fixes

* **console:** label the model test payload instead of prefilling {} ([4ab50cb](https://github.com/kiongahq/platform/commit/4ab50cbd5bb584ae9175b6a41f4f9e8cc002fb66))
* **console:** offer the engineer role when provisioning users ([b6584fc](https://github.com/kiongahq/platform/commit/b6584fc63a7479c8444ed3d017944215d15b1bff))
* **gateway:** single-use application tickets and local sessions shared across replicas ([e6734ab](https://github.com/kiongahq/platform/commit/e6734ab13cfd200f2e9b9b9c114d5c2cb1dde4bd))
* **operator:** a source workload is not Ready until the image built for its spec is serving ([3e09647](https://github.com/kiongahq/platform/commit/3e096473d3c26059642fdf5f8428b8da1661c597))
* **operator:** match the fields the gateway reads and writes ([#146](https://github.com/kiongahq/platform/issues/146)) ([2e97195](https://github.com/kiongahq/platform/commit/2e9719521841d0df6e2fa7f3dcea5ecb57727849))

## [0.2.1](https://github.com/kiongahq/platform/compare/v0.2.0...v0.2.1) (2026-11-23)


### Fixes

* **security:** gorilla/websocket with the GO-2026-6278 fix ([#143](https://github.com/kiongahq/platform/issues/143)) ([63919db](https://github.com/kiongahq/platform/commit/63919db24f48a84ea18663e7e827a6f09191b5ae))

## [0.2.0](https://github.com/kiongahq/platform/compare/v0.1.0...v0.2.0) (2026-11-23)


### ⚠ BREAKING CHANGES

* environment variables, headers and resource names are renamed.

### Features

* **agents:** agent teams gateway: resources, scheduler and tool dispatch ([#112](https://github.com/kiongahq/platform/issues/112)) ([46c9141](https://github.com/kiongahq/platform/commit/46c91411bf49559a11336eda57a4befe97838ed1))
* **brand:** the mountain mark replaces the K logo ([#129](https://github.com/kiongahq/platform/issues/129)) ([ba6f1ca](https://github.com/kiongahq/platform/commit/ba6f1cadd08913b88ce7cc6555d401f314017b9a))
* **builders:** expose empty agent and pipeline starting points ([5ecfe26](https://github.com/kiongahq/platform/commit/5ecfe26f69a2c58ab95fcbeeed4d12a85996fd4d))
* **console:** agent teams console ([#113](https://github.com/kiongahq/platform/issues/113)) ([d00b1e5](https://github.com/kiongahq/platform/commit/d00b1e5337b9759218bacd2dfa48ded70fb4ea22))
* **console:** auto-collapse the sidebar to icons until the pointer is on it ([#127](https://github.com/kiongahq/platform/issues/127)) ([ce432b9](https://github.com/kiongahq/platform/commit/ce432b9e8288e8cc05d0dd77c0c269503548d0ab))
* **operator:** application, function and model deployment controllers ([#142](https://github.com/kiongahq/platform/issues/142)) ([509e486](https://github.com/kiongahq/platform/commit/509e4869c35e0f43d1f6a890572b9b1cf260f5df))
* **projects:** offer start-from-scratch creation by default ([393d5d9](https://github.com/kiongahq/platform/commit/393d5d950b7056f76b626fe2bb8cf52d9243d4e0))
* **projects:** support creation without a scaffold template ([be7a1dd](https://github.com/kiongahq/platform/commit/be7a1dd02853b713e727f212403a0c4a067b685a))
* rename mlaiops to kionga ([#125](https://github.com/kiongahq/platform/issues/125)) ([7938c78](https://github.com/kiongahq/platform/commit/7938c7872c7a72c31d6e299772a0bc869e3a36fd))
* **sandbox:** sandbox manager, drivers, client and gVisor attack suite ([#114](https://github.com/kiongahq/platform/issues/114)) ([8b08959](https://github.com/kiongahq/platform/commit/8b08959d8074e39cbf78f3f1bc1b3396e1f2520d))
* **studio:** preserve navigation shell and refine icon-based editor ([5f2c421](https://github.com/kiongahq/platform/commit/5f2c421e9db4dfe0c8589b84755070721bd63b68))


### Fixes

* **agents:** give each agent its own runtime token ([#118](https://github.com/kiongahq/platform/issues/118)) ([34c5b0d](https://github.com/kiongahq/platform/commit/34c5b0d553607f57003e41171f35beb8dec142ab))
* **console:** animate sidebar expansion without shifting content ([8b4e4de](https://github.com/kiongahq/platform/commit/8b4e4de3e40b74b926b479213f00c2c0da7356c2))
* **console:** open the application's dropdown list in every browser ([#121](https://github.com/kiongahq/platform/issues/121)) ([dd15cb4](https://github.com/kiongahq/platform/commit/dd15cb4922b10a7958438753b6adb23c59c3e518))
* **designer:** keep dragged nodes visible ([#120](https://github.com/kiongahq/platform/issues/120)) ([b739ce0](https://github.com/kiongahq/platform/commit/b739ce09724996c5d9f2f9dec42bf0f5f761f709))
* **ingest:** accept unknown fields on step reports and traces ([#107](https://github.com/kiongahq/platform/issues/107)) ([867ce32](https://github.com/kiongahq/platform/commit/867ce32d3cf8076fc939248e37318d9825531a7e))
* **knowledge:** restrict env: references on knowledge bases and API connections ([#111](https://github.com/kiongahq/platform/issues/111)) ([4998934](https://github.com/kiongahq/platform/commit/4998934fdca2c89ad0974d1520eaac2400dc9a17))
* P1 security and durability fixes, plus runtime and trace-proxy counterparts ([#104](https://github.com/kiongahq/platform/issues/104)) ([aa611fd](https://github.com/kiongahq/platform/commit/aa611fd0c2bc867ecbfadbef911be66331b308b6))
* resolve open CodeQL code-scanning alerts ([#106](https://github.com/kiongahq/platform/issues/106)) ([212c3a0](https://github.com/kiongahq/platform/commit/212c3a00c0e5b55483b4208207faf208aa6c8d02))
* **security:** Go 1.26.11 for net/http GO-2026-6859 ([#128](https://github.com/kiongahq/platform/issues/128)) ([dd4846d](https://github.com/kiongahq/platform/commit/dd4846de67003530fb8ce6ae762c716ad769da10))


### Documentation

* explain template-free creation and resource constraints ([0dc8ccf](https://github.com/kiongahq/platform/commit/0dc8ccf9faccdf9cc4a9a1a261941e94ddf6bece))


### Maintenance

* bump contracts to the kionga rename ([#126](https://github.com/kiongahq/platform/issues/126)) ([cb67405](https://github.com/kiongahq/platform/commit/cb67405cfecd425c65292d77b5d7370e15e80bff))

## 0.1.0 (2026-11-02)


### Features

* **access:** add self-service request workflow ([925ab1e](https://github.com/kiongahq/platform/commit/925ab1efe3d577076b46f387a313053622c7aee7))
* **access:** preserve role, grant and policy workflows in React ([ff6006a](https://github.com/kiongahq/platform/commit/ff6006ab45737129c75e11980048d6df941f01d7))
* **agent-designer:** error-port fallbacks and extract on the canvas ([0510bd6](https://github.com/kiongahq/platform/commit/0510bd6b23d66f95946ddecf5423c2148a5dcc17)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** graph overview minimap ([2db10c1](https://github.com/kiongahq/platform/commit/2db10c11de54394419441f72b0fca8710f52f873)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** human approval requests ([a4d49de](https://github.com/kiongahq/platform/commit/a4d49de8bb16a64c3b5b3ac37d0635480882812f)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** judged metrics, tool accuracy, slices and case reviews ([63e9407](https://github.com/kiongahq/platform/commit/63e9407eb42d92d2823f9c41e5cb030fe354222c)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** judged metrics, tool accuracy, slices and reviews in the console ([0e33b5e](https://github.com/kiongahq/platform/commit/0e33b5e79e6f151a84f39f1205223c966e112ffd)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** list a project's published versions for flow pickers ([977fc23](https://github.com/kiongahq/platform/commit/977fc23e5cb5c5b329a4db3b8267ec3be8b570c9)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** live token deltas on run event streams ([86d68d6](https://github.com/kiongahq/platform/commit/86d68d6112a05dae89369920048c747eca59d34d)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** live token streaming and approvals in the playground ([bc8313f](https://github.com/kiongahq/platform/commit/bc8313fbd72546d51025b3f07d5a25cb6917a14a)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** multi-select, copy/paste and bulk delete ([5aa0c6c](https://github.com/kiongahq/platform/commit/5aa0c6cbf245bf84c6e2c5509c7519a17a8c5d77)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** per-deployment operations dashboard ([7ce6843](https://github.com/kiongahq/platform/commit/7ce6843a1daeea5fbe917502abb452d765710458)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** registry 1.2.0 and nested version resolution ([abe4912](https://github.com/kiongahq/platform/commit/abe491246efd38de9fa52745a9003143ec5ed8ed)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** router, join, approval and flow nodes on the canvas ([ac3bc20](https://github.com/kiongahq/platform/commit/ac3bc20a7842ba22bc1ff920d9a60a61857342c3)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** run, evaluate, publish and deploy native agent graphs ([269bde4](https://github.com/kiongahq/platform/commit/269bde4b11c37c00eec25696cc9b150f5982b888)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** search the component palette ([9a63a9c](https://github.com/kiongahq/platform/commit/9a63a9c50b21a228a2a77221081249d1d3d4a7a0)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** snap to grid ([b435a42](https://github.com/kiongahq/platform/commit/b435a42c6d3bd1a2efbaa9822c173182abfd75d8)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agent-designer:** validate connections and improve graph editing ([fe3b444](https://github.com/kiongahq/platform/commit/fe3b444df2fbf70af7afbd8251375c5ebc397de8))
* **agentgraph:** registry 1.1.0 with error ports, extract and field patterns ([aff116b](https://github.com/kiongahq/platform/commit/aff116bbdb12e84a62b0b1e352cd2aa9e2cdb95c)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agents:** per-deployment operations data ([a64144e](https://github.com/kiongahq/platform/commit/a64144e653fccef7bc4cb108fccd23dadadd3417)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **agents:** real agentic AI layer — LangGraph runtime, SDK primitives, gateway invoke path ([95d85f7](https://github.com/kiongahq/platform/commit/95d85f7fb48afecf953bc8a0b87b82e2c21ecc9f))
* **agents:** retain agent deployment controls in React ([46ca71e](https://github.com/kiongahq/platform/commit/46ca71ece0ff36a0f6e8b1e9298588a7db6d8704))
* **agents:** save standalone nodes and expand native palette ([50a725f](https://github.com/kiongahq/platform/commit/50a725fe66f0e9155cc8998a262f84d6b0184a96))
* **agents:** support Agno, NOOA, and extensible framework adapters ([a945fd8](https://github.com/kiongahq/platform/commit/a945fd8c01c7dc7dfa53a8556768b49dbe8acc74))
* **api-docs:** render the gateway contract with bundled Swagger UI ([44a4535](https://github.com/kiongahq/platform/commit/44a45355abd773be197a06883dfdec7d50f4d6c4))
* **api:** add searchable human-readable reference ([3183bcf](https://github.com/kiongahq/platform/commit/3183bcf1cca3a4650c1c4b9b47da45b10adf8b3c))
* **api:** centralize authenticated requests and session failures ([4fa735f](https://github.com/kiongahq/platform/commit/4fa735f6eed83b165a4735dd982447194a619378))
* **articles:** display published content and author metadata ([dc62aed](https://github.com/kiongahq/platform/commit/dc62aed61313249ab0cb804370d1a455d200f7d5))
* **articles:** provide reusable publication article cards ([c4f91a8](https://github.com/kiongahq/platform/commit/c4f91a853b2be0538c6f6a4722e6f6c5846c7658))
* **articles:** render validated article blocks with safe React elements ([4f5b1bb](https://github.com/kiongahq/platform/commit/4f5b1bbe8e69b3482cfd08fdbdbdbe9a784263d4))
* **auth:** add provisioned user RBAC and quotas ([ce55e9b](https://github.com/kiongahq/platform/commit/ce55e9b625c8511041f0e88f444da142129f7d38))
* **auth:** render organization providers and local login in React ([6a26225](https://github.com/kiongahq/platform/commit/6a26225b6a896cd37556df73f1a106cebb810f23))
* **auth:** require login for console access ([567560a](https://github.com/kiongahq/platform/commit/567560a2c3aff3fc5b1defbeee33834604faa1af))
* **auth:** sign up on first single sign-on ([4b70219](https://github.com/kiongahq/platform/commit/4b702196f72241e73e2f5a8dc7cbcf50412b468c))
* **auth:** single sign-on through an OIDC broker alongside local accounts ([3212a4a](https://github.com/kiongahq/platform/commit/3212a4a09ee41b867b6e61bb90604dd772a431f8))
* **blog:** add persisted engineering publication ([ff7fac1](https://github.com/kiongahq/platform/commit/ff7fac14cc4863165d2d6cebf3f6966ff3855b66))
* **brand:** render the footer wordmark as responsive ASCII characters ([2ac01b8](https://github.com/kiongahq/platform/commit/2ac01b86fc57ff7d78fd62c3038f9d68c1bcfb27))
* capture versioned Langflow flow snapshots ([74859c6](https://github.com/kiongahq/platform/commit/74859c6ed1178883932f12e0eec671bb4752eba3))
* **cli:** pipeline export, validate and apply for Git-reviewed definitions ([fac2dbe](https://github.com/kiongahq/platform/commit/fac2dbe9a85dd586728a5fa8e3b2f73fdf0b1e1f))
* **code:** preserve JSON numbers and YAML metadata during formatting ([02ba497](https://github.com/kiongahq/platform/commit/02ba497f284f5035ac7a1b1a66249da53e895a43))
* **code:** tokenize source using the bundled highlighter ([643a48f](https://github.com/kiongahq/platform/commit/643a48fbfdb8b604810ed91c2eb27b256fc9431d))
* coherent console, versioned pipeline DAGs and scheduling ([6847578](https://github.com/kiongahq/platform/commit/68475789709db9f60b5c08530f30a68cf64faf97))
* complete Kionga platform foundation ([f0f8941](https://github.com/kiongahq/platform/commit/f0f89417c9a4bbf75a6ef056e6e065b948d95ab1))
* **config:** load the Agent Designer runner token from a secret file ([2550744](https://github.com/kiongahq/platform/commit/2550744b5ce061657c3c0b2df3a6d191ef3c52d6)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **console:** add groups, policies, attachments and access simulator tabs ([ac6b2a5](https://github.com/kiongahq/platform/commit/ac6b2a575042763abe9b363aef113f9ab026efa4))
* **console:** add metadata drilldowns and mounted notebook storage ([464a4c9](https://github.com/kiongahq/platform/commit/464a4c91bdbe6cd44cf5afeafcdfa078725f9e73))
* **console:** dispatch operational screens and adopter publishing ([3d7ef50](https://github.com/kiongahq/platform/commit/3d7ef501351fe21268b6650f4999025d1411d814))
* **console:** EduSight-style shell, balanced views and resizable sidebar ([f5ec1a5](https://github.com/kiongahq/platform/commit/f5ec1a57da4026401c994c7e6600e6cbd3766dc5))
* **console:** full web workspace — every PRD panel, live over SSE ([01adeae](https://github.com/kiongahq/platform/commit/01adeae3819a06f1dba6989b530ff53ef1b1ffc7))
* **console:** harden navigation dialogs and backend actions ([04fc25c](https://github.com/kiongahq/platform/commit/04fc25c2b6585891524eba76cf711b69be9ece9f))
* **console:** organize operational navigation and explicit theme choices ([76ae27b](https://github.com/kiongahq/platform/commit/76ae27b451035c4d27b2233f4fb870453706e826))
* **console:** refine workspaces, graphs and repository integrations ([ad3787a](https://github.com/kiongahq/platform/commit/ad3787ac6294aa943e6273edd1457ba4d6945b6b))
* **console:** run scaffold in workspace with confirmation and live progress; feature store cards and data connections ([ab64123](https://github.com/kiongahq/platform/commit/ab64123a51ce3ac978a7dadc797ccc3a4abe566e))
* **console:** search authorized resources from the top bar ([5053088](https://github.com/kiongahq/platform/commit/50530887fb4ac796daf91b417216924b941ada29))
* **console:** use Kionga logo and section icons ([e01d23d](https://github.com/kiongahq/platform/commit/e01d23dfd06b68be52a8f782356d2fed700c8093))
* **control-plane:** add durable resource lifecycle APIs ([943a9bd](https://github.com/kiongahq/platform/commit/943a9bdbed6a702b0f5da1cd74a1b9afe4d49887))
* **control-plane:** compose functions into governed pipelines ([2614880](https://github.com/kiongahq/platform/commit/2614880524fb7de8966d7c011c6ae84e2181982e))
* **data-plane:** real feature store, object browsing, Langfuse, live catalog ([b1e82fa](https://github.com/kiongahq/platform/commit/b1e82fab9dd8dadf76008fc436d80577fbbc7a16))
* **data:** cancel stale resource queries on navigation ([b76d68e](https://github.com/kiongahq/platform/commit/b76d68ec897a62244fd306326093b9e1aff80b35))
* **data:** manage features, storage, catalog and realtime services ([5a2931e](https://github.com/kiongahq/platform/commit/5a2931ec5a687667d8e5f14ee0f89feca1ff0316))
* **deploy:** add EKS GKE and AKS staging preflight ([92536a7](https://github.com/kiongahq/platform/commit/92536a7f51fb2e232c2bbd2920cab6cb4e880a10))
* **deploy:** add managed production packages and isolated workspaces ([28703a3](https://github.com/kiongahq/platform/commit/28703a31de72dd7d1689661c3f504e4610f44684))
* **designer:** build and persist native agent graphs ([38f28b2](https://github.com/kiongahq/platform/commit/38f28b225124cf3a872d6555c196673284ae1ae1))
* **designer:** inspect deployment operations and live execution ([8edcb3f](https://github.com/kiongahq/platform/commit/8edcb3f4fcb17bfc13ea65b50627c42fa22ad891))
* **designer:** model graph operations and validation ([5011d61](https://github.com/kiongahq/platform/commit/5011d61e7d32c5e0bfe99a0a6349ba66d627a4ef))
* **design:** establish Cobalt tokens and responsive application layouts ([deb8d0e](https://github.com/kiongahq/platform/commit/deb8d0ee5e791ea57803d62436233eeb4ea12e3a))
* **design:** self-host Familjen Grotesk display fonts ([be8d62a](https://github.com/kiongahq/platform/commit/be8d62a3c346cf30525e23a2fe7d0c121a36c42a))
* **design:** self-host IBM Plex Sans body fonts ([cac3fbc](https://github.com/kiongahq/platform/commit/cac3fbcf3f44a05f50751f40575b629625ae95ef))
* **design:** self-host JetBrains Mono source fonts ([23ee1f5](https://github.com/kiongahq/platform/commit/23ee1f5daf8e93ddb5cb1e92ad7bff8c0ad90470))
* **editor:** guard unsaved changes during navigation ([bda739a](https://github.com/kiongahq/platform/commit/bda739ab1724679b6641711d599865215b2661fd))
* **editorial:** autosave, recovery and history client logic; headings start at h2 ([d7ceab5](https://github.com/kiongahq/platform/commit/d7ceab58f313ecff719abe8cea9ba923e91d85a0))
* **editorial:** block content core with sanitized renderer, workflow, revisions, media pipeline and scheduled publisher ([f652792](https://github.com/kiongahq/platform/commit/f65279266c3f71e3e3d451c7573759a4938cc0ff))
* **editorial:** centralize publication requests and membership roles ([b8b8e7c](https://github.com/kiongahq/platform/commit/b8b8e7ccd4037a94b8d44ba3d62f8d4c41fc6c9d))
* **editorial:** editorial API with separate session, membership roles, media endpoint and block-based public blog API ([fe7bd8f](https://github.com/kiongahq/platform/commit/fe7bd8fd25eef41784d7e3c202449bf4e042731a))
* **editorial:** editorial workspace UI, block-rendered public blog with search, tags, authors and highlighting; console links to workspace ([9b6db20](https://github.com/kiongahq/platform/commit/9b6db20bc38dfbf6b91b8f96fac8ca6e9fba03fc))
* **editorial:** preserve rich article blocks across editor conversions ([ff29bec](https://github.com/kiongahq/platform/commit/ff29bec4e47625b822d944c934534feed2e97cd8))
* **editorial:** protect autosave and revision state ([6c6abf3](https://github.com/kiongahq/platform/commit/6c6abf3fe0e53a8a198adead2a88f66723924752))
* establish runnable MLOps platform foundation ([610529d](https://github.com/kiongahq/platform/commit/610529d72b233c3aa2c5d912d00b3e35fff5f0e4))
* **execution:** real pipelines, model serving, serverless, and real-time processing ([21eadce](https://github.com/kiongahq/platform/commit/21eadcea74437d30ea9f58adba042d5a37c89e9a))
* **features:** adapter registry with internal and feast adapters, gateway usage counters ([8572ba2](https://github.com/kiongahq/platform/commit/8572ba21a93ad0111e1bd0ccc9e1567ade2d0c78))
* **features:** feature store and storage connections, definition versions, lineage and freshness API ([612d428](https://github.com/kiongahq/platform/commit/612d428a0a952b836af745e7866c456964698463))
* **features:** point-in-time join, Redis TTL/retention sweep and materialization lineage reporting ([7e2740d](https://github.com/kiongahq/platform/commit/7e2740d54ce38f026fc484517ef29e0609571ac1))
* **frontend:** define shared platform resource types ([bded0d0](https://github.com/kiongahq/platform/commit/bded0d0faa683a622be032e2954d5cad7553ba7e))
* **frontend:** load local fonts through the application root ([547b0de](https://github.com/kiongahq/platform/commit/547b0de8f5634bfb55d5a420d3db83a19f45b993))
* **hosting:** public single-VM deployment — same stack, TLS + OIDC edge ([8631b55](https://github.com/kiongahq/platform/commit/8631b5515cf330eae09a1ab8217c327ea006d0fd))
* **iam:** enforce policies in the gateway and add IAM admin, explain and effective APIs ([d5236f2](https://github.com/kiongahq/platform/commit/d5236f2932da1688671c47323eb4766d9e2187ea))
* integrate Hugging Face and secure project workspace workflows ([f3cd9bf](https://github.com/kiongahq/platform/commit/f3cd9bf4b0565ee161b58e1c2dc83b6e5ffce70e))
* **integrations:** connect standard MLOps service APIs ([9fa678f](https://github.com/kiongahq/platform/commit/9fa678f4fa08549207b85a7f850d4f66d7e0ddb6))
* **k8s:** run container pipeline nodes as hardened Kubernetes Jobs (opt-in) ([55b9bcb](https://github.com/kiongahq/platform/commit/55b9bcb29dddb3c0c3d8ce2753141e33dbd7cccf))
* **landing:** animate a dense ASCII field with a fading cursor trail ([b0de7ff](https://github.com/kiongahq/platform/commit/b0de7ff59b45d025e6e37512937fec881eb6c503))
* **landing:** animate full footer into ASCII Kionga wordmark ([0db2feb](https://github.com/kiongahq/platform/commit/0db2feb584275608eab3541677dfd80d2bfc23ce))
* **landing:** compose the product page without an editorial feed ([60233c3](https://github.com/kiongahq/platform/commit/60233c3a342e681a9683feb7512f98628208022d))
* **landing:** inspect sample resources and their configurations ([7843e6b](https://github.com/kiongahq/platform/commit/7843e6b7251d3cc763c513b22b12058d57d8625f))
* **landing:** offer interactive notebook, IDE and flow samples ([2b9fde5](https://github.com/kiongahq/platform/commit/2b9fde5aedd74b20b652a4e83a2d1825109d70c5))
* **langflow:** retain hosted workspace storage and lifecycle controls ([597f246](https://github.com/kiongahq/platform/commit/597f2464ca6eb45b89a71fa77592a3d7f8f62b04))
* **logs:** inspect service output with shared source controls ([cd634d4](https://github.com/kiongahq/platform/commit/cd634d4f8e12d6d2c21cbacb8829dba2b3380343))
* manage and launch Langflow as a second agent canvas ([92ee7b0](https://github.com/kiongahq/platform/commit/92ee7b0b1674709fe8cf4aa461ebed8317b3467f))
* **navigation:** provide the public product shell ([4159148](https://github.com/kiongahq/platform/commit/41591483c0dbe06d5df5009d72ed76fc2dccd08e))
* **operations:** add onboarding pipeline model and agent lifecycle APIs ([b669f4a](https://github.com/kiongahq/platform/commit/b669f4a1ce583f0ece6b5986c337b8e49391d474))
* **operations:** centralize resource state, tables and form helpers ([5e3d943](https://github.com/kiongahq/platform/commit/5e3d94304a8f580af110c0bd5536b46cf33b5606))
* **operator:** define platform CRDs and agent reconciliation ([a6eacab](https://github.com/kiongahq/platform/commit/a6eacab68f43ebf6f523659ac7887b3965ae5dfb))
* **operator:** image pull secrets for private registries ([8e2d53c](https://github.com/kiongahq/platform/commit/8e2d53c9369120d278bd80c33b99f53e9f911ef5))
* **operator:** reconcile provisioned user workspaces ([f82e768](https://github.com/kiongahq/platform/commit/f82e76887afb241ad5f4516e56bbac2cd202f4d4))
* **operator:** run leader-elected Kubernetes reconciliation manager ([0cf71b3](https://github.com/kiongahq/platform/commit/0cf71b30787a44c88ecd668ef3b4d026e17d6b89))
* **operator:** run leader-elected Kubernetes reconciliation manager ([6774c0d](https://github.com/kiongahq/platform/commit/6774c0d767b821088aa95638f868e9fc0b5c7e10))
* **pipeline-editor:** edit and validate pipeline definitions in React ([3b54cac](https://github.com/kiongahq/platform/commit/3b54cacb1991fac80de78237b868a6075c79bb77))
* **pipelines:** manage pipeline execution and run history in React ([4503e73](https://github.com/kiongahq/platform/commit/4503e73274db46355bf04c23fe383b6f0c266681))
* **pipelines:** manual run preflight, structured logs and log export ([8b20204](https://github.com/kiongahq/platform/commit/8b202041554dd4928dcd8ee9e25a4c2ac6f3f274))
* **platform:** complete lifecycle integration and local reliability stack ([142e9f8](https://github.com/kiongahq/platform/commit/142e9f8b9563f710fbe06b5ff07cb9a0684d81de))
* **platform:** inspect infrastructure and platform service state ([69fcced](https://github.com/kiongahq/platform/commit/69fcced709e305f7a60ee5544da61438ecff54de))
* **policy:** add pure IAM policy evaluator with role baselines ([df3a5a7](https://github.com/kiongahq/platform/commit/df3a5a756bcf17c5cd77d35b23be54610e50cbea))
* **product:** ship operational workspace and production hardening ([77f0b60](https://github.com/kiongahq/platform/commit/77f0b60085820922247ffcc7e56fa3663d3ebfd9))
* **projects:** manage project resources and workspace actions in React ([576cb54](https://github.com/kiongahq/platform/commit/576cb546c8ff8246cdf90f3cfdb8a132d5c1ec71))
* **projects:** structured scaffold jobs executed by the workspace runner; one project path for Jupyter, IDE and scaffold ([bc01222](https://github.com/kiongahq/platform/commit/bc01222ca3a28c9036871e9b002ef31de918da62))
* **publication:** configure a separate origin for reader links ([ab64a73](https://github.com/kiongahq/platform/commit/ab64a731edbac388487cf104a01347751a5471d0))
* **publication:** isolate reader navigation from the product shell ([6ef00c1](https://github.com/kiongahq/platform/commit/6ef00c1081f5b3adbb232a79049188ba90f73e7b))
* **publication:** search and filter the reader article index ([223cd14](https://github.com/kiongahq/platform/commit/223cd14175d839a29de679c818251221c72e2200))
* publish Langflow revisions as managed Kubernetes agents ([776f97c](https://github.com/kiongahq/platform/commit/776f97c2410fc7ebc9b53c5fca6033fcb96d93a7))
* **rbac:** role-based access control end to end + fully functional console ([12e288a](https://github.com/kiongahq/platform/commit/12e288a63d2d9e117979bc0fbdd6066fa2f06b7b))
* **release:** add reviewed versions and consistent publication ([82d6051](https://github.com/kiongahq/platform/commit/82d605179be219be419840b58624a7eac7310433))
* **release:** standardize versions, changelogs and publication ([a7a79e6](https://github.com/kiongahq/platform/commit/a7a79e60a80aca627d9c4ef2ff9fca56a165079a))
* **resources:** manage functions and model deployments in React ([996b1dd](https://github.com/kiongahq/platform/commit/996b1ddbb0dc11a7718a6637ac307ffc989e110f))
* **routes:** expose data, storage and catalog screens ([644c4f7](https://github.com/kiongahq/platform/commit/644c4f7358575e02bc317091ce66fe2c0f381191))
* **routes:** expose function, model and agent screens ([e250288](https://github.com/kiongahq/platform/commit/e250288dc5ddd3716802981f335540b92b0b19a1))
* **routes:** expose overview, projects and pipeline screens ([b3412f5](https://github.com/kiongahq/platform/commit/b3412f5d2ceb8d6c1551e4b59bc440dbd05e4b7e))
* **routes:** expose platform operations and access screens ([dc5c411](https://github.com/kiongahq/platform/commit/dc5c41167275fe60915bec8be18a557862feb762))
* **runs:** inspect execution graphs and job states ([07eca29](https://github.com/kiongahq/platform/commit/07eca291704cae9c6aa819383a73ee8cbe4b7a9a))
* **runtime:** add feature storage tracing metrics and CLI services ([a478574](https://github.com/kiongahq/platform/commit/a4785741b4d53aa8955c41ef4bdc9c2dfcce6e3c))
* **sdk:** add ML lifecycle agent and pipeline primitives ([cf8969a](https://github.com/kiongahq/platform/commit/cf8969a00a4454d3463ca519a7d8177d38041a05))
* **security:** add OIDC verification and role-based access control ([160d855](https://github.com/kiongahq/platform/commit/160d85528b25e37feafbfefe6eeba98967ceb63c))
* **session:** preserve context when authentication expires ([e71a91e](https://github.com/kiongahq/platform/commit/e71a91eea130e42901d3f955e28c34061eda2f50))
* **settings:** add account controls and scoped API keys ([5b074f5](https://github.com/kiongahq/platform/commit/5b074f5e8b7544d1852d15a2943511495968af4f))
* **settings:** manage integrations and explicit light or dark themes ([26d2bda](https://github.com/kiongahq/platform/commit/26d2bda1375c01b8626a1c66c6bef0b51e2af9b7))
* show published agent history beside Langflow snapshots ([05ab4d4](https://github.com/kiongahq/platform/commit/05ab4d4767dfe07ffec2cf43e1cf85f77edb1c2c))
* **storage:** add PostgreSQL repository and transactional outbox ([19f9b61](https://github.com/kiongahq/platform/commit/19f9b61d31a97a5e7f21241cff564e93a83e4362))
* **storage:** recognize the bundled RustFS object store ([9374be6](https://github.com/kiongahq/platform/commit/9374be688502f9f184ae1dfd5b5630344d64fe16))
* **storage:** signed bucket health check and tenant storage admission (no hostPath, allowlisted classes) ([a9aeeb2](https://github.com/kiongahq/platform/commit/a9aeeb25f7360ad1c548ee4c22ad3fed5a6523d9))
* **storage:** use RustFS in platform connection flows ([43b3b6f](https://github.com/kiongahq/platform/commit/43b3b6f0f817809e787df0bf19253fa7e114a0d4))
* **store:** persist IAM groups, versioned policies, revisions and attachments as documents ([670f631](https://github.com/kiongahq/platform/commit/670f631bfa916e2ae3169cb645e57cb718e236a8))
* **store:** scaffold job, feature store connection, version and lineage documents ([ff3a4b6](https://github.com/kiongahq/platform/commit/ff3a4b636e6a795491bad847f9fbd7fdfe1436ed))
* **studio:** expose dedicated document and editorial routes ([ff31d53](https://github.com/kiongahq/platform/commit/ff31d5345d62587f41b0b5ec1f0fa8ba4de753f1))
* **studio:** govern editorial entry and protect unsaved navigation ([92b664d](https://github.com/kiongahq/platform/commit/92b664d4f4e257c0a0b9e24730e18d9eb7277739))
* **studio:** organize posts, authors, reviews and publication settings ([7797f97](https://github.com/kiongahq/platform/commit/7797f97fbcffe9371eaa885d46cace82b365d72a))
* **studio:** preserve structured blocks in the document editor ([0060ae1](https://github.com/kiongahq/platform/commit/0060ae17c31e16a877e75da6de26814a88c809b6))
* **studio:** provide direct rich-text authoring with Tiptap ([ffc98aa](https://github.com/kiongahq/platform/commit/ffc98aa1e83c4e909f5cd5dad9392e363bb16820))
* **studio:** support media, autosave, revisions and article submission ([a1ab851](https://github.com/kiongahq/platform/commit/a1ab851176ae6110e03e7336641bc7cad5dd65c6))
* **ui:** add numbered JSON and YAML editors with formatting ([d9362b0](https://github.com/kiongahq/platform/commit/d9362b04ddc428afa8f87d268ac94a8fa4567bf5))
* **ui:** add numbered source viewers with copy and wrap controls ([eb84c01](https://github.com/kiongahq/platform/commit/eb84c01e86bb97ad961a49f323a4d77e140780b3))
* **ui:** modernize workspace with macOS visual language ([705fd8d](https://github.com/kiongahq/platform/commit/705fd8d7892d6b83b3ebaf71c3aee32674f16d07))
* **ui:** provide licensed Material icons through a shared component ([d34c9c5](https://github.com/kiongahq/platform/commit/d34c9c587c62f306495e098c2249f01c005c9c7e))
* **ui:** restyle workspace as classic Macintosh control panel ([c4d4fc6](https://github.com/kiongahq/platform/commit/c4d4fc6d563117133940fadb6d1b2b5f76b1ab9a))
* **ui:** standardize native dropdown presentation ([ad848f5](https://github.com/kiongahq/platform/commit/ad848f5e4f1853e66bdd0ea08b87cbd82595ca21))
* **ui:** surface effective RBAC access ([905a335](https://github.com/kiongahq/platform/commit/905a335c2d96163a1e4e38d8c61ca9fe538f9d1d))
* **ui:** unify shared appearance and interaction patterns ([91fa3c0](https://github.com/kiongahq/platform/commit/91fa3c0cb01a516df8131b346b887e5ede8cfac8))
* **web:** add Nexus landing page ([6fffa6c](https://github.com/kiongahq/platform/commit/6fffa6c52d0868b15d7b8332d2f61a84544d917e))
* **web:** make landing page interactive ([7ca6769](https://github.com/kiongahq/platform/commit/7ca676928266e97fbd7558c839f065e1ce8f94ca))
* **workbench:** Jupyter dev workbench + service connection guide ([1d9a0fe](https://github.com/kiongahq/platform/commit/1d9a0fe1550b53e7fa700a0abb6edcd93a980e3e))
* **workflows:** ship Git-native function builder ([132f008](https://github.com/kiongahq/platform/commit/132f0085158e7b21bcc385d61ed5d1b571299a37))
* **workspace:** add AI scaffolding and shared browser IDE ([b5814ea](https://github.com/kiongahq/platform/commit/b5814ea47485e85ec22e73fb202f106f95318bde))
* **workspaces:** add browser-local sample computation models ([a243459](https://github.com/kiongahq/platform/commit/a243459b6a5528dcb186d600029dd92410cb0193))
* **workspace:** sidecar scaffold-jobs endpoint with argv allowlist, scrubbed env and token; expose it in Jupyter via jupyter-server-proxy ([6c6776a](https://github.com/kiongahq/platform/commit/6c6776a070b119a4fe1778a8a5144a4c00fc66dd))
* **workspaces:** retain exact instance launch and project context ([b291b7b](https://github.com/kiongahq/platform/commit/b291b7b55ad72bbd58b69a6bc3505e62e9ad54fe))


### Fixes

* **a11y:** WCAG AA scan of every view; fix nested interactive cards ([54f64fb](https://github.com/kiongahq/platform/commit/54f64fb64b30cf364c6d37327b3a40629c844e9d))
* **agent-designer:** guard unsaved navigation and document controls ([7875bdf](https://github.com/kiongahq/platform/commit/7875bdfcb74433a1a4a4ca2f312b73873750be3b))
* allow scoped gateway to read Langflow flow API ([07d0b72](https://github.com/kiongahq/platform/commit/07d0b72f4a6f88f4956779b3d9f0ecbb7ec9e1dc))
* **auth:** authorize public React assets and protect editorial routes ([cec4abe](https://github.com/kiongahq/platform/commit/cec4abe3430a2cf2a1d505a7aa4d35bc9e98f7c6))
* **auth:** list no sign-in providers as [] rather than null ([076d9ad](https://github.com/kiongahq/platform/commit/076d9ada5ecf3052db8c4d4fd80d5caa955998f4))
* **auth:** preserve local sessions across clean application routes ([40ae811](https://github.com/kiongahq/platform/commit/40ae811e59db50dd67936eeb3886e8242eb82fa9))
* **auth:** retain SSO sessions and safe canonical return paths ([294016a](https://github.com/kiongahq/platform/commit/294016ad67d5aea9490a42628e95ac6daa145f73))
* **auth:** SSO login fails with "invalid login state" in Safari and from 127.0.0.1 ([ab5393f](https://github.com/kiongahq/platform/commit/ab5393f66f6e68b8e070a6c87f29e919787f9fa1))
* automation using cicd-updated python version ([8038622](https://github.com/kiongahq/platform/commit/803862291a2c259aa624276dd5b6adafa58b0979))
* **catalog:** render entries without metadata ([e391504](https://github.com/kiongahq/platform/commit/e3915045d23ca81124e3ec8fbced54e7cde0e95f))
* **ci:** build images with Go 1.25 for the pressure-test stack job ([fd3f253](https://github.com/kiongahq/platform/commit/fd3f25300f965094de79f881429af63c141c96a5))
* **console:** normalize nullable identity grants for Langflow ([d8e9d72](https://github.com/kiongahq/platform/commit/d8e9d724adc095143626e5f66bf41ee68ffc72f0))
* **console:** open a newly selected page at its top ([2dc9c40](https://github.com/kiongahq/platform/commit/2dc9c40b30804cd9256be30535d6d6bdac5db02a))
* **console:** refine icon navigation and reset legacy theme defaults ([48318ab](https://github.com/kiongahq/platform/commit/48318abaca382dfc278ba9fb103cc3868930d2b0))
* **console:** scaffold panel says how kionga scaffold picks its folder ([ca3fd46](https://github.com/kiongahq/platform/commit/ca3fd460d5fb968f745edd184b117e67effba883))
* document validated Langflow upstream in flow capture ([f295dbe](https://github.com/kiongahq/platform/commit/f295dbec2616964703b2beefe0c72fffd9624fe1))
* fail closed on missing internal service tokens ([189d5e6](https://github.com/kiongahq/platform/commit/189d5e66626e3abb25c4fee5f331a9673fb99f11))
* **iam:** project selector includes policy-granted projects and hides explicit denies ([dbccf76](https://github.com/kiongahq/platform/commit/dbccf7683de536619589ca7ddcebb4a887d991cd))
* **jupyter:** build the workbench image on amd64 (Node arch mapping) ([266c726](https://github.com/kiongahq/platform/commit/266c72610a2483057a513afc335d04608a3f1fbd))
* **local:** bootstrap buckets without mc image and reuse cached builds ([cb002f8](https://github.com/kiongahq/platform/commit/cb002f8bfadd681e822c4a93314ec8fe7239789e))
* **local:** isolate integration tests and ship healthy MLflow stack ([953bef6](https://github.com/kiongahq/platform/commit/953bef6e9d08fdeeb3c78fa31ebb8ebb4557abc7))
* **realtime:** survive Kafka REST poll timeouts. A transient ReadTimeout ([1d9a0fe](https://github.com/kiongahq/platform/commit/1d9a0fe1550b53e7fa700a0abb6edcd93a980e3e))
* reject additional embedded credentials in flow exports ([3f0378e](https://github.com/kiongahq/platform/commit/3f0378eec37d37d886da9e579cc766f5fa07e647))
* **release:** start unreleased components at version 0.1.0 ([c492122](https://github.com/kiongahq/platform/commit/c4921223ca137f68d2361573c7b121b7e4c55d95))
* **security:** Go 1.26.10, reviewed scanner baseline ([f5022d3](https://github.com/kiongahq/platform/commit/f5022d3427a751e467b1620edbf96989e0324616))
* **security:** golang.org/x/net v0.60.0 and Go 1.26.9 ([21c086e](https://github.com/kiongahq/platform/commit/21c086ebdb8a0f918365508e7c286558bc43904a))
* **security:** patch HTML parsing and harden GitHub OAuth callbacks ([53c350d](https://github.com/kiongahq/platform/commit/53c350d19a35671a0ca873c5b52e935e12f2f0aa))
* **security:** throttle local sign-in, Secure cookies, security headers ([e90839d](https://github.com/kiongahq/platform/commit/e90839d54d57a9ae7cbda9c2a0faa5df7e418dae))
* **smoke:** produce realtime events from the processor container ([36b7707](https://github.com/kiongahq/platform/commit/36b7707cf2624aa804bfe8b704b2b3e096c65a12))
* **stack:** full-stack smoke green — 18/18 platform capabilities verified live ([8aa4abb](https://github.com/kiongahq/platform/commit/8aa4abbb79d752779c40d24c225222c8838ac9ea))
* **store:** strictly increasing record IDs ([bd6ab22](https://github.com/kiongahq/platform/commit/bd6ab22954c49a2165c795a025f3abb57992c6cf)), closes [#76](https://github.com/kiongahq/platform/issues/76)
* **ui:** place logout with account controls ([495de57](https://github.com/kiongahq/platform/commit/495de572c9eb1b90a8d2e3962cae367bf8ef95d8))
* **web:** keep integration marquee on one row ([2a3d302](https://github.com/kiongahq/platform/commit/2a3d3023aa1d1c9ad1918ab2d83760828451c9b6))
* **workspace:** correct IDE startup guidance ([d149824](https://github.com/kiongahq/platform/commit/d149824598cfc7c8afb347f389bc0242f309f5ef))
* **workspace:** make local IDE launch through current gateway ([65966d4](https://github.com/kiongahq/platform/commit/65966d492b9cf27d4ac69c9970893cf580dd78d0))
* **workspace:** restore Jupyter launch and stop stale images ([1730dd3](https://github.com/kiongahq/platform/commit/1730dd337dec4666054aa7fa521b7dacb799d281))
* **workspaces:** authenticate in-platform clients and restore IDE access ([e7e5f4c](https://github.com/kiongahq/platform/commit/e7e5f4c31856a748093f0c9b352711e353f8c476))
* **workspaces:** inject governed platform endpoints ([9d3cea5](https://github.com/kiongahq/platform/commit/9d3cea5d43e51012d4e70732874f983bcfe0d4bc))
* **workspaces:** return canonical application launch links ([267462a](https://github.com/kiongahq/platform/commit/267462af3efc2332bb0f9a78f7bad383368a7845))


### Performance

* **authz:** list projects without one store lookup per project ([40f3613](https://github.com/kiongahq/platform/commit/40f36135c394786097ea77e740c006a35a4221a7))


### Documentation

* add access control guide and record IAM policies in implementation status ([51a7c2c](https://github.com/kiongahq/platform/commit/51a7c2c8427964b14292819156da0456151c8257))
* **architecture:** describe React routing and gateway boundaries ([55e79e5](https://github.com/kiongahq/platform/commit/55e79e59833bc641d6eb215946fab970e62f36f9))
* **contributing:** document frontend checks and authoring conventions ([b8153e9](https://github.com/kiongahq/platform/commit/b8153e9f829b228455c079a579570b3ed964591b))
* define backend operations and production gates ([03278a3](https://github.com/kiongahq/platform/commit/03278a3392e479df4aa985ffd35a1b884cd75a2a))
* **design:** define the shared product and publication design system ([e1eff69](https://github.com/kiongahq/platform/commit/e1eff69ab8647b32d005ea518455ce3cb763d474))
* **editorial:** editor decision record, author/editor/operator guide, API reference; provision kionga-blog-media bucket and gateway media env ([10eb048](https://github.com/kiongahq/platform/commit/10eb048536c72817c4cb46f4e1d19ce07a3565a2))
* **frontend:** document application ownership and build workflows ([b3f49c5](https://github.com/kiongahq/platform/commit/b3f49c51c1871cb4c4e8c340f4448e5da480d953))
* guide distributed Git and function workflows ([150a5bb](https://github.com/kiongahq/platform/commit/150a5bba0835fe9f6484abbdcaa500893090db31))
* product README, CONTRIBUTING and ARCHITECTURE ([9caaed6](https://github.com/kiongahq/platform/commit/9caaed62accd0189eac400a960a29b4c2116cd85))
* production knowledge-base pass — drop dev-process framing ([53fa45d](https://github.com/kiongahq/platform/commit/53fa45da58e73c0d38aa00d3c0ee63bde4fef440))
* **publications:** prepare separate reader-domain integration ([1b17636](https://github.com/kiongahq/platform/commit/1b1763658e2e00a47d94bffa5c20fac083ca13ce))
* **readme:** explain frontend builds and canonical application links ([c8e0ffa](https://github.com/kiongahq/platform/commit/c8e0ffacbdcf14f9bc594fe8cd6ee58c1f89744a))
* **release:** align contributor publication instructions ([5f586bd](https://github.com/kiongahq/platform/commit/5f586bd8a492ddb7f7e68c4c2169e0b9a600b183))
* scaffolding, internal and external feature stores, external object storage; implementation status ([63ff07a](https://github.com/kiongahq/platform/commit/63ff07adffca23d263517dbb65d635501c375fb5))
* **security:** clarify sole-maintainer release review ([ed72b6f](https://github.com/kiongahq/platform/commit/ed72b6fec9e0f8e1360a337671f965f2de3c0bbc))
* **site:** comprehensive MkDocs documentation for the whole platform ([58d18f0](https://github.com/kiongahq/platform/commit/58d18f0d1bb56735b7bc92b6226d4dd488b1fd15))


### Improvements

* **brand:** move product marks into frontend public assets ([d7d27e2](https://github.com/kiongahq/platform/commit/d7d27e2d71126940b360b86b54889d73607b805d))
* **code:** relocate licensed syntax highlighters into the frontend ([c7b8161](https://github.com/kiongahq/platform/commit/c7b8161a4ed5f731436ffcbff03f935ff7e986dd))
* **editorial:** remove the retired vanilla editorial workspace ([758c460](https://github.com/kiongahq/platform/commit/758c460f31d4a64e56f4ac4dba9f313296c39f86))
* **gateway:** embed the frontend export and require built assets ([b4bf715](https://github.com/kiongahq/platform/commit/b4bf715870d5e80bec64a136076bfeb91a59c179))
* **gateway:** serve exported application routes and navigation payloads ([170593e](https://github.com/kiongahq/platform/commit/170593e55c9405f3976192a3e32c64d06bfad7ba))
* **legacy:** retire vanilla console controllers and styles ([c2825f3](https://github.com/kiongahq/platform/commit/c2825f33600935578a2d1160c034eac8a7c5dcba))
* **web:** remove decorative health indicator ([be7b56e](https://github.com/kiongahq/platform/commit/be7b56e72c06b4791e909c2ecb6b9e33be8b0cc6))


### Build and dependencies

* **frontend:** establish the React and TypeScript application toolchain ([149ea1f](https://github.com/kiongahq/platform/commit/149ea1fc491a8671c34f1725572efa00805cbc99))
* **frontend:** export application assets for gateway embedding ([88772be](https://github.com/kiongahq/platform/commit/88772be91a350386bc00f48258ecdb3e60378a21))
* **gateway:** isolate frontend compilation from Go service images ([37f94b9](https://github.com/kiongahq/platform/commit/37f94b9b20820b6d547f03256072b40b4c939633))
* include log-exporter in make build; docs: k8s log source is produced by the Kubernetes executor ([574d076](https://github.com/kiongahq/platform/commit/574d0761298a5dcfc3458c14fa33d63e717658c0))
* wire frontend compilation and checks into local commands ([b7d8888](https://github.com/kiongahq/platform/commit/b7d8888aaf2b65602517e1076b8fe91ea67c4345))


### Automation

* add Build & Publish workflow (images to GHCR) ([a34dbf0](https://github.com/kiongahq/platform/commit/a34dbf0d50e9d6e9f8e6089e3b98c890723ad438))
* add pressure-test lane (full-stack + load + concurrency + vuln scan) ([4870eac](https://github.com/kiongahq/platform/commit/4870eace79b70f67a0f915fcc43da0bb2f57ae27))
* **build:** include frontend sources in gateway image builds ([6f6188d](https://github.com/kiongahq/platform/commit/6f6188dfc6401ecb838a1bf6d63d12f9f5f680cf))
* **checks:** validate React source and exported gateway assets ([13b585a](https://github.com/kiongahq/platform/commit/13b585a48931ea6c7f3e5aa43a315e68b8459981))
* **docs:** publish the documentation site to GitHub Pages ([48c4e5c](https://github.com/kiongahq/platform/commit/48c4e5c9506b8a001670897b2c5d95d292fd56a1))
* **security:** gosec and gitleaks gates; x/oauth2 v0.37.0 ([1411f79](https://github.com/kiongahq/platform/commit/1411f796531180a406d30a9f20828c3b0eeb865c))


### Maintenance

* **editorial:** vendor Editor.js and highlight.js with verified integrity manifest ([0260ad8](https://github.com/kiongahq/platform/commit/0260ad8c5086bbf8c08be433ac02c848733d2da4))
* **git:** exclude generated frontend builds and runtime output ([acb5035](https://github.com/kiongahq/platform/commit/acb5035772d853a8c7dca293dea1279edc2c926b))
* ignore local tooling and secret files ([314e0d7](https://github.com/kiongahq/platform/commit/314e0d73f18298d28c22e1cf15d6fe30f8f1932b))
* **migrate:** move to the ml-ai-ops organization ([d2a0f6f](https://github.com/kiongahq/platform/commit/d2a0f6f592ab6afc49628a63702bd2f212af31e0))
* **migrate:** rename repo to ml-ai-ops/platform ([17509be](https://github.com/kiongahq/platform/commit/17509befe948e8b2db68836a74a2c0d6b97c65d0))
* move to the kiongahq org; Go module github.com/kiongahq/platform, ghcr.io/kiongahq images, Kionga product name ([c69f52d](https://github.com/kiongahq/platform/commit/c69f52dea4b0545d2c80867b238a3c546142f6ca))
* publish MIT license and update contracts pin ([9b0118a](https://github.com/kiongahq/platform/commit/9b0118afd1065fd805aff8c4b603a7602b543e20))
* remove external product references from checks ([d1e239c](https://github.com/kiongahq/platform/commit/d1e239ca946479bf6c0df683368964eb1157eb79))
* remove the platform PRD document and all references to it ([3f31e80](https://github.com/kiongahq/platform/commit/3f31e804af019eebe61269323f5a8cd33f1d7d7c))
* split components into their own kiongahq repositories ([77bef67](https://github.com/kiongahq/platform/commit/77bef675c378387f6599976077ef7482f55203a7))
* **vendor:** remove unused legacy graph and block editor distributions ([dd317e6](https://github.com/kiongahq/platform/commit/dd317e6e35a0f6196a24f1c7dcc113928b858c1c))

## Changelog

Reviewed release pull requests add versioned changes here.
Existing tags and releases remain available in [GitHub](https://github.com/kiongahq/platform/releases).
