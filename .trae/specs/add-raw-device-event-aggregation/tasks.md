# Tasks

- [x] Task 1: Envelope 增加服务端 event_id：在不改变认证/命令契约的前提下，让已认证业务上行消息具备唯一事件标识。
  - [x] SubTask 1.1: 在 `internal/rawdevice/envelope.go` 的 `Envelope` 中新增 `EventID string \`json:"event_id,omitempty"\``；调整 `encodeUpstream` 接收并输出 `event_id`，非空时置于 Envelope 前部，空字符串时不输出该字段。
  - [x] SubTask 1.2: 新增 UUIDv7 生成辅助函数（`github.com/google/uuid` 的 `NewV7`），供已认证上行消息使用，不读取设备 payload 中任何 ID。
  - [x] SubTask 1.3: 更新 `handleFirstMessage` 与 `handleAuthenticatedMessage` 调用点：认证请求传空 event_id；已认证业务消息生成 event_id 并在生成失败时记录错误、计入发布错误、丢弃该消息。
  - [x] SubTask 1.4: 更新 `envelope_test.go` 与 `contract_test.go` 中逐字节断言：认证请求 Envelope 不变，已认证事件 Envelope 增加 `event_id` 且 payload 字节保持不变。

- [x] Task 2: 汇总频道配置与双发布：实现 `raw_device.aggregate_channel` 配置、默认值和双发布逻辑。
  - [x] SubTask 2.1: 在 `internal/configtypes/types.go` 的 `RawDevice` 增加 `AggregateChannel`（mapstructure `aggregate_channel`，默认 `$device:events`，含 doc 说明空值关闭）；在 `internal/rawdevice/config.go` 的 `Config` 与 `configFromTypes` 中映射并校验（允许空值；非空时禁止 `*`、空白，且不得匹配命令频道命名规则）。
  - [x] SubTask 2.2: 在 `internal/config/validate.go` 的 `validateRawDevice` 中补充与 `configFromTypes` 一致的 `aggregate_channel` 校验，避免配置包与运行时行为不一致。
  - [x] SubTask 2.3: 在 `internal/rawdevice/connection.go` 的 `handleAuthenticatedMessage` 中改为一次编码、两次发布：先设备专属频道，再汇总频道（仅当配置非空）；分别更新成功/失败计数与日志，日志包含 `connection_id`、`device_id`、`event_id`、`channel`。
  - [x] SubTask 2.4: 在 `internal/rawdevice/manager.go` 的计数器中新增汇总发布成功/失败计数并暴露到 `managerStats`。
  - [x] SubTask 2.5: 新增/更新测试：`connection_test.go` 覆盖双发布同字节同 event_id、汇总关闭、汇总发布失败；`config_test.go` 覆盖默认值、空值关闭、通配符/空白/命令频道冲突非法；`internal/config/validate_test.go` 增加默认值与非法用例断言。

- [x] Task 3: 汇总频道订阅权限校验：在启动阶段强制汇总频道必须为私有频道且不与内部频道冲突。
  - [x] SubTask 3.1: 在 `internal/rawdevice/extension.go` 中新增并调用 `validateAggregateChannel(runtimeCfg, cfg)`：汇总非空时要求 `cfg.Channel.PrivatePrefix` 非空且频道以其开头；禁止与 `AuthChannel` 相同；禁止匹配 `commandChannelDevice`；返回可定位到配置项的错误。
  - [x] SubTask 3.2: 增加单元测试覆盖：非私有频道拒绝、私有前缀为空拒绝、与认证频道相同拒绝、命令频道命名拒绝、默认配置与合法私有频道通过；保持 `app_test.go` 现有启用/禁用行为不变。

- [x] Task 4: 汇总发布指标接入现有监控体系。
  - [x] SubTask 4.1: 在 `internal/metrics/accessors.go`、`internal/metrics/metrics.go` 注册 `raw_device_aggregate_publish_total{result}` CounterVec 并导出全局变量，沿用现有命名与 `constLabels` 方式。
  - [x] SubTask 4.2: 在 `internal/rawdevice/metrics.go` 增加 nil 安全的 `metricsAggregatePublish(result)`；在双发布路径调用 `success`/`error`。

- [x] Task 5: 集成与契约测试、兼容性回归：验证端到端契约与旧频道兼容。
  - [x] SubTask 5.1: 在 `contract_test.go` 增加：已认证事件在设备专属频道与汇总频道收到完全相同的 Envelope 字节；`event_id` 可解析且为 UUIDv7；认证请求与未认证消息不进入汇总频道；两条消息 `event_id` 一致。
  - [x] SubTask 5.2: 回归现有 Raw Device 单元/集成/多节点测试，确认认证、命令、原设备专属频道、Redis 多节点行为不因新增字段或额外发布而失败。
  - [x] SubTask 5.3: 执行 `gofmt`、`go vet`、`go test ./internal/rawdevice/... ./internal/config/...`，记录结果；若环境缺少 Redis 等外部依赖，明确说明跳过的测试。

- [x] Task 6: 更新配置与部署文档。
  - [x] SubTask 6.1: 更新 `docs/raw_device/connection.md`：频道汇总表增加 `$device:events`，新增汇总频道章节说明 Envelope 字段、`aggregate_channel` 配置、空值关闭、部分发布失败语义。
  - [x] SubTask 6.2: 补充部署说明：Queue Consumer 使用独立客户端身份与订阅 Token（channel 声明 `$device:events`，user 与连接 Token 一致），namespace `device` 必须已配置；第一阶段单 Consumer 实例；普通 PUB/SUB 可能丢消息，不可宣称零丢失。

# Task Dependencies

- Task 2 depends on Task 1（双发布必须复用同一 Envelope 字节）。
- Task 3 depends on Task 2（需要 `AggregateChannel` 配置字段）。
- Task 4 depends on Task 2（需要双发布结果分支）。
- Task 5 depends on Task 1、Task 2、Task 3、Task 4。
- Task 6 depends on Task 2、Task 3 的最终配置字段与校验行为。
- Task 1 与 Task 2 的配置部分可并行，但 Task 2 的双发布实现必须等待 Task 1 的编码函数签名确定。
