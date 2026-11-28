# Raw WebSocket 旧设备接入 — 架构分析（M0）

本文是 `add-raw-device-websocket` 项目 M0 阶段的架构分析文档。所有结论均来自对当前工作区源码的实际阅读，引用格式为 `路径#L行号`；`CF/` 表示模块缓存中的 `github.com/centrifugal/centrifuge@v0.40.2-0.20261123055802-0001f9181854`。

配套文档：

- `docs/api-verification.md`：逐项 API 复核与“不可用接口”结论
- `docs/implementation-plan.md`：M0–M4 分阶段实施计划
- 需求：`docs/feat.md`；规格与任务：`.trae/specs/add-raw-device-websocket/spec.md`、`tasks.md`

## 1. 基线与环境

| 项 | 值 | 依据 |
| --- | --- | --- |
| 代码基线 | `87cfd6f4`，`git describe` = `v6.10.3-13-g87cfd6f4` | `git log -1` / `git describe --tags --always` |
| Go 声明版本 | `go 1.27.0` | `go.mod#L3` |
| 本地 Go | `go1.27.3` | `go version` |
| centrifuge | `v0.40.2-0.20261123055802-0001f9181854` | `go.mod#L18` |
| Redis 客户端 | `github.com/redis/rueidis v1.0.80` | `go.mod#L39` |
| UUID | `github.com/google/uuid v1.6.0`（直接依赖） | `go.mod#L23` |
| 工作区 | `M Makefile`、`M go.mod`（`git diff --numstat` 无行变化，按用户修改保护）、未跟踪 `docs/`、`.trae/`、`centrifugo.exe`、`index.html`、`Makefile copy` | `git status --porcelain` |

`internal/` 下未发现用户未提交修改，因此实现改动集中在 `internal/rawdevice/` 与少量接入点，不会回滚已有工作区改动。

## 2. 目标与约束

### 2.1 目标

1. 旧无人售货设备不改固件，继续使用原始 WebSocket + 文本 JSON；新入口 `/socket` 默认关闭，由 `raw_device.enabled` 开启。
2. Raw 设备连接完全绕开 Centrifugo Client Protocol（不进入 `centrifuge.Client`、不产生 presence/history 语义）。
3. 认证与业务编排由 PHP EasySwoole 经 Centrifugo 频道协调；React 后台继续使用原生 `/connection/websocket`。
4. 不破坏原生功能：未开启 `raw_device` 时行为零变化；开启后原生协议、代理、history、presence 等不受影响。
5. 设备 payload 字节不被重组或改写（上行封装、下行抽取均保持原始字节）。

### 2.2 硬性约束（源码事实）

| 约束 | 源码依据 | 对设计的影响 |
| --- | --- | --- |
| `Node` 没有“任意 Publication 回调”注册 API；`Node.Subscribe` 只面向已有用户连接，内部走 `hub.subscribe`，不对任意频道注册回调 | `CF/node.go#L1467`、`CF/hub.go#L174`（遍历该 user 的 client 调 `Subscribe`） | 必须通过 `Broker` 层拦截 Publication，不能用 Node 公共 API 直接订阅 |
| `Node.HandlePublication` 是 Broker → Node 的入口，不是订阅注册 | `CF/node.go#L2202` | 装饰器只需把 Publication 转发给它 |
| `Node.Publish` 注释明确“所有节点都收到”“普通 Publication 至多一次（at most once）” | `CF/node.go#L967-986` | 不接受强投递/重放语义，断线丢失需在上层容忍 |
| Broker 接口注释同样声明 at most once | `CF/broker.go#L186-189` | 频道消息不保证可靠，不能当作命令队列 |
| `Node.getBroker(ch)` 优先返回 `Config.GetBroker` 的返回值，否则返回 `n.broker` | `CF/node.go#L1749-1756` | Centrifugo App 未设置 `GetBroker`（全局检索无匹配），因此所有频道都经过 `n.broker`，装饰器可覆盖 |
| 原生 WebSocket 路由独立注册，路径可配置（默认 `/connection/websocket`） | `internal/app/mux.go#L186-197` | `/socket` 为独立 exact pattern，不冲突 |
| 扩展点时机：`Setupper` 在 `New` 第 7 阶段调用，`MuxExtender` 在 `Start` 中、`node.Run` 之前调用 | `internal/app/app.go#L217`、`#L444`、`#L532-547`；`internal/app/lifecycle.go#L259-299` | 可在 `Setup` 安装 Broker 装饰器，在 `ExtendMux` 注册路由，均早于 `node.Run` 与对外服务 |
| 关闭顺序：quiesce → 停接新连接 → 停消费者 → 停 producers → `node.Shutdown` → 停服务器 → 停 services → `OnStop` 逆序 | `internal/app/lifecycle.go#L426-526` | 设备连接必须在 producers 阶段关闭，`OnStop` 只做兜底清理 |
| `Lifecycle.Go` 的 producer context 在 quiesce 时取消 | `internal/app/lifecycle.go#L111-133`、`#L178-183` | 用其作为“关闭所有 Raw 连接”的触发点 |
| `Node.Shutdown` 会在 `n.broker` 实现 `Closer` 时关闭它 | `CF/node.go#L430-446` | 装饰器实现 `Closer` 时必须透明委托，且幂等 |
| 配置为嵌套结构体 + `mapstructure/yaml/envconfig/toml` + `default`/`doc` tag | `internal/configtypes/types.go#L90-107`；`internal/config/config.go#L75-76`、`#L447` | 新增 `raw_device` 段与原风格一致 |
| 工作区有用户未提交修改 | `git status --porcelain` | 实现时不得 `git checkout`/`reset`，谨慎执行 `go mod tidy` |

### 2.3 冻结决策

以下决策已冻结，本文与实现计划完全遵循：

1. **订阅接入**：暴露 `Broker` + `Broker` 装饰器（`Components` 增加 `Broker` 字段；装饰器按频道引用计数 `Subscribe`/`Unsubscribe`，拦截 `BrokerEventHandler` 的 `Publication`，先分发给本地 Raw 设备，再转发给 Node；委托 `Controller`/`Closer`/`reliableDeliverer`）。
2. **认证响应 Envelope**：`{"connection_id","success","device_id","message_type","payload"}`，`payload` 为设备原始响应字节（`json.RawMessage`，文本 JSON）；成功绑定 `device_id` 并写回 `payload`；失败 `success=false` 不绑定、写回 `payload` 后关闭；`connection_id` 不匹配/重复/迟到丢弃并计数。
3. **仅文本 JSON**：Binary Frame 拒绝并关闭；结构预留 `message_type`。
4. **多连接**：新连接替换旧连接，按 `connection_id` 校验，命令仅投递活跃连接。
5. **认证规则**：首条消息即认证请求发布 `$device:auth`，不解析 action；认证期间后续消息丢弃并计数；认证后才允许上行到 `$device:{device_id}:event`。
6. **PHP 侧**：用原生 Client Protocol 实时订阅 `$device:auth` 和事件频道，`phpcent` 仅用于发布命令；M1–M4 不上报上下线状态。

## 3. 总体组件图

```text
┌──────────────┐   /socket    ┌──────────────────────┐
│ 旧设备        │ ───────────▶ │ rawdevice.Handler     │
│ (原始 WS/JSON)│ ◀─────────── │  Manager/Session      │
└──────────────┘  下行写回     └──────────┬───────────┘
                                          │ Node.Publish
                                          ▼
┌────────────────────────────────────────────────────────────────────┐
│ Node (CF/node.go)                                                  │
│   n.broker     = brokerDecorator                                   │
│   n.controller = 原 Controller（Redis 在 engine 阶段已设置）       │
└───────────────┬───────────────────────────────────┬────────────────┘
                │ Publish/Subscribe/Unsubscribe     │ HandlePublication
                ▼                                   │
┌───────────────────────────────────┐               │
│ brokerDecorator                   │               │
│  - 频道引用计数                   │               │
│  - BrokerEventHandler 代理        │               │
│  - Controller/Closer 委托         │               │
└───────────────┬───────────────────┘               │
                │ 委托                              │
                ▼                                   │
┌───────────────────────────────────┐               │
│ 真实 Broker (Memory/Redis/Nats…)  │               │
└───────────────┬───────────────────┘               │
                │ Broker 回调（代理 handler）       │
                ▼                                   │
      ① 先分发 rawdevice.Manager ───────────────────┘
                │                                   │
                │ ② 再转发                          │
                └───────────────────────────────────┘

┌────────────────────────────────────────────────────────────────────┐
│ PHP EasySwoole：原生 Client Protocol 实时订阅 + phpcent 发布命令    │
│ 订阅/发布都经由上面的真实 Broker，与原生客户端同一通道语义          │
└────────────────────────────────────────────────────────────────────┘
```

关键点：

- Raw 设备不进入 `centrifuge.Client`，只经过 `rawdevice.Handler` 与 `Node.Publish`。
- 装饰器位于 Node 与真实 Broker 之间；Publication 回调先分发 Raw（①），再转发 Node（②），原生订阅者行为不变。
- PHP 既发布命令也订阅上行频道，都通过真实 Broker，不需要知道设备连接在哪个节点。

## 4. 启动装配时序

`New()`（`internal/app/app.go#L217`）阶段顺序：

1. 配置与日志（`#L291`）→ 2. 容器；3. 校验 `cfg.Validate()`（`#L390`）；4. 代理；5. `centrifuge.New`（`#L444`）；6. `setupEngines` 创建真实 Broker 并 `node.SetBroker(broker)`（`internal/app/engine.go#L167`）；7. `setupHandlers` 组装 `Components` 并调用 `Setupper`（`internal/app/app.go#L477`、`#L532-547`）；8. services。

`Start()`（`internal/app/lifecycle.go#L259`）：

1. `ExtendMux`（`#L269`）→ 2. 构建 HTTP server → 3. `node.Run`（`#L299`）→ 4. 开始 serve。

因此 `rawdevice` 的装配策略是：

- `Setup`（第 7 阶段）：读取 `raw_device` 配置；若关闭则直接返回，零副作用。开启时构造 Manager，并用 `Components.Broker`（M1 新增字段）包一层装饰器，调用 `Node.SetBroker(decorator)`；在 `Lifecycle.Go` 注册关闭协程，在 `Lifecycle.OnStop` 注册兜底清理。
- `ExtendMux`（Start 阶段，早于 `node.Run` 与 serve）：`m.AddRoute` 注册 `/socket`；此时外部连接尚未被接受，装饰器与路由已就位。

`Node.Run` 会执行 `broker.RegisterBrokerEventHandler(n)`（`CF/node.go#L353`），此时 `broker` 是装饰器，于是装饰器把“代理 handler”注册给真实 Broker，同时保存 Node handler 用于后续转发。这一步天然完成了顺序保证，无需额外同步。

## 5. 数据流

### 5.1 上行（设备 → PHP）

认证请求（连接建立后的第一条消息）：

```text
设备 --WS text--> Handler
  -> 状态 CONNECTED -> AUTHENTICATING
  -> 构造上行 Envelope:
     {"connection_id":"<uuid>","message_type":<n>,"payload":<设备原始 payload 字节>}
     （认证请求不带 device_id；device_id 由设备身份在认证成功后才确定）
  -> Node.Publish("$device:auth", envelopeBytes)
  -> 装饰器 Publish 委托 -> 真实 Broker
     - Memory: broker.Publish 直接调用已注册 handler（装饰器代理）-> Node.HandlePublication
     - Redis : 脚本内 PUBLISH -> 本节点 PUB/SUB 回环 -> 装饰器代理 -> Node.HandlePublication
  -> PHP（原生 Client Protocol）收到频道消息
```

业务事件（已认证）：

```text
设备 --WS text--> Handler
  -> 状态 AUTHENTICATED
  -> 上行 Envelope 增加 device_id（来自会话，不信任设备自报）
  -> Node.Publish("$device:{device_id}:event", envelopeBytes)
```

`Node.Publish` 的 `PublishResult` 只表示“已交给 Broker”，不表示 PHP 已处理；Broker 注释为 at most once（`CF/broker.go#L186-189`）。

### 5.2 下行（PHP → 设备）

```text
PHP (phpcent) --publish--> 真实 Broker
  -> 装饰器代理 HandlePublication(channel, pub, ...)
  -> 若 channel 属于 Raw 订阅（$device:{id}:cmd 或 $connection:{id}:response）
        manager 定位活跃 Session，按 connection_id 校验后非阻塞入队
  -> writer goroutine 从队列取出，解出 payload 原始字节，写回设备
  -> 继续调用 Node.HandlePublication（原生订阅者照常收到）
```

认证响应也走同一路径：PHP 发布到 `$connection:{connection_id}:response`，装饰器分发到对应连接。

**分发顺序是“先 Raw 后 Node”**：Raw 设备与原生订阅者在同一频道上互不依赖；先 Raw 可保证即使 Node 侧处理耗时较长也不推迟设备收包。

### 5.3 多节点与 Redis 回环

- Redis 模式下所有节点按频道 `SUBSCRIBE`/`SSUBSCRIBE`（`CF/broker_redis.go#L1140-1192`）；发布通过 Redis 脚本执行 `PUBLISH`，没有本地直接投递（`CF/broker_redis.go#L884-960` 起）。
- 因此每个订阅了该频道的节点都会在代理 handler 中收到 Publication；只有持有对应 Session 的节点能投递，其余节点分发为空操作，然后继续转发 Node。
- 设备命令只投递到本节点的活跃连接；跨节点时 PHP 发布一次即可，无需知道设备在哪个节点。
- M3 实测（Redis 6.2.17，`internal/rawdevice/redis_integration_test.go`）：两个节点使用各自的 RedisBroker 连接同一 Redis 与相同 prefix 时，认证上行、认证响应/命令下行与事件上行均按上述路径跨节点工作。但“同设备替换”只在单个 Manager 内生效：同一设备在 A、B 各有一条连接时，一次命令 PUBLISH 会被两个节点分别投递，设备收到重复命令；当前不做跨节点全局替换或去重。

## 6. Broker 装饰器

### 6.1 为什么必须是装饰器

1. Node 没有“注册任意频道回调”的 API（`CF/node.go#L1467` 的 `Subscribe` 只对已有 `centrifuge.Client` 生效，`CF/hub.go#L418` 起）。
2. Node 在本地无订阅者时会延迟约 1 秒取消 Broker 订阅（`CF/node.go#L1395-1425` 的 `unsubscribeFromBrokerWhenEmpty`，判断依据只有本地 Hub 订阅者数），Raw 设备的独立订阅可能被 Node 的退订连带移除；必须引用计数。
3. Broker 是唯一能同时看到“协议层 Publication”和“订阅生命周期”的公共接口。

### 6.2 接口与转发矩阵

Broker 接口定义见 `CF/broker.go#L174-219`；事件接口只有 3 个方法，见 `CF/broker.go#L63-70`。

| 接口/方法 | 装饰器行为 |
| --- | --- |
| `RegisterBrokerEventHandler(h)` | 保存 `h`（Node），向真实 Broker 注册 `handlerProxy`；失败原样返回 |
| `Subscribe(channels...)` | 逐频道 `refs++`；从 0→1 的频道批量委托 `underlying.Subscribe`；失败回滚计数 |
| `Unsubscribe(channels...)` | 逐频道 `refs--`；1→0 的频道委托 `underlying.Unsubscribe`；计数不出现负数（异常记日志） |
| `Publish(ch, data, opts PublishOptions)` | 直接委托 |
| `PublishJoin` / `PublishLeave` | 直接委托 |
| `History` / `RemoveHistory` | 直接委托 |
| `BrokerEventHandler.HandlePublication` | `handlerProxy` 先调用 `sink.Dispatch(ch, pub)`，再调用 Node 的 `HandlePublication` |
| `BrokerEventHandler.HandleJoin` / `HandleLeave` | 直接转发给 Node，不做 Raw 处理 |
| `Closer.Close(ctx)` | 若底层实现则委托，否则返回 nil；保证幂等（`Node.Shutdown` 与 App `OnStop` 可能各调一次） |
| `Controller.RegisterControlEventHandler` / `PublishControl` | 若底层实现 `Controller` 则委托；否则 `RegisterControlEventHandler` 返回 nil、`PublishControl` 返回 nil |
| `ReliableDelivery() bool` | 若底层实现则返回其实值，否则返回 false（与未实现等价，见 `CF/node.go#L1949-1962` 的 `ok && rd.ReliableDelivery()` 判断） |

### 6.3 引用计数

- 键为完整频道名，值为引用数；`Subscribe`/`Unsubscribe` 由独立 `sync.Mutex` 串行化。
- 引用计数存在的前提是 Broker 对同一频道的 `Subscribe`/`Unsubscribe` 不并发调用（接口注释，`CF/broker.go#L179-184`）；装饰器仍在自身加锁，避免 Node 与 Raw 两条调用路径交错。
- Node 退订只会在其本地无订阅者时发生，此时 Raw 的计数仍 ≥1，底层订阅不会被移除；反之亦然。
- Raw 连接失败时（认证失败、超时、写错误）必须调用 `Unsubscribe`，与订阅点严格成对。

### 6.4 Controller / Closer / memory 模式

- `Node.SetBroker` 的规则是：若 `node.controller == nil` 且新 Broker 实现 `Controller`，则同时设为 controller（`CF/node.go#L302-320`）。Centrifugo App 在第 6 阶段已对 Redis Broker 完成 `SetBroker`，因此此时 `node.controller` 已是真实 RedisBroker，装饰器不会接管控制面。
- MemoryBroker 不实现 `Controller`，M1 安装装饰器时 `node.controller` 仍为 nil，装饰器会被设为 controller。此时装饰器必须让控制方法成为安全空操作（返回 nil），否则 `Node.Run` 内的 `pubNode`（`CF/node.go#L366` 附近）会失败并阻止启动。单节点模式下无跨节点控制消息，语义等价。
- `Node.Shutdown` 会关闭实现 `Closer` 的 `n.broker`（`CF/node.go#L430-446`）；同时 `internal/app/engine.go#L112` 通过 `closeOnStop` 关闭真实 Broker。两者叠加要求底层 `Close` 幂等（RedisBroker 已满足，`CF/broker_redis.go` 的 `Close` 使用一次性 close channel）。装饰器自身不重复关闭底层。

### 6.5 安装点与最小 App 改动

`Components` 目前没有 `Broker` 字段（`internal/app/extension.go#L49-59`），`Node` 也没有导出 Broker getter（`CF/node.go#L1749` 为未导出 `getBroker`）。因此 M1 必须做**最小接入改动**：

- `internal/app/extension.go`：`Components` 增加 `Broker centrifuge.Broker`。
- `internal/app/engine.go`：在 `configureEngines` 中保存真实 Broker（如 `a.broker = broker`）。
- `internal/app/app.go`：`setupHandlers` 组装 `Components` 时填入 `Broker`。
- `main.go`：`app.Options{Extensions: []app.Extension{rawdevice.New()}}`（`main.go#L23` 当前为 `app.Options{}`）。

除此之外不改动原生路径；装饰器由 `rawdevice` 包内 `Node.SetBroker` 安装。

补充：`Node` 还有一个独立的 `mapBroker`（`CF/node.go#L1758-1765`），只用于命名空间 `subscription_type` 为 `map`/`map_clients`/`map_users` 的频道（`internal/configtypes/namespace.go#L214-217`）。Raw 设备使用的 `device`/`connection` 命名空间必须是默认的 `stream` 类型，否则消息不会经过 Broker 装饰器。M1 在 `Setup` 中对这两个命名空间做 fail-fast 校验。

### 6.6 分发失败策略

- `sink.Dispatch` 永不阻塞、永不返回错误给 Broker：找不到 Session、频道无订阅、队列满都只计数并返回。
- 队列满视为慢消费者：标记关闭并异步关闭连接，避免无限积压。
- 转发 Node 失败（`HandlePublication` 返回错误）按原样返回给 Broker，与未装饰时行为一致。

## 7. 连接状态机

```text
            Accept + 订阅 response 频道成功
   [CONNECTED] ────────────────────────────┐
        │ 首条文本消息（不解析 action）     │
        ▼                                  │ auth_timeout / 读错误 / 写错误 / 非法帧
   [AUTHENTICATING] ────────失败响应──────▶ [REJECTED]
        │ 成功响应（success=true 且 id 匹配）
        ▼
   [AUTHENTICATED] ── 替换旧连接 / 下行命令 / 上行事件
        │
        └────────── 任意阶段：Close / 超时 / 协议错误 ──▶ [CLOSED]
```

| 当前状态 | 事件 | 条件 | 动作 | 指标 |
| --- | --- | --- | --- | --- |
| CONNECTED | Accept 后 | 达到连接上限 / Origin 拒绝 / 升级失败 | 拒绝（HTTP 或关闭帧） | 拒绝计数 |
| CONNECTED | 订阅 response 频道失败 | Broker 错误 | 关闭 | 订阅失败计数 |
| CONNECTED | 首条消息 | 文本 JSON | 生成/使用 `connection_id`，状态转 AUTHENTICATING，发布 `$device:auth` | 认证请求计数 |
| CONNECTED | 首条消息 | Binary / 超限 / 非 JSON | 关闭（1003/1009/1007 类） | 协议错误计数 |
| CONNECTED | `auth_timeout` 到期 | 未认证 | 关闭 | 认证超时计数 |
| AUTHENTICATING | 再收到设备消息 | 任意 | 丢弃 | 认证期丢弃计数 |
| AUTHENTICATING | 收到 response | `connection_id` 不匹配/重复/迟到 | 丢弃 | 无效响应计数 |
| AUTHENTICATING | 收到 response | `success=false` | 写回 `payload` 后关闭，状态 REJECTED | 认证失败计数 |
| AUTHENTICATING | 收到 response | `success=true` 且 `device_id` 合法 | 绑定 device_id，订阅 `$device:{id}:cmd`（失败则关闭），状态 AUTHENTICATED | 认证成功计数 |
| AUTHENTICATED | 设备文本消息 | 长度合法 | 发布 `$device:{id}:event` | 上行计数 / 发布错误计数 |
| AUTHENTICATED | 下行命令 | `connection_id` 匹配且为活跃连接 | writer 写出 | 下行计数 |
| 任意 | 连接被替换 | 新连接认证成功且 device_id 相同 | 旧连接以“被替换”关闭 | 替换计数 |
| 任意 | 关闭 | — | 退订所有频道、清理 Manager、等待 writer 退出 | 关闭原因计数 |

状态迁移只由两个执行体触发：连接的 reader（HTTP handler goroutine）与 Broker 回调（manager 分发）。两者都在持有 Session 锁的情况下迁移状态，并以 `connection_id` + 状态双重校验，避免迟到响应推进状态。

## 8. 并发模型与有界队列

每个连接固定 2 个长期 goroutine：

| goroutine | 职责 | 结束条件 |
| --- | --- | --- |
| reader（HTTP handler goroutine） | `ReadMessage`、文本/大小校验、状态推进、上行发布、pong/读超时 | 读错误、关闭、超时 |
| writer | 唯一写者：业务帧、Ping、Close 帧、写超时 | 队列关闭 + 关闭帧写出完成 |

其他并发来源：

- Broker 回调 goroutine：只做 `manager.Dispatch`（非阻塞入队）。
- `auth_timeout` / `idle_timeout`：使用 `time.Timer`/`time.AfterFunc`，触发时调用统一的 `close(reason)`，不做 I/O。

队列与背压：

- `write_queue_size`（默认 64）为每连接有界队列，元素为已编码的完整下行字节（下行 payload 已抽取，或认证响应 payload）。
- 入队一律 `select { case ch <- b: default: 慢消费者 }`，绝不阻塞 Broker 回调。
- 队列满即关闭连接（而不是丢单条命令），让设备以重连和上层幂等来恢复；这样命令语义是“要么按序尝试写出，要么明确断开”，不产生“命令静默丢失但连接看似正常”的状态。
- 写操作统一设置 `write_timeout`；写失败关闭连接。
- 所有关闭路径汇聚到 `closeOnce`，避免重复退订/重复关闭。

锁顺序（固定）：

1. `Manager.mu`（仅保护 `byConn`/`byDevice` 两张表）；
2. `Session.mu`（状态、device_id、关闭标记）。

禁止在持有 `Session.mu` 时获取 `Manager.mu`；`Manager` 内需要关闭连接时先收集快照、释放锁后再调用。

## 9. 多连接替换

```text
新连接认证成功(device_id=D)
  -> Manager.bind(D, newSession)   // 在 Manager.mu 内
       old := byDevice[D]
       byDevice[D] = newSession
  -> 释放锁后：old.close(reason=replaced)
       old.removeSelf() 仅在 byDevice[D] == old 时才删除映射
```

要点：

- 替换发生在**认证成功之后**，认证中的新连接不会挤掉正常工作的旧连接。
- `byDevice` 只保存活跃（已认证且未关闭）连接；`byConn` 保存所有连接用于响应路由与 `connection_id` 校验。
- 旧连接的迟到认证响应/命令因 `connection_id` 不匹配或 `byDevice` 已指向新会话而被丢弃并计数。
- 替换是“先切换映射、再关旧连接”，因此不存在设备无可用连接的窗口。

## 10. 关闭顺序

| 服务器关闭步骤（`internal/app/lifecycle.go#L426-526`） | Raw 设备行为 |
| --- | --- |
| 1. quiesce：取消 producer context（`#L448-450`、`#L178-183`） | `Lifecycle.Go` 协程收到 ctx 取消，遍历 Manager，对所有连接发起优雅关闭（写 Close 帧，限时），退订频道 |
| 2. 停止服务器接收新连接（`#L457-459`） | `/socket` 不再接受新设备；已建立连接由步骤 1 处理中 |
| 3. 停止 consumers（`#L461-469`） | 与本功能无关 |
| 4. 等待 producers 退出（`#L471-475`） | 关闭协程在此前完成：等待 writer 退出，最长受 `write_timeout` 约束 |
| 5. `node.Shutdown`（`#L477-490`） | 若装饰器实现 `Closer`，Node 关闭装饰器 → 委托关闭真实 Broker（幂等） |
| 6. 停止 HTTP servers（`#L492-498`） | 连接已关闭，无残留 |
| 7. 停止 services（`#L500-504`） | 与本功能无关 |
| 8. `OnStop` 逆序（`#L506-512`） | 仅做兜底：清空 Manager、释放定时器引用、记录未关闭连接数；**不得依赖 Broker 仍可用**（此时真实 Broker 可能已关闭） |

因此 `OnStop` 中的退订调用必须容错（错误只记日志），幂等；真正的退订应在步骤 1 的连接关闭流程完成。

## 11. 安全与限制

1. **Origin**：复用 `internal/app/origin.go#L17-51` 的语义——`raw_device.allowed_origins` 为空时只允许“无 Origin 头”的请求（旧设备通常不发 Origin）；`"*"` 全放行并告警；其余按 `internal/origin` 的模式匹配。设备走非浏览器栈，默认配置即可工作。
2. **频道名由服务端生成**：`connection_id`、`device_id` 均不由设备自报决定（认证成功的 `device_id` 来自 PHP 响应），避免设备伪造频道名注入他人数据。
3. **不接受设备指定频道**：设备侧协议只有 payload，不含 channel 字段。
4. **二进制拒绝**：仅接受文本帧，二进制帧直接关闭并计数。
5. **大小限制**：入站用 WebSocket read limit（超限由库以 1009 关闭），出站校验 payload 长度。
6. **连接与频率限制**：全局连接数、未认证连接数、单设备连接数、全局/单 IP 建连速率、每连接消息速率；超限拒绝或关闭并计数。
7. **认证期隔离**：认证完成前不允许上行事件、不绑定 device_id。
8. **PHP 侧前置条件（重要，仓库外）**：`$device:auth`、`$device:{id}:event` 以 `$` 开头，默认属于 private 频道（`internal/configtypes/types.go#L548-550`），客户端订阅需要订阅 token（`internal/client/handler.go#L840-852`）；同时频道按 `:` 解析命名空间（`internal/config/container.go#L101-110`），`device`/`connection` 命名空间必须存在且允许客户端订阅（`internal/configtypes/namespace.go#L149-150` 的 `SubscribeForClient`，默认 false；订阅门禁见 `internal/client/handler.go#L797-808`、`#L928`）。因此 PHP 需：配置 `device`/`connection` 命名空间并允许客户端订阅，并为每个动态事件频道签发订阅 token（或改用 Server API `subscribe` 的服务端订阅方式）。Raw 侧通过 Broker 直接订阅，不受这些客户端校验影响。
9. **不上报上下线**：M1–M4 不产生 presence/join-leave 语义，设备生命周期由 PHP 自行记录。

## 12. 可观测性

日志字段（结构化，不含 payload 内容）：

| 字段 | 说明 |
| --- | --- |
| `connection_id` | 连接唯一标识 |
| `device_id` | 认证成功后填充 |
| `remote_addr` | 设备地址 |
| `state` / `close_reason` | 状态与关闭原因 |
| `channel` | 相关频道（避免打印整条 channel 列表） |
| `error` | 发布/订阅/写失败原因 |

指标（新增到 `internal/metrics`，随现有 registry 暴露）：

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `raw_device_connections` | Gauge | 当前连接数 |
| `raw_device_authenticated` | Gauge | 当前已认证连接数 |
| `raw_device_auth_requests_total` | Counter | 认证请求数 |
| `raw_device_auth_success_total` | Counter | 认证成功数 |
| `raw_device_auth_failures_total` | Counter | 认证失败数 |
| `raw_device_auth_timeouts_total` | Counter | 认证超时数 |
| `raw_device_invalid_responses_total` | Counter | `connection_id` 不匹配/重复/迟到 |
| `raw_device_messages_received_total` | Counter | 设备上行消息数 |
| `raw_device_messages_sent_total` | Counter | 下行写出消息数 |
| `raw_device_dropped_total{reason}` | Counter | 认证期丢弃、慢消费者丢弃等 |
| `raw_device_publish_errors_total` | Counter | `Node.Publish` 失败 |
| `raw_device_subscriptions` | Gauge | 装饰器活跃频道订阅数 |
| `raw_device_replaced_total` | Counter | 连接替换次数 |

## 13. 已知风险

| 风险 | 事实依据 | 影响 | 处理 |
| --- | --- | --- | --- |
| 至多一次投递 | `CF/node.go#L967-986`、`CF/broker.go#L186-189` | 认证响应/命令可能丢失 | 设备与 PHP 侧需超时与重试；不承诺强投递 |
| 断线即丢失 | 无 history 消费（Raw 不订阅 history） | 设备离线期间的命令丢失 | 由 PHP 在设备重连后补发（业务幂等） |
| 重复命令 | 重连补发 + at most once 重试 | 设备可能收到重复命令 | 协议预留 `message_type`，业务侧幂等键由 payload 承担 |
| 跨节点重复命令（替换仅节点内） | M3 实测 `TestRedisSameDeviceOnTwoNodes`：A、B 各持同一 device 的连接，一次 `Publish` 后两条连接都收到 | 设备收到 N 份命令（N 为该设备连接所在的节点数） | 明确不承诺跨节点全局替换；如需唯一投递需外部路由/去重（非目标）；业务按 payload 幂等 |
| 迟到/重复认证响应 | 装饰器分发是异步的 | 状态被错误推进 | `connection_id` + 状态双校验，丢弃并计数 |
| 装饰器接管 controller（memory 模式） | `CF/node.go#L302-320` | 若控制方法非空操作会导致启动失败 | 控制方法在底层非 `Controller` 时返回 nil 空操作 |
| 命名空间使用 map 订阅类型 | `CF/node.go#L1758-1765`、`internal/configtypes/namespace.go#L214-217` | Raw 频道绕过 Broker 装饰器，收发失效 | `Setup` 校验 `device`/`connection` 命名空间必须为 `stream`（默认） |
| 关闭时 Broker 已关闭 | 关闭顺序第 5/8 步 | `OnStop` 退订报错 | 退订容错、幂等，真正关闭在第 1 步完成 |
| 配置不热更新 | 热加载仅覆盖有限项（`internal/app/lifecycle.go#L367-369` 注释：channel options 与 verifier） | 修改 `raw_device` 需重启 | 文档明确说明 |
| PHP 侧 private/namespace 约束 | §11.8 | M5 联调可能受阻 | 在 M4 交付物中给出配置样例与 PHP 订阅 token 说明 |
| 双库选择（in-repo vs coder/websocket） | 见 `docs/api-verification.md` | 依赖与行为差异 | M1 默认用 in-repo `internal/websocket`，切换点隔离在 handler/writer |

M3 补充（Redis 6.2.17 standalone，`internal/rawdevice/redis_integration_test.go`）：跨节点命令广播、事件上行、认证链路与“PHP 所在节点重启后设备不受影响”已用真实 Redis 验证。测试不对发布做重试、不补发历史，所有等待均有上限，因此只断言单次 PUB/SUB 扇出结果；at-most-once 与断线丢失仍是既定语义，未被测试改变。节点内替换不会跨节点去重（见上表“跨节点重复命令”）。

### 13.1 M4 基准记录

本节只记录实测参考值，不设置通过线，也不作为容量承诺。测试于 2026-11-28 在本机执行，命令与参数见下。

环境：

- OS：Windows 10（Microsoft Windows NT 10.0.19045.0），amd64
- CPU：Intel(R) Xeon(R) CPU E5-2686 v4 @ 2.30GHz（36 逻辑核）
- Go：go1.27.3 windows/amd64，`CGO_ENABLED=0`
- 单进程内 `httptest` + `centrifuge.MemoryBroker`，本机回环，无 Redis、无 TLS；Ping/各类限流均为默认关闭

微基准（`go test ./internal/rawdevice/ -run '^$' -bench 'Benchmark' -benchmem -count=1`）：

| 基准 | 结果 |
| --- | --- |
| `BenchmarkEncodeUpstreamEnvelope` | 1281 ns/op，608 B/op，8 allocs/op |
| `BenchmarkDecodeAuthResponse` | 1885 ns/op，97 B/op，3 allocs/op |
| `BenchmarkDecodeCommandEnvelope` | 1288 ns/op，104 B/op，2 allocs/op |
| `BenchmarkDispatchCommand` | 1707 ns/op，104 B/op，2 allocs/op |

小规模负载（`CENTRIFUGO_RAWD_LOAD_N=200 CENTRIFUGO_RAWD_LOAD_M=50 go test ./internal/rawdevice/ -run TestRawDeviceLoad -v`）：

| 指标 | 结果 |
| --- | --- |
| 连接数 × 每连接消息数 | 200 × 50（共 10000 条上行） |
| 吞吐阶段总耗时 | 63 ms |
| 总吞吐 | 约 158795 msg/s（每连接约 794 msg/s） |
| 时延采样（5 轮 × 200 连接，共 1000 个探针） | p50 569.8 µs，p95 1.407 ms，p99 1.5199 ms，max 1.5199 ms |
| 内存 | 负载前 Alloc 28019584 B，负载后 Alloc 35463992 B，Sys 85723384 B |
| Goroutine | 负载前 479，负载后 479 |

说明：

- 吞吐按“尽量流水线发送”测量；P95/P99 按每轮每连接一个在途探针测量，属于经过进程内 broker 的回环时延，不能直接等同于公网 RTT。
- 负载测试默认 `t.Skip`，仅当设置 `CENTRIFUGO_RAWD_LOAD_N` 时运行；其结果不参与 CI 通过性断言。
- 竞态检查在 WSL Ubuntu（gcc 13.3）中执行：Go 1.27.3 linux/amd64，`CGO_ENABLED=1`，复用 Windows 的 `GOMODCACHE=/mnt/d/go_mod_cache`。`go test -race -count=1 ./internal/rawdevice/` 通过；`go test -race -tags=integration -count=1 ./internal/rawdevice/ -run Redis` 通过（Redis 6.2.17）。

## 14. 非目标

- 不实现设备命令的可靠队列、离线补发、history 重放。
- 不实现设备级 presence、join/leave 上报。
- 不改造原生 Client Protocol、代理、JWT、history、presence、集群控制面。
- 不实现设备固件协议适配层（action 路由、业务字段解析）。
- 不实现 PHP 业务代码、phpcent 封装、后台 UI。
- 不引入新的 Broker 实现或修改 centrifuge 库。
- 不在 M1–M4 中做热加载、动态开关（`raw_device.enabled` 只读启动值）。
