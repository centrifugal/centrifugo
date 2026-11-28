# Raw WebSocket 旧设备接入 — 实施计划

本文把 `.trae/specs/add-raw-device-websocket/tasks.md` 的 Task 1–6 映射为 M0–M4 五个阶段（Task 6 为整体验收），给出文件级改动、`raw_device` 配置字段、测试矩阵与验收标准。设计依据见 `docs/architecture-analysis.md` 与 `docs/api-verification.md`；本文不包含时间估算。

## 1. 实施原则

1. **默认关闭、零侵入**：`raw_device.enabled=false` 时不安装装饰器、不注册路由、不建指标增量路径之外的任何对象；原生 `/connection/websocket`、Server API、代理、history、presence 行为不变。
2. **不改 centrifuge 库**：只使用其公开接口（`Broker`/`BrokerEventHandler`/`Controller`/`Closer`/`Node`）。
3. **最小 App 改动**：唯一必要的接入缺口是 `Components` 未暴露 `Broker`（`internal/app/extension.go#L49-59`，`Node` 只有未导出的 `getBroker`，`CF/node.go#L1749`）。改动限定在 `internal/app/{extension,engine,app}.go` 与 `main.go`。
4. **字节原样**：设备 payload 不经过 `map[string]interface{}` 解码/重编码；上行用手工拼接 Envelope，下行用 `json.RawMessage` 抽取原始字节（见 §4.6）。
5. **工作区保护**：当前存在用户未提交修改（`M Makefile`、`M go.mod`、未跟踪文件）。禁止 `git checkout`/`git reset`/`git clean`；不执行 `go mod tidy` 等会重写 `go.mod` 的命令，除非先确认用户改动。
6. **不用时间估算**：阶段划分只以交付物与门槛定义。

## 2. 阶段总览

| 阶段 | 对应 Task | 目标 | 主要交付物 | 进入下一阶段的门槛 |
| --- | --- | --- | --- | --- |
| M0 | Task 1 | 事实复核与设计冻结 | `docs/architecture-analysis.md`、`docs/api-verification.md`、`docs/implementation-plan.md` | 所有 API 结论有源码位置；“不可用接口”有替代方案 |
| M1 | Task 2 | Raw WebSocket 最小双向原型 | `internal/rawdevice/` 基础骨架、`raw_device` 配置、`/socket` 路由、Broker 装饰器、认证请求/响应一次性回写 | 模拟消费者可通过 Broker 向设备回写 payload；原生 WS 回归通过 |
| M2 | Task 3 | 认证、状态机与连接管理 | 完整 Session/Manager、device_id 绑定、事件与命令频道、多连接替换、资源清理 | 认证成功/失败/超时/迟到/重复/替换全部有测试；`-race` 通过 |
| M3 | Task 4 | Redis 多节点验证 | 两节点 + Redis 集成测试 | 跨节点上行/下行/替换/关闭重启全部通过，结论写入文档 |
| M4 | Task 5 | 安全、可观测性与加固 | 限流/超时/Origin/大小限制、指标日志、慢消费者策略、竞态与泄漏测试、端到端契约测试 | 安全与限制测试、指标暴露、无 goroutine 泄漏 |
| 验收 | Task 6 | 整体验收与 PHP 联调准备 | 测试记录、配置样例、联调前置条件说明 | `checklist.md` 全部条目可勾选 |

## 3. M0（已完成）：事实复核与设计冻结

### 3.1 已完成

- 逐项复核 `Node`、`Broker`、`RedisBroker`、`MemoryBroker`、`Controller`、App 扩展点、路由、关闭顺序、配置机制、WebSocket 实现与版本。
- 结论：`Node.Subscribe` 不能用于 Raw Handler（只面向已有用户连接，`CF/node.go#L1467`、`CF/hub.go#L174`）；必须使用 Broker 装饰器。
- 冻结决策 1–6 已写入架构文档（见 `docs/architecture-analysis.md` §2.3）。

### 3.2 M0 交付物

| 文件 | 内容 |
| --- | --- |
| `docs/architecture-analysis.md` | 目标/约束/组件图/数据流/状态机/装饰器/并发/替换/关闭/安全/可观测/风险/非目标 |
| `docs/api-verification.md` | 逐项签名与行号、不可用接口、扩展点、路由冲突、关闭顺序、配置、WebSocket、通道约束 |
| `docs/implementation-plan.md` | 本文件 |

### 3.3 M0 复核中发现、需在实现中遵守的事实

1. `Controller` 只有 2 个方法（`RegisterControlEventHandler`、`PublishControl`，`CF/controller.go#L9-18`），`HandleControl` 属于 `ControlEventHandler`。
2. `BrokerEventHandler` 只有 3 个方法（`CF/broker.go#L63-70`），没有 `HandleUnsubscribe`。
3. `Node` 的 Broker 订阅/退订只依据本地 Hub 订阅者数，退订延迟约 1 秒（`CF/node.go#L1395-1425`），因此装饰器引用计数是必需的。
4. 仓库自带可导入的 `internal/websocket`（Gorilla 派生，`internal/uniws` 正在使用），M1 默认使用它以避免改动 `go.mod`。
5. `go.mod` 未 require `github.com/coder/websocket`，仅模块图与 `go.sum` 有 `v1.8.15`。
6. PHP 用原生 Client Protocol 订阅 `$` 开头频道时，存在 private token 与命名空间前置条件（见 §8.5）。

## 4. M1（Task 2）：Raw WebSocket 最小双向原型

### 4.1 范围

实现：

1. `raw_device` 配置段与校验；
2. `/socket` 路由（extensions `MuxExtender`）；
3. Broker 装饰器与引用计数（`Components.Broker` 暴露）；
4. WebSocket 升级、文本帧读取、Binary 拒绝、大小限制；
5. 第一条消息封装 Envelope 发布到 `$device:auth`；
6. 订阅 `$connection:{connection_id}:response`，把收到的 Envelope 的 `payload` 原始字节写回设备；
7. 指标/Session 骨架（不在 M1 做 device_id 绑定与命令频道）。

不实现（留给 M2/M4）：完整状态机、device_id 绑定、`$device:{id}:cmd` 订阅、事件频道、多连接替换、限流、完整指标。

### 4.2 文件级改动清单

新增目录 `internal/rawdevice/`：

| 文件 | 动作 | 责任与关键符号 |
| --- | --- | --- |
| `internal/rawdevice/extension.go` | 新增 | `New() app.Extension`；`Name() string`、`Setup(*app.Components) error`、`ExtendMux(*app.MuxContext) error` |
| `internal/rawdevice/config.go` | 新增 | `type Config`（运行时规范化结构）、`configFromTypes(configtypes.RawDevice) (Config, error)`、频道名生成函数 |
| `internal/rawdevice/handler.go` | 新增 | `type Handler struct`、`ServeHTTP`、Origin 检查、连接/未认证限额、升级 |
| `internal/rawdevice/connection.go` | 新增 | `type connection struct`、`readLoop`、`writeLoop`、读/写/空闲/认证定时器、`closeOnce` |
| `internal/rawdevice/session.go` | 新增 | 会话状态常量、状态迁移、`connection_id` 校验、绑定/清理入口（M1 仅骨架） |
| `internal/rawdevice/manager.go` | 新增 | `byConn`/`byDevice` 映射、`Dispatch`、`Deliver`、`Remove`（M1 只用 `byConn`） |
| `internal/rawdevice/envelope.go` | 新增 | `encodeUpstream`、`decodeEnvelope`、`Envelope` 结构、手工拼接与字节原样测试锚点 |
| `internal/rawdevice/broker.go` | 新增 | `brokerDecorator`、引用计数、`handlerProxy`、可选接口委托 |
| `internal/rawdevice/errors.go` | 新增 | 关闭原因、协议错误、可计数错误类型 |
| `internal/rawdevice/ws.go` | 新增 | `internal/websocket` 的薄适配：升级、读写、Ping/Close 帧 |
| `internal/rawdevice/*_test.go` | 新增 | 单元测试与 `httptest` 级集成测试（见 §9） |

修改既有文件：

| 文件 | 动作 | 具体内容 |
| --- | --- | --- |
| `internal/app/extension.go` | 修改 | `Components` 增加 `Broker centrifuge.Broker`（`#L49-59`） |
| `internal/app/engine.go` | 修改 | `configureEngines` 中保存真实 Broker（供 `Components` 使用），不改创建逻辑 |
| `internal/app/app.go` | 修改 | `setupHandlers` 组装 `Components{... Broker: a.broker}`（`#L532-547`） |
| `internal/configtypes/types.go` | 修改 | 新增 `RawDevice` 结构体（放在 `WebSocket` 附近，沿用 `#L90-107` 的 tag 风格） |
| `internal/config/config.go` | 修改 | `Config` 增加 `RawDevice` 字段（`#L76` 附近）；`DefaultConfig()` 填默认值（`#L447`） |
| `internal/config/validate.go` | 修改 | `validateRawDevice(cfg)` 并在 `Validate()` 中调用 |
| `main.go` | 修改 | `app.Options{Extensions: []app.Extension{rawdevice.New()}}`（`main.go#L23`） |

不动：`internal/app/mux.go` 的原生路由、`internal/client/*`、`internal/api/*`、centrifuge 库。

### 4.3 `raw_device` 配置字段

配置键：顶层 `raw_device`，映射到 `configtypes.RawDevice`。

| 字段 | 类型 | 默认值 | 校验 / 行为 |
| --- | --- | --- | --- |
| `enabled` | bool | `false` | `false`：不安装装饰器、不注册路由 |
| `path` | string | `"/socket"` | 必须以 `/` 开头、不能是 `/`、不含空格/`{`/`}`；与原生路由冲突由 Start 阶段报错 |
| `max_connections` | int | `0` | `0` 表示不限制；生产建议显式设置（feat.md 示例 `100000`） |
| `max_unauthenticated_connections` | int | `0` | `0` 不限制 |
| `max_connections_per_device` | int | `0` | `0` 不额外限制；替换策略始终生效 |
| `max_message_size` | int | `65536` | 必须 `> 0`；入站 read limit + 出站 payload 校验 |
| `write_queue_size` | int | `64` | 必须 `> 0`；满队列关闭连接 |
| `read_timeout` | duration | `120s` | 必须 `> 0`，单次读截止时间 |
| `write_timeout` | duration | `10s` | 必须 `> 0` |
| `idle_timeout` | duration | `300s` | 必须 `> 0`，双向均无业务消息即关闭 |
| `auth_timeout` | duration | `10s` | 必须 `> 0`，`CONNECTED` 起算 |
| `ping_interval` | duration | `25s` | `-1` 表示禁用；否则 `> 0` |
| `pong_timeout` | duration | `8s` | 启用 Ping 时必须 `> 0` 且 `< ping_interval` |
| `auth_channel` | string | `"$device:auth"` | 非空、无空格、不含 `*` |
| `event_channel_prefix` | string | `"$device:"` | 同上 |
| `command_channel_suffix` | string | `":cmd"` | 同上 |
| `connection_response_prefix` | string | `"$connection:"` | 同上 |
| `allowed_origins` | []string | `[]` | 空：只允许无 Origin；`*`：全放行并告警；其余按 `internal/origin` 模式匹配 |
| `connection_rate_limit` | int | `0` | 每秒新建连接数，`0` 不限制 |
| `connection_rate_limit_per_ip` | int | `0` | 单 IP 每秒新建连接数 |
| `message_rate_limit` | int | `0` | 每连接每秒上行消息数，`0` 不限制 |

频道格式（服务端生成，不由设备指定）：

- 认证：`auth_channel`（默认 `$device:auth`）
- 事件：`event_channel_prefix + device_id + ":event"`
- 命令：`event_channel_prefix + device_id + command_channel_suffix`
- 连接响应：`connection_response_prefix + connection_id + ":response"`

`enabled=false` 时 `Setup`/`ExtendMux` 直接返回；`enabled=true` 时上述校验失败会让 `New` 失败并输出明确错误（`Setup` 返回 error，`internal/app/app.go#L532-547` 透传）。

另外在 `Setup` 做两项 fail-fast（不属于 `config.Validate`，因为依赖运行期配置解析结果）：

- `device`/`connection` 命名空间若存在且 `subscription_type` 不是 `stream`（默认），返回错误——否则频道会走 MapBroker 而绕过 Broker 装饰器（`CF/node.go#L1758-1765`、`internal/configtypes/namespace.go#L214-217`）。
- `allowed_origins` 用 `internal/origin.NewPatternChecker` 预校验，非法模式启动即报错（`internal/app/origin.go#L17-51`）。

### 4.4 装配与调用链

```text
New 第 6 阶段: engine 创建真实 Broker -> node.SetBroker(broker)（不改）
New 第 7 阶段: rawdevice.Setup(c)
   cfg == disabled -> return nil
   mgr := NewManager(...)
   dec := NewBrokerDecorator(c.Broker, mgr)
   c.Node.SetBroker(dec)                 // Node.Run 尚未调用
   c.Lifecycle().Go("rawdevice", shutdownAll)   // quiesce 时取消
   c.Lifecycle().OnStop("rawdevice", finalCleanup)
Start: ExtendMux -> m.AddRoute(Route{Name:"raw_device", Port:PortExternal, Pattern:cfg.Path, Chain:ChainNone, Handler:h})
Start: node.Run -> dec.RegisterBrokerEventHandler(node) -> underlying.RegisterBrokerEventHandler(proxy)
Start: serve -> 接受 /socket
```

### 4.5 关键实现约定

- 装饰器 `Subscribe/Unsubscribe`：频道引用计数，0→1 才调用底层；1→0 才调用底层退订。`Subscribe` 失败回滚计数。
- `handlerProxy.HandlePublication`：先 `mgr.Dispatch`，再 `node.HandlePublication`；`HandleJoin/HandleLeave` 直接转发。
- `handlerProxy` 不实现额外方法，避免改变底层对 handler 的类型断言。
- 装饰器实现 `Closer`/`Controller`/`ReliableDelivery`：仅当底层支持时委托；底层不支持 `Controller` 时控制方法返回 nil（memory 单节点安全空操作）。
- `connection_id`：`uuid.NewRandom()`（`github.com/google/uuid`），错误则拒绝连接并计数。
- 设备首条消息：不解析 action，直接作为认证请求 payload 发布。
- M1 收到 response 后只校验 `connection_id`，提取 `payload` 原始字节写回；不绑定 device_id。

### 4.6 Envelope 字节原样规则（必须遵守）

- **上行禁止** `json.Marshal(struct{ Payload json.RawMessage })`：`encoding/json` 会对 `RawMessage` 输出做 compact 与 HTML 转义，改变 payload 字节。
- 上行采用手工拼接：`{"connection_id":"<escaped>","device_id":"<escaped>",... "payload":` + 原始 payload 字节 + `}`；字符串字段用 `json.Marshal(string)` 转义。
- 下行使用 `json.Unmarshal` 到含 `Payload json.RawMessage` 的结构，`RawMessage` 保留值内原始字节（含空白），再原样写出。
- 单测必须覆盖：多余空格、转义字符（`\"`、`\\`、`\n`、`\uXXXX`）、数字原样（`1e3`、`1.0`、大整数）、HTML 字符（`<`、`>`、`&`）、中文与 emoji。

### 4.7 M1 验收

- 模拟消费者通过 Broker 发布到 `$connection:{id}:response`，设备收到完全一致的 payload 字节。
- 设备首条消息可通过 Broker 在 `$device:auth` 上被观察到（测试用订阅端或 history）。
- 原生 `/connection/websocket` 连接、订阅、发布回归通过。
- `raw_device.enabled=false` 时 `/socket` 返回 404，且 `Components.Broker` 与原 Broker 行为一致。
- Binary Frame、超大消息有确定关闭行为。

## 5. M2（Task 3）：认证、状态机与连接管理

### 5.1 状态机实现

严格实现 `CONNECTED → AUTHENTICATING → AUTHENTICATED / REJECTED / CLOSED`（见 `docs/architecture-analysis.md` §7）：

- 首条消息触发 `AUTHENTICATING` 并发布 `$device:auth`。
- 认证期间后续消息丢弃并计数。
- 响应 Envelope：`{"connection_id","success","device_id","message_type","payload"}`。
- `success=true`：绑定 `device_id`，订阅命令频道；订阅失败视为认证失败并关闭。
- `success=false`：写回 payload 后关闭，不建立任何业务订阅。
- `connection_id` 不匹配/重复/迟到：丢弃并计数，不改变状态。
- 认证成功后才允许上行 `$device:{device_id}:event`。

### 5.2 多连接替换

- `Manager.byDevice[device_id]` 只保存活跃会话。
- 认证成功时切换映射，再在锁外关闭旧会话；旧会话退出时仅在 `byDevice[d] == old` 时删除映射。
- 命令只投递到 `byDevice[d]` 指向的会话，并校验 `connection_id`。

### 5.3 文件级改动

| 文件 | 动作 | 具体内容 |
| --- | --- | --- |
| `internal/rawdevice/session.go` | 修改 | 完整状态机、`bindDevice`、`reject`、`close(reason)` |
| `internal/rawdevice/manager.go` | 修改 | `byDevice`、`replace`、`DeliverCommand`、`DeliverResponse` |
| `internal/rawdevice/auth.go` | 新增 | 认证响应解析、超时处理、失败计数 |
| `internal/rawdevice/publish.go` | 新增 | `Node.Publish` 封装、频道名生成、发布错误分类 |
| `internal/rawdevice/connection.go` | 修改 | 认证定时器、事件上行、关闭时退订 |
| `internal/rawdevice/config.go` | 修改 | 校验 device_id 合法性（非空、长度上限、允许字符） |
| `internal/rawdevice/*_test.go` | 修改/新增 | 状态机、替换、迟到响应、清理测试 |

`device_id` 合法性（服务端校验，防止频道名注入）：非空、长度 ≤ 128、不含 `:`、不含 `$`、不含空白；不合法视为认证失败。

### 5.4 M2 验收

- 认证成功、失败、超时、迟到、重复、`connection_id` 错配全部有单元测试。
- 同一 device_id 新连接替换旧连接；旧连接的迟到响应不会影响新会话。
- 认证失败/超时后无业务订阅残留（装饰器引用计数归零）。
- `go test -race ./internal/rawdevice/...` 通过。
- 连接关闭后定时器停止、goroutine 退出、队列释放。

## 6. M3（Task 4）：Redis 多节点

### 6.1 测试环境

复用仓库现有集成测试模式：

- `internal/app` 已有 `//go:build integration` 的 App 级测试与 helper：`newTestApp`（支持传入扩展，`internal/app/app_test.go#L42`）、`httpAddr`（`#L361`）、`testHTTPClient`/`apiPublish`（`internal/app/leak_test.go#L70`、`#L78`）、`integrationRedis = "localhost:6379"`（`internal/app/leak_integration_test.go#L35`）。
- 新增测试放在外部测试包（如 `package app_test`），避免 `app` 包测试与 `internal/rawdevice`（import `app`）形成导入环。
- 两个 App 实例共享同一 Redis（相同 key prefix）模拟两节点；`engine: {"type":"redis","redis":{"address":["redis://localhost:6379"]}}`（配置结构见 `internal/configtypes/engine.go#L3-8`）。
- 本机无 Redis 时该组测试显式 skip 并在测试记录中注明，不得伪造通过。

### 6.2 场景矩阵

| 场景 | 断言 |
| --- | --- |
| 设备在节点 A，PHP 发布命令（Server API 在节点 B） | 仅节点 A 的设备收到一次；节点 B 无重复投递 |
| 设备在节点 A 上行事件，消费者在节点 B 订阅 | 节点 B 收到 Envelope；payload 字节一致 |
| 同一 device 先后连 A、B | 旧连接在 A 收到替换关闭；命令只到 B |
| 认证响应在节点 B 发布 | 节点 A 的设备收到并完成认证 |
| 单节点断开/重连 | 引用计数正确，无订阅泄漏 |
| 关闭顺序 | 两节点依次 Shutdown，无 panic、无关闭后回调、无 goroutine 泄漏 |
| 两节点不同时运行（滚动重启） | 设备重连后仍可认证与收发 |

### 6.3 结论记录

测试结束后在 PR 说明中记录：Redis 版本、节点配置、观察到的 at-most-once 行为、是否有消息丢失（符合预期）。

## 7. M4（Task 5）：安全、可观测性与加固

### 7.1 限制与超时落地

| 能力 | 行为 |
| --- | --- |
| 总连接数 / 未认证连接数 | 超限拒绝升级并计数 |
| 单设备连接 | 超出 `max_connections_per_device` 时拒绝或按替换策略处理（替换始终优先） |
| 建连速率（全局/单 IP） | 内置有界令牌桶（无后台 goroutine，单 IP 表最多 16384 项并惰性清理），升级前检查，超限返回 HTTP 429 并计 `raw_device_dropped_total{reason}`；单 IP 地址默认取 `RemoteAddr`，`trust_forwarded_for=true` 时取 `X-Forwarded-For` 首个地址 |
| 消息速率 | 每连接有界令牌桶，未认证/认证中与已认证上行共用，超限以关闭码 1008（policy violation）关闭连接并计 dropped |
| 消息大小 | 入站 `SetReadLimit`，出站校验 |
| 读写/空闲/认证超时 | 到期关闭并计数 |
| Ping/Pong | writer 定时 Ping，pong 刷新读截止；`pong_timeout` 内无 pong 关闭 |
| Origin | `allowed_origins` + `internal/origin.NewPatternChecker`（`internal/app/origin.go#L17-51`） |
| Binary | 立即关闭，不解析 |

### 7.2 指标与日志

- 在 `internal/metrics` 新增 Raw 设备指标（列表见 `docs/architecture-analysis.md` §12），并在 `metrics.Init` 中注册到 App 的 registry（`internal/app/app.go#L408`）。
- 日志使用 `zerolog` 结构化字段：`connection_id`、`device_id`、`remote_addr`、`state`、`close_reason`、`channel`、`error`；不打印 payload、token、密码。
- 认证失败/非法响应日志需限速，避免刷屏。

### 7.3 竞态与泄漏

- `go test -race ./internal/rawdevice/... ./internal/app/...`
- 连接关闭后 `goleak`（仓库已使用 `go.uber.org/goleak`，`internal/app/leak_integration_test.go#L28`）验证无残留 goroutine。
- 压测仅验证“有界”：队列、连接数、goroutine 数不随流量无界增长；不给出虚构吞吐数字。

### 7.4 M4 验收

- 未认证访问、伪造 device_id、跨频道注入、响应串线、超大/高频/非法消息全部被拒绝且有测试。
- 指标可在 `/metrics` 观察；日志字段满足排障且无敏感信息。
- 慢消费者、写超时、写失败行为确定，无无界堆积。

### 7.5 M4 最终配置字段与默认值

以下为 `raw_device` 最终字段（`internal/configtypes/types.go`），M4 新增项默认均不改变旧设备行为；`0`/`false` 表示关闭对应限制。

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `enabled` | `false` | 启用 Raw Device 端点 |
| `path` | `/socket` | 端点路径 |
| `max_connections` | `0` | 节点级并发连接上限，0 不限 |
| `max_unauthenticated_connections` | `0` | 未认证并发连接上限，0 不限 |
| `max_connections_per_device` | `0` | 单设备并发连接上限，0 不限（替换始终优先） |
| `max_message_size` | `65536` | 单条消息字节上限 |
| `write_queue_size` | `64` | 每连接有界写队列长度 |
| `read_timeout` | `120s` | 单次读截止 |
| `write_timeout` | `10s` | 单次写截止 |
| `idle_timeout` | `300s` | 无业务收发空闲关闭 |
| `auth_timeout` | `10s` | 认证交换超时 |
| `ping_interval` | `0` | 服务端 Ping 间隔，0 关闭（默认） |
| `pong_timeout` | `10s` | Ping 后等待 Pong 的时间，仅 `ping_interval > 0` 时生效 |
| `max_upstream_messages_per_second` | `0` | 单连接上行消息速率，0 不限 |
| `max_upstream_message_burst` | `0` | 单连接令牌桶突发；速率为正且此项为 0 时自动取 1 |
| `max_connections_per_second` | `0` | 节点级新建连接速率，0 不限 |
| `max_connections_per_ip_per_second` | `0` | 单 IP 新建连接速率，0 不限 |
| `trust_forwarded_for` | `false` | 是否信任 `X-Forwarded-For` 首个地址作为客户端 IP |
| `auth_channel` | `$device:auth` | 认证请求频道 |
| `event_channel_prefix` | `$device:` | 设备事件/命令频道前缀 |
| `command_channel_suffix` | `:cmd` | 命令频道后缀 |
| `connection_response_prefix` | `$connection:` | 认证响应频道前缀 |
| `allowed_origins` | 空 | 允许的 Origin；空仅允许无 Origin 请求，`*` 允许全部 |

校验规则：超时/大小类字段保持原有限制；`ping_interval`、`pong_timeout`、各速率/突发字段必须非负；`ping_interval > 0` 时 `pong_timeout` 必须大于 0。

## 8. Task 6：整体验收与 PHP 联调准备

### 8.1 端到端契约测试

测试内模拟两端：

1. **模拟设备**：`internal/websocket.Dialer` 连接 `/socket`，发送认证请求、事件，接收下行帧。
2. **模拟 PHP**：
   - 发布侧：调用 Server API `publish`（等价 phpcent），覆盖认证响应与命令；
   - 订阅侧：M4 提供 test-only 的最小原生协议客户端（`connect` + `subscribe`，使用 `internal/websocket` 与 `internal/jwt` 签发的订阅 token），断言实时 push；若该 helper 未落地，则以 Server API `history` 断言上行内容，并在测试记录中注明“PHP 实时订阅未在仓库内验证”。

断言：认证请求进入 `$device:auth`；成功响应绑定 device_id；事件进入 `$device:{id}:event`；命令从 `$device:{id}:cmd` 到达设备；payload 字节一致；Envelope 从不下发给设备。

### 8.2 回归范围

- 原生 `/connection/websocket` 建连、订阅、发布、unsubscribe。
- Server API `publish`/`broadcast`/`subscribe`/`unsubscribe`/`history`。
- 代理（如启用）与 presence。
- `raw_device.enabled=false` 与 `true` 两种配置下的 App 启动/关闭。

### 8.3 交付说明

最终 PR/说明必须包含：实现内容、修改文件、核心设计、测试结果（含 `-race`/集成测试命令与输出摘要）、已知问题、未完成事项、生产联调建议。

### 8.4 `checklist.md` 映射

| Checklist 主题 | 覆盖阶段/测试 |
| --- | --- |
| M0 事实与不虚构接口 | M0 文档 |
| 不误用 `Node.Subscribe` | M0 §4 + M1 装饰器测试 |
| Envelope/Payload/首条认证/多连接/Binary 冻结 | M1/M2 |
| 默认关闭、非法配置/路由冲突 | M1 配置测试 + `internal/app/mux.go#L383` |
| 独立于原生 Handler、协议不变 | M1 回归 |
| 未启用时行为不变 | M1/M4 回归 |
| payload 字节原样 | M1 envelope 单测 + M4 契约测试 |
| Envelope 不下发设备、非法 Envelope/MessageType | M2 |
| 安全 `connection_id`、不信任自报 device_id | M2 |
| 认证后绑定与订阅 | M2 |
| 多连接不串线、失败/超时/重复/迟到 | M2 |
| 认证失败/超时清理 | M2 |
| 事件/命令频道 | M2 |
| 多连接投递一致 | M2/M3 |
| 并发安全、无并发写、竞态通过 | M2/M4 |
| 有界队列、慢消费者、超时/大小/限流 | M4 |
| 断开/重连/关闭按 `connection_id` 清理 | M2/M3 |
| 连接/认证/大小/超时/Ping/Origin/限流配置与测试 | M1/M4 |
| 两节点 + Redis 全场景 | M3 |
| at most once 风险声明 | 文档 + 测试记录 |
| 指标接入 | M4 |
| 结构化日志无敏感信息 | M4 |
| 优雅关闭顺序 | M2/M3/M4 |
| 单元测试覆盖关键逻辑 | M1–M4 |
| 模拟 PHP 端到端 | Task 6 |
| 安全测试 | M4 |
| 压测/资源检查（不虚构数字） | M4 |
| 格式化/测试/竞态/回归 | 全部阶段收尾 |
| 保留用户工作区修改 | 全程 |
| 最终说明 | Task 6 |

### 8.5 PHP 侧联调前置条件（必须提前告知）

`$device:auth`、`$device:{id}:event` 默认是 private 频道（前缀 `$`，`internal/configtypes/types.go#L548-550`），且按 `:` 归属命名空间（`internal/config/container.go#L101-110`）。PHP 使用原生 Client Protocol 订阅时需要：

1. `channel.namespaces` 配置 `device`、`connection`，并设置 `allow_subscribe_for_client: true`（或 `allow_subscribe_for_anonymous: true`）；
2. 为每个频道签发订阅 token（默认 private 前缀要求 token，`internal/client/handler.go#L840-852`、`#L849-872`）；
3. 或改用 Server API `subscribe` 做服务端订阅。

这些配置与 token 逻辑在 PHP/运维侧，需在 M5 联调前完成；Raw 侧不受影响。

## 9. 测试矩阵

| 类别 | 用例 | 覆盖阶段 | 关键断言 |
| --- | --- | --- | --- |
| 配置单元 | 默认值、关闭时零副作用、非法 path/超时/大小/频道 | M1 | `New` 返回明确错误；关闭时无路由 |
| Envelope 单元 | 上行字节原样（空白/转义/数字/HTML/Unicode） | M1 | 拼接结果中 payload 子串与输入完全一致 |
| Envelope 单元 | 下行抽取字节原样 | M1 | `RawMessage` 与发布字节一致 |
| WebSocket 集成 | 升级、文本收发、Binary 拒绝、超大消息 | M1 | 关闭码/原因与计数 |
| WebSocket 集成 | Origin 允许/拒绝/`*` | M4 | 仅配置的模式通过 |
| 协议集成 | 首条消息 → `$device:auth`；认证成功/失败/超时 | M2 | 状态与频道内容 |
| 协议集成 | 认证期间消息丢弃、迟到/重复/错配响应 | M2 | 状态不变 + 计数 |
| 协议集成 | 事件 `$device:{id}:event`、命令 `$device:{id}:cmd` | M2 | 路由与 payload |
| 会话单元 | 状态机迁移、替换、旧会话不删新映射 | M2 | 无串线 |
| 并发 | `-race` 全包、并发认证/替换/关闭 | M2/M4 | 无 data race |
| 资源 | 关闭后 goroutine/timer/queue 清理 | M2/M4 | goleak 通过 |
| 限流 | 总连接/未认证/单设备/建连速率/消息速率 | M4 | 拒绝与计数 |
| 慢消费者 | 队列满、写超时、写失败 | M4 | 关闭且无堆积 |
| 多节点 | 跨节点上行/下行/替换/重启 | M3 | 单次投递、无串线 |
| 原生回归 | `/connection/websocket`、Server API、presence/history | M1/M3/M4 | 行为不变 |
| 端到端 | 模拟设备 + 模拟 PHP | Task 6 | 全链路契约 |

## 10. 验收标准（可勾选）

**M0**

- [ ] 三份文档存在且章节完整；每个 API 结论有路径#行号。
- [ ] 明确列出不存在/不可用接口及替代方案。
- [ ] 冻结决策 1–6 原样落入文档。

**M1**

- [ ] `raw_device.enabled=false` 时 `/socket` 不可用，原生功能无变化。
- [ ] 开启后 `/socket` 可升级；首条文本消息发布到 `$device:auth`。
- [ ] 通过 Broker 发布到 `$connection:{id}:response` 的 payload 原样写回设备。
- [ ] Binary、超大消息、非法 Envelope 有确定处理。
- [ ] 路由冲突或非法配置导致启动失败并有明确错误。

**M2**

- [ ] 认证成功绑定 device_id 并订阅命令频道；失败/超时无业务订阅。
- [ ] 认证期间消息丢弃；迟到/重复/错配响应不改变状态。
- [ ] 新连接替换旧连接，命令只到活跃连接。
- [ ] 事件/命令频道正确；Envelope 不下发设备。
- [ ] `-race` 通过；关闭后无资源泄漏。

**M3**

- [ ] 两节点 + Redis 的上行、下行、替换、关闭重启全部通过。
- [ ] 未观察到跨节点重复投递；单次投递符合 at-most-once。

**M4**

- [ ] 限制、超时、Origin、大小、Ping/Pong 全部生效并有测试。
- [ ] 指标暴露、日志无敏感信息。
- [ ] goleak 与 `-race` 通过；慢消费者行为确定。

**Task 6**

- [ ] 端到端契约测试通过（实时订阅或 history 断言，并注明边界）。
- [ ] 原生回归通过；`go test ./...`、`-race`、集成测试结果记录在案。
- [ ] 用户工作区修改未被回滚或覆盖。
- [ ] 最终说明包含清单要求的内容。

## 11. 风险与待决事项

| 事项 | 现状 | 计划 |
| --- | --- | --- |
| WebSocket 库 | 默认 `internal/websocket`（零依赖变更）；`coder/websocket` 可作备选 | M1 实现时以 handler/writer 单点适配，若需切换只改该处；切换需在 `go.mod` 增加 direct require |
| `go.mod` 用户修改 | `git status` 标记 M，但无行级 diff | 不执行自动重写；如需新增依赖，先人工确认 |
| PHP private/namespace/token | 仓库外前置条件 | M4 输出配置样例与说明，M5 联调前完成 |
| Memory 模式下装饰器成为 controller | `CF/node.go#L302-320` | 控制方法返回 nil 空操作，M1 加单节点启动测试 |
| at-most-once / 断线丢失 | Broker 语义 | 文档明确；业务侧重试与幂等，不承诺队列 |
| 配置不热加载 | 仅有限热加载 | 文档说明需重启；不在本期实现动态开关 |
| 慢消费者策略 | 队列满即关闭 | M4 测试固定行为；若业务要求“丢弃最旧”，需变更冻结决策 |

## 12. 交付物清单

| 交付物 | 位置 |
| --- | --- |
| 架构分析 | `docs/architecture-analysis.md` |
| API 复核 | `docs/api-verification.md` |
| 实施计划 | `docs/implementation-plan.md`（本文件） |
| Raw 设备实现 | `internal/rawdevice/`（M1–M4） |
| 配置 | `internal/configtypes/types.go`、`internal/config/config.go`、`internal/config/validate.go` |
| 接入 | `internal/app/extension.go`、`internal/app/engine.go`、`internal/app/app.go`、`main.go` |
| 指标 | `internal/metrics/metrics.go`（M4） |
| 测试 | `internal/rawdevice/*_test.go`、`internal/app` 集成测试（M1–M4、Task 6） |
