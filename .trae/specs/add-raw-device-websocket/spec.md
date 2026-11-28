# Raw WebSocket 旧设备接入改造 Spec

## Why

现有无人售货设备无法升级，必须继续使用原始 WebSocket JSON 协议；同时需要把连接层从 PHP EasySwoole 解耦到 Centrifugo，并保留 React 管理后台和 PHP 业务系统的现有工作方式。

本规格将 `docs/feat.md` 整理为可分阶段实施的修改需求。最高优先级是：旧设备零改造、Raw Handler 与原生 Handler 隔离、原始消息字节不被重写、不破坏 Centrifugo 原生功能。

## 需求范围与优先级

### 第一阶段必须完成

- 独立 Raw WebSocket 接入及配置、启动、关闭生命周期。
- 设备认证协调、设备身份绑定、连接管理和原始消息双向转发。
- 服务端频道生成、认证隔离、超时、大小限制、并发写安全和资源清理。
- Redis 多节点投递验证，以及单元、集成、安全和原生回归测试。

### 生产发布前必须完成

- 连接数限制、消息与认证限流、Ping/Pong、读写及空闲超时。
- 必要日志、Prometheus 指标、优雅关闭、慢消费者与有界队列处理。
- 多节点、重连、重复连接、压力及资源泄漏验证。

### 不在本仓库内实现

- 修改设备端程序或设备 JSON 协议。
- 让设备使用 Centrifugo SDK，或把设备包装成原生 Client。
- 修改原生 Client Protocol、React SDK 接入方式或 Server API 协议。
- 重写 PHP EasySwoole 业务逻辑；本仓库只定义并验证其外部消息契约，使用模拟 PHP 消费者测试。
- 自研 Broker，或将普通 PUB/SUB 宣称为可靠消息队列。
- 第一阶段实现完整 ACK、持久化、重试、幂等和复杂在线状态平台。

## What Changes

- 新增独立的 `internal/rawdevice/` 模块，负责 Raw WebSocket Handler、Session、连接管理、认证协调、消息 Envelope、发布订阅适配、指标和错误处理。
- 新增 `raw_device` 配置，默认关闭；显式启用后注册 `/socket`，并提供路径、频道、连接、消息、超时、Origin 和限流配置及校验。
- 通过当前 App 扩展机制接入 Node、路由和生命周期；优先复用 `Setupper`、`MuxExtender` 与 `Lifecycle.OnStop`，仅在扩展点不足时最小化修改 App。
- 在程序入口注册 Raw Device 扩展，保证默认配置下原有启动行为不变。
- 增加内部消息契约：设备业务 Payload 与 `connection_id`、`device_id`、WebSocket 消息类型等元数据分离，内部 Envelope 不得直接发送给设备。
- 增加 PHP 认证响应契约，认证结果必须同时携带可信 `device_id` 和需要写回设备的原始响应 Payload；不能只返回内部 `message` 字段后由 Raw Handler 自行拼业务 JSON。
- 增加 Redis 多节点下的发布订阅适配及测试；实际接入点必须由 M0 源码验证确定。
- 增加 Raw Device 单元测试、WebSocket 集成测试、安全测试、多节点测试和原生功能回归测试。

## Impact

- Affected specs: Raw WebSocket 接入、设备认证协调、原始消息转发、连接生命周期、内部频道契约、Redis 多节点投递、Raw Device 配置与可观测性。
- Affected code:
  - 新增 `internal/rawdevice/` 及其测试。
  - `main.go`：注册扩展，保持无扩展时行为不变。
  - `internal/app/app.go`、`internal/app/extension.go`、`internal/app/mux.go`：优先不重改；仅在 M0 证明扩展点不足时做最小接入修改。
  - `internal/config/config.go`、`internal/config/validate.go`、`internal/configtypes/types.go`：增加配置结构、默认值、元数据和校验。
  - 对应 App、Config、Raw Device 测试，以及 M0 要求的源码验证文档。
- External systems: PHP EasySwoole 消费者/认证逻辑、Redis、React 原生客户端；PHP 与 React 的既有协议不得改变。

## 已核实的当前仓库事实

- 当前模块为 `github.com/centrifugal/centrifugo/v6`，工作区 `go.mod` 声明 Go 1.27.0。
- 当前 `centrifuge` 依赖为 `v0.40.2-0.20261123055802-0001f9181854`；工作区存在用户未提交修改，实施时不得覆盖或回滚。
- `Node.Publish(channel string, data []byte, opts ...PublishOption)` 已确认存在。
- 当前 `Node.Subscribe(userID, channel, ...)` 是面向已有用户连接的服务端订阅，不是供 Raw Handler 注册任意 Publication 回调的接口，不能直接按原设计假定使用。
- App 已提供 `Components.Node`、`MuxContext.AddRoute` 和生命周期停止钩子，可作为低侵入接入的优先路径。
- 原生 WebSocket 使用 `centrifuge.NewWebsocketHandler`，默认路径仍由 `websocket.handler_prefix` 控制；Raw Handler 必须与其独立。

## 已冻结决策（M0 结论）

以下决策已与需求方确认并冻结，后续阶段不得自行变更：

1. **服务端订阅接入点（已冻结）**：当前 `Node` 无公开的任意 Publication 回调入口，`Node.Subscribe` 仅面向已有用户连接。采用 **Broker 装饰器**方案：在 `internal/app` 的 `Components` 中暴露 broker，`rawdevice` 用装饰器实现按频道 `Subscribe/Unsubscribe`、拦截 `RegisterBrokerEventHandler` 的 Publication 并分发到本地设备连接，再转发给 Node 处理原生订阅。装饰器必须委托 `Controller`、`Closer` 及必要的可选接口，并按频道引用计数避免与 Node 的订阅互相误删。
2. **认证线协议（已冻结）**：`$connection:{connection_id}:response` 使用 Envelope
   `{"connection_id": "...", "success": true, "device_id": "394", "message_type": 1, "payload": <设备原始响应>}`。
   - `payload` 是写回设备的设备原始响应字节，必须原样写回，Raw Handler 不拼业务 JSON。
   - 成功时绑定 `device_id`、进入 AUTHENTICATED、建立命令订阅并写回 `payload`。
   - 失败时 `success=false`、不绑定身份、不建立业务订阅，写回 `payload` 后关闭连接。
   - `connection_id` 必须与当前连接匹配，不匹配、重复或迟到响应一律丢弃并计数。
3. **Payload 编码（已冻结）**：第一阶段仅支持文本 JSON。`payload` 使用 `json.RawMessage` 语义保存原始字节，因此要求认证响应与命令 Envelope 中的 `payload` 是合法 JSON；Binary Frame 一律拒绝并关闭连接。结构上预留 `message_type`，后续如需二进制再引入二进制安全编码。
4. **同设备多连接策略（已冻结）**：采用 **新连接替换旧连接**。新连接认证成功时按 `connection_id` 校验并关闭同设备旧连接，命令只投递给当前活跃连接；旧连接关闭时不得误删新连接。
5. **认证消息规则（已冻结）**：首条设备消息即认证请求（不解析 `action`），发布到 `$device:auth`；认证期间收到的后续消息直接丢弃并计入指标；认证成功后才允许上行进入 `$device:{device_id}:event`；未认证状态不得订阅任何业务频道。
6. **PHP 消费方案与连接状态通知（已冻结）**：PHP 使用 Centrifugo 原生 Client Protocol（WebSocket SDK）实时订阅 `$device:auth` 与 `$device:{device_id}:event`，`phpcent` 仅用于 Server API 发布命令。本阶段（M1–M4）不上报设备上下线状态、不新增状态频道；在线状态平台属于后续阶段。

## ADDED Requirements

### Requirement: 独立 Raw WebSocket 接入

系统 SHALL 在显式启用 `raw_device` 后提供独立 `/socket` WebSocket 端点，且不得修改原生 WebSocket Handler 的协议实现。

#### Scenario: 默认关闭

- **WHEN** 配置中未启用 `raw_device`
- **THEN** 不注册 `/socket`，原生 WebSocket、Server API 和 React SDK 行为保持不变

#### Scenario: 显式启用

- **WHEN** 配置启用 Raw Device 且路径可用
- **THEN** 旧设备可通过 `/socket` 握手并发送原有 JSON，原生 `/connection/websocket` 同时可用

#### Scenario: 路由冲突或配置非法

- **WHEN** Raw Device 路径与已有路由冲突，或限制、超时、频道配置非法
- **THEN** 启动失败并返回明确错误，不得静默降级或覆盖已有路由

### Requirement: 原始消息与内部 Envelope

系统 SHALL 在频道消息中传递连接元数据和原始 Payload，并在设备边界只收发设备原有协议。

#### Scenario: 上行原始 JSON

- **WHEN** 设备发送包含特定字段顺序、空白、数字或转义形式的文本 JSON
- **THEN** PHP 模拟消费者解出 Envelope 后得到的 Payload 字节与设备发送内容一致，Raw Handler 不解析或重排业务字段

#### Scenario: 下行原始 JSON

- **WHEN** PHP 向设备命令频道发布符合契约的 Envelope
- **THEN** 目标设备只收到解码后的原始 Payload 和指定 WebSocket MessageType，不收到 Envelope 包装

#### Scenario: 非契约消息

- **WHEN** Handler 收到无法解码、MessageType 不受支持或超过大小限制的内部/设备消息
- **THEN** 按明确策略拒绝或关闭并记录原因，不得崩溃、转发半截消息或创建无界缓冲

### Requirement: PHP 设备认证与身份绑定

系统 SHALL 将认证请求发布到 `$device:auth`，只信任 PHP 返回的设备身份，并通过 `$connection:{connection_id}:response` 隔离响应。

#### Scenario: 认证成功

- **WHEN** PHP 返回与当前连接匹配且有效的成功响应
- **THEN** Session 绑定 `device_id`、进入 AUTHENTICATED、建立该设备命令订阅，并将响应中的原始设备 Payload 写回设备

#### Scenario: 认证失败或超时

- **WHEN** PHP 返回失败，或超过可配置 `auth_timeout` 仍未收到有效响应
- **THEN** 不建立业务命令订阅、不开放设备事件频道，按协议返回失败/关闭并清理临时订阅和连接资源

#### Scenario: 响应隔离及迟到响应

- **WHEN** 多连接同时认证，或响应的 `connection_id` 不匹配、重复、迟到
- **THEN** 响应不得串线，不得覆盖已关闭或其他连接的状态与设备身份

### Requirement: 认证后消息转发与频道隔离

系统 SHALL 仅根据服务端状态生成频道，不允许设备指定频道或伪造设备身份。

#### Scenario: 已认证上行

- **WHEN** 已认证设备发送业务消息
- **THEN** Handler 将其发布到 `$device:{device_id}:event`，其中 `device_id` 来自已绑定 Session

#### Scenario: 未认证或伪造请求

- **WHEN** 未认证设备发送业务消息，或任何设备 Payload 自带 `device_id`、频道字段
- **THEN** 不发布到设备事件频道、不创建命令订阅，且这些自声明字段不改变路由和身份

#### Scenario: PHP 下行命令

- **WHEN** PHP 发布到 `$device:{device_id}:cmd`
- **THEN** 按已冻结的多连接投递策略将命令交给目标节点上的目标设备连接

### Requirement: 并发安全连接管理

系统 SHALL 为每个连接生成密码学安全的唯一 `connection_id`，并发安全管理 Session 和设备连接映射。

#### Scenario: 并发读写

- **WHEN** 读循环、认证回调和命令回调同时操作一个连接
- **THEN** Session 状态无数据竞争，同一 WebSocket 不并发写，写超时和有界队列策略生效

#### Scenario: 断开及重连

- **WHEN** 设备断开、写失败、服务关闭或旧连接稍后清理
- **THEN** 订阅、定时器、Goroutine、队列和映射均被清理，并按 `connection_id` 校验以避免误删新连接

#### Scenario: 达到连接或未认证连接上限

- **WHEN** 新连接触发已配置上限
- **THEN** 拒绝新连接并记录原因，已有连接不受影响

### Requirement: Redis 多节点消息分发

系统 SHALL 在 Redis Broker 下支持设备连接与 PHP 发布入口位于不同节点，并如实保留普通 Publication 的至多一次投递语义。

#### Scenario: 跨节点下行

- **WHEN** 设备连接 Node 1，PHP 通过 Node 2 发布命令
- **THEN** Node 1 收到一次符合所选多连接策略的命令并写给设备，其他无本地目标连接的节点不写设备

#### Scenario: 跨节点上行及节点重启

- **WHEN** 设备上行事件或节点发生关闭/重启
- **THEN** PHP 消费路径符合已验证语义，连接可重新建立，资源无泄漏；断线期间可能丢失的普通 Publication 不得被描述为已可靠送达

### Requirement: 安全、可观测性与优雅关闭

系统 SHALL 提供消息大小、连接数、未认证连接数、读写/空闲/认证超时、Ping/Pong 和必要限流，并接入现有日志、指标和关闭体系。

#### Scenario: 运行期间

- **WHEN** 连接、认证、发布、订阅或写入成功/失败
- **THEN** 记录规定指标和必要结构化日志，包含 connection_id/device_id 等排障信息但不记录密码、Token 或完整敏感 Payload

#### Scenario: 服务关闭

- **WHEN** App 开始优雅关闭
- **THEN** Raw Handler 停止接收新连接，在关闭期限内清理连接和订阅，并与 Node/Broker 的停止顺序协调，避免关闭后回调

### Requirement: 分阶段验证与原生回归

系统 SHALL 按 M0 至 M4 验证后推进，不得在关键 API 未核实前直接大规模编码。

#### Scenario: M0 门禁

- **WHEN** 准备实现 Raw Handler
- **THEN** 版本、Node/Broker API、订阅取消、Redis 投递、路由和 Shutdown 均有源码或实验依据，开放协议决策已冻结

#### Scenario: 阶段验收

- **WHEN** M1、M2、M3、M4 分别完成
- **THEN** 依次通过双向原型、认证与连接管理、多节点、生产加固验收，并运行格式化、相关测试、竞态检查及原生回归

## MODIFIED Requirements

### Requirement: App 扩展与配置体系兼容

现有 App 启动、扩展路由、配置加载和 Shutdown 流程 SHALL 在接入 Raw Device 后保持原有默认行为；Raw Device 只能通过新增配置和显式扩展接入生效。

#### Scenario: 现有用户升级二进制

- **WHEN** 用户不增加任何 Raw Device 配置并启动新二进制
- **THEN** 原配置可继续加载，已有原生连接、订阅、Publication 和 Server API 行为不变

### Requirement: 工作区已有修改保护

实施过程 SHALL 保留用户在 `Makefile`、`go.mod`、`docs/` 及其他工作区文件中的既有修改，不得回滚、清理或覆盖与本需求无关的内容。

#### Scenario: 需要修改已有文件

- **WHEN** 目标文件已有用户修改
- **THEN** 先理解当前内容并做最小增量修改，不以仓库 HEAD 覆盖工作区

## REMOVED Requirements

无。本改造不移除 Centrifugo 既有协议、Handler、API 或配置能力。
