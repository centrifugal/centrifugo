# Raw Device 设备事件汇总频道与双发布 Spec

## Why

`dms-server-queue` 需要以单一固定频道消费所有已认证设备的上行消息，而当前 Raw Device 只把业务消息发布到 `$device:{device_id}:event`，无法在不引入频道通配符或独立设备网关的前提下完成解耦。本次在 Centrifugo 侧补齐汇总频道、服务端事件 ID 与双发布能力，作为跨项目设备消息桥接的第一阶段交付。

参考文档：`E:\code\dms-server-queue\docs\centrifugo.md`（第 4、7、8、10、13、14.1 章）。

## What Changes

- 在 Raw Device 上行 Envelope 中新增服务端生成的 `event_id`（UUIDv7），仅用于已认证的业务上行消息，不信任设备提供的任何 ID。
- 新增 `raw_device.aggregate_channel` 配置，默认 `$device:events`，空字符串可关闭汇总发布，作为独立回滚开关。
- 已认证设备业务消息执行双发布：先发布到原有 `$device:{device_id}:event`，再使用同一份 Envelope 字节发布到汇总频道。
- 双发布失败相互独立，分别记录日志与指标，不引入事务性发布或重试补偿（与设计文档第 8 章一致）。
- 启动时校验汇总频道必须位于私有频道前缀（默认 `$`）下，且不能与命令频道等内部频道冲突，从而由 Centrifugo 既有私有频道机制保证只有持有订阅 Token 的 Queue Consumer 才能订阅。
- 增加 `raw_device_aggregate_publish_total{result}` 指标及对应统计计数器。
- 更新 Raw Device 频道说明与配置/部署文档。

## Impact

- Affected specs: Raw Device 事件 Envelope、设备上行频道契约、汇总频道订阅权限、Raw Device 可观测性与部署配置。
- Affected code:
  - `internal/rawdevice/envelope.go`：Envelope 增加 `event_id`，编码函数支持事件 ID。
  - `internal/rawdevice/connection.go`：已认证消息生成 `event_id` 并执行双发布。
  - `internal/rawdevice/config.go`、`internal/configtypes/types.go`、`internal/config/validate.go`：新增 `aggregate_channel` 配置、默认值与校验。
  - `internal/rawdevice/extension.go`：汇总频道私有前缀与冲突校验。
  - `internal/rawdevice/manager.go`、`internal/rawdevice/metrics.go`、`internal/metrics/accessors.go`、`internal/metrics/metrics.go`：汇总发布统计与 Prometheus 指标。
  - `internal/rawdevice/*_test.go`、`internal/config/validate_test.go`：新增与更新测试。
  - `docs/raw_device/connection.md`：补充汇总频道、配置与部署说明。
- External systems: `dms-server-queue` 的 Centrifugo Consumer 需按本文档定义的频道与 Envelope 契约订阅；PHP 现有消费方式不改变。
- 兼容性影响：`$device:{device_id}:event` 消息会在原有字段基础上**附加** `event_id` 字段，频道名称、方向、`connection_id`/`device_id`/`message_type`/`payload` 语义与 payload 原始字节均不变；消费方需按 JSON 解析而非固定字段顺序。

## 已核实事实与冻结决策

### 当前仓库事实

- Raw Device 上行统一入口为 `connection.handleAuthenticatedMessage`，当前发布到 `cfg.eventChannel(deviceID)`。
- `Envelope` 定义于 `internal/rawdevice/envelope.go`，`payload` 使用 `json.RawMessage` 语义保证原始字节不被重写；`encodeUpstream` 手工拼接 JSON 以避免重新序列化。
- 认证请求发布到 `cfg.AuthChannel`，认证响应/命令 Envelope 使用 `decodeAuthResponse`/`decodeCommandEnvelope`，其契约已冻结并有逐字节测试。
- `$` 为 Centrifugo 默认 `channel.private_prefix`，私有频道的订阅必须携带服务端签发的订阅 Token，且 Token 的 channel/user 必须与连接身份匹配（`internal/client/handler.go`）。
- 当前 `go.mod` 已直接依赖 `github.com/google/uuid v1.6.0`，支持 `uuid.NewV7`。
- Raw Device 指标已按 `internal/metrics` 的 accessor + 注册表模式接入。

### 冻结决策（实施时不得自行变更）

1. **event_id 适用范围**：仅已认证设备业务上行消息生成 `event_id`；认证请求、认证响应、下行命令 Envelope 不新增该字段，保持既有契约逐字节兼容。
2. **event_id 生成方式**：服务端使用 `uuid.NewV7()` 生成，绝不读取或信任设备 payload 中的任何 ID 字段；生成失败时记录错误、计入发布错误并丢弃该条消息。
3. **双发布实现方式**：同一条已认证消息只构造一次 Envelope 字节，先发布设备专属频道，再发布汇总频道；两个频道收到的字节必须完全一致（包括 `event_id`）。
4. **汇总频道开关**：配置项为 `raw_device.aggregate_channel`，默认 `$device:events`；设置为空字符串即关闭汇总发布，用于快速回滚。
5. **可靠性语义**：两次发布相互独立，允许部分成功；分别记录成功/失败日志与指标，不实现事务性发布、持久化桥接或自动补偿（第二阶段再评估 Redis Streams/Outbox）。
6. **订阅权限**：汇总频道必须位于 `channel.private_prefix`（默认 `$`）下，启动时强制校验；Queue Consumer 使用独立客户端身份与订阅 Token 订阅，设备侧 Raw Handler 不实现 Centrifugo 客户端协议，无法订阅任何业务频道。
7. **message_type 语义**：保持现有冻结契约（WebSocket 帧类型，文本为 1），不改为设备业务消息类型，避免破坏现有 PHP 消费契约。
8. **旧频道兼容**：`$device:{device_id}:event` 只新增 `event_id` 字段，字段顺序与 payload 字节保持确定性；不可改变频道命名或发布方向。

## 不在本次范围

- `dms-server-queue` 的 Consumer、Worker、Asynq 任务与幂等实现（另一仓库）。
- PHP 内部设备消息接口与业务幂等。
- Redis Streams / Outbox 等持久化消息桥接。
- 多 Consumer 实例的负载均衡消费机制。
- 设备端协议、认证流程、下行命令行为变更。

## ADDED Requirements

### Requirement: Raw Device 事件 Envelope 增加 event_id

系统 SHALL 为每条已认证设备业务上行消息生成全局唯一的服务端 `event_id`，并将其写入发布到设备专属频道和汇总频道的 Envelope。

#### Scenario: 已认证业务消息生成唯一 event_id

- **WHEN** 已认证设备发送一条业务消息
- **THEN** Envelope 包含服务端生成的 UUIDv7 `event_id`，且同一连接后续消息的 `event_id` 互不相同

#### Scenario: 设备不能指定 event_id

- **WHEN** 设备 payload 内自带 `event_id` 或类似字段
- **THEN** 发布 Envelope 中的 `event_id` 仍为服务端生成值，设备字段只作为原始 payload 内容保留，不影响事件标识

#### Scenario: 非业务 Envelope 不含 event_id

- **WHEN** 构造认证请求、认证响应或下行命令 Envelope
- **THEN** 这些消息的 JSON 不新增 `event_id` 字段，原有逐字节契约保持不变

### Requirement: 设备消息汇总频道与双发布

系统 SHALL 在 `raw_device.aggregate_channel` 配置非空时，将每条已认证设备业务消息同时发布到设备专属频道和汇总频道，并在两个频道使用完全相同的 Envelope 字节。

#### Scenario: 双发布成功

- **WHEN** 已认证设备发送业务消息且汇总频道已启用
- **THEN** `$device:{device_id}:event` 与汇总频道各收到一条消息，两者的 `event_id`、`connection_id`、`device_id`、`message_type`、`payload` 完全一致

#### Scenario: 未认证消息不进入汇总频道

- **WHEN** 设备尚未认证、认证失败或认证过程中发送消息
- **THEN** 汇总频道不产生任何发布

#### Scenario: 汇总发布可关闭

- **WHEN** `raw_device.aggregate_channel` 配置为空字符串
- **THEN** 只发布到 `$device:{device_id}:event`，汇总频道不产生发布，设备专属频道行为与开关前一致

#### Scenario: 部分发布失败

- **WHEN** 设备专属频道发布成功而汇总频道发布失败，或反之
- **THEN** 系统分别记录成功与失败，保留已成功的发布，不回滚、不重复发布，并输出包含 `event_id`、`device_id` 与目标频道的告警日志

### Requirement: 汇总频道订阅权限

系统 SHALL 保证只有持有有效订阅 Token 的授权 Queue Consumer 才能订阅汇总频道，普通设备与匿名客户端不能订阅。

#### Scenario: 启动时校验私有频道

- **WHEN** Raw Device 启用且 `aggregate_channel` 非空，但该频道不以 `channel.private_prefix` 开头，或 `channel.private_prefix` 为空
- **THEN** 启动失败并返回明确错误，不得以公开或匿名可订阅频道承载设备消息汇总

#### Scenario: 汇总频道与内部频道冲突

- **WHEN** `aggregate_channel` 与认证频道相同，或匹配设备命令频道命名规则（`{event_channel_prefix}{device_id}{command_channel_suffix}`）
- **THEN** 启动失败并返回明确错误，避免汇总消息被误当作内部命令分发

#### Scenario: 未授权订阅

- **WHEN** 客户端在没有有效订阅 Token 的情况下尝试订阅汇总频道
- **THEN** Centrifugo 既有私有频道机制返回权限拒绝，消息不会外泄

### Requirement: 汇总发布可观测性

系统 SHALL 为汇总频道发布结果提供日志与 Prometheus 指标，便于定位部分发布失败与消费缺失。

#### Scenario: 指标记录

- **WHEN** 汇总频道发布成功或失败
- **THEN** `raw_device_aggregate_publish_total{result="success|error"}` 递增，内部统计快照同步可读

#### Scenario: 日志追踪

- **WHEN** 汇总频道发布失败
- **THEN** 输出包含 `connection_id`、`device_id`、`event_id`、`channel` 的告警日志，不输出完整敏感 payload

## MODIFIED Requirements

### Requirement: 认证后消息转发与频道隔离

系统 SHALL 仅根据服务端状态生成频道，不允许设备指定频道或伪造设备身份；已认证业务上行消息 SHALL 按本规格执行设备专属频道与汇总频道的双发布。

#### Scenario: 已认证上行

- **WHEN** 已认证设备发送业务消息
- **THEN** Handler 使用已绑定 Session 的 `device_id` 生成 `$device:{device_id}:event`，生成一次 `event_id` 与 Envelope，并（汇总频道启用时）以相同字节发布到汇总频道

#### Scenario: 未认证或伪造请求

- **WHEN** 未认证设备发送业务消息，或任何设备 payload 自带 `device_id`、频道字段
- **THEN** 不发布到设备事件频道或汇总频道、不创建命令订阅，且这些自声明字段不改变路由和身份

## REMOVED Requirements

无。本改造不移除 Centrifugo 既有协议、Handler、API 或配置能力。
