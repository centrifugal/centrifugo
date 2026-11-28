# Raw WebSocket 旧设备接入 — API 复核（M0）

本文逐项记录 M0 对 centrifuge 库、Centrifugo App 扩展点、配置机制与 WebSocket 实现的复核结果。每个结论都给出源码位置；`CF/` 表示 `D:\go_mod_cache\github.com\centrifugal\centrifuge@v0.40.2-0.20261123055802-0001f9181854\`。凡本文判定“不存在/不可用”的接口，均给出替代方案。

复核方式：直接阅读源码 + `go version` + `go list -m all` / `go mod why -m` / `go mod graph` / `git` 命令；未使用任何推测性 API。

## 1. 版本与工作区

| 项 | 复核结果 | 依据 |
| --- | --- | --- |
| Go 版本 | 声明 `go 1.27.0`；本地 `go1.27.3` | `go.mod#L3`；`go version` |
| centrifuge | `v0.40.2-0.20261123055802-0001f9181854` | `go.mod#L18` |
| Centrifugo | 模块 `github.com/centrifugal/centrifugo/v6`；`git describe` = `v6.10.3-13-g87cfd6f4` | `go.mod#L1`；`git describe --tags --always` |
| Redis 客户端 | `github.com/redis/rueidis v1.0.80`（直接依赖） | `go.mod#L39` |
| UUID | `github.com/google/uuid v1.6.0`（直接依赖） | `go.mod#L23` |
| 限流库 | `golang.org/x/time v0.16.0`（直接依赖，含 `rate`） | `go.mod#L65` |
| gorilla/websocket | **不在** `go.mod`/`go.sum` | `go.mod`、`go.sum` 检索无匹配 |
| coder/websocket | **不在** `go.mod` 的 require 中；模块图与 `go.sum` 有 `v1.8.15`，模块缓存完整 | `go list -m all`、`go.sum`、`go mod graph`（经 `azservicebus` 引入）、`D:\go_mod_cache\cache\download\github.com\coder\websocket\@v` 有 zip/mod/h1 |
| 工作区状态 | `M Makefile`、`M go.mod`；未跟踪 `docs/`、`.trae/`、`centrifugo.exe`、`index.html`、`Makefile copy` | `git status --porcelain` |
| `go.mod` 修改性质 | `git status` 标记 M，但 `git diff --numstat -- go.mod` 无行变化（行尾/属性层面）；`Makefile` 为真实内容修改（改为 5 行 `CGO_ENABLED=0` + `build: go build`） | `git diff --numstat`、`Makefile#L1-5` |

结论：实现阶段**不要**执行会重写 `go.mod` 的自动命令（`go mod tidy`/`go get`）而不先确认用户改动；若采用 `internal/websocket`，则无需改动 `go.mod`。

## 2. Node 生命周期与消息 API

| 接口 | 签名（精确） | 位置 | 结论 |
| --- | --- | --- | --- |
| 构造 | `func New(c Config) (*Node, error)` | `CF/node.go#L141` | 由 `internal/app/app.go#L444` 调用；App 负责注入代理/Broker |
| 运行 | `func (n *Node) Run() error` | `CF/node.go#L335` | 内部 `n.broker.RegisterBrokerEventHandler(n)`（`#L353`）；装饰器在此被注册为事件接收方 |
| 停止 | `func (n *Node) Shutdown(ctx context.Context) error` | `CF/node.go#L430` | 若 `n.broker` 实现 `Closer` 则关闭它（`#L444`）；调用方为 `internal/app/lifecycle.go#L477-490` |
| 设置 Broker | `func (n *Node) SetBroker(b Broker)` | `CF/node.go#L302` | 若 `n.controller == nil` 且 `b` 实现 `Controller`，同时设为 controller；App 在 `internal/app/engine.go#L167` 调用 |
| 设置 Controller | `func (n *Node) SetController(c Controller)` | `CF/node.go#L295` | App 未在常规流程调用；controller 由 `SetBroker` 隐式设置 |
| 发布 | `func (n *Node) Publish(channel string, data []byte, opts ...PublishOption) (PublishResult, error)` | `CF/node.go#L986`（注释 `#L967-985`） | 发往所有节点、至多一次；`PublishResult` 只表示交给 Broker |
| 服务端订阅 | `func (n *Node) Subscribe(userID string, channel string, opts ...SubscribeOption) error` | `CF/node.go#L1467` | 面向已有用户连接；内部 `hub.subscribe`（`CF/hub.go#L174`），**不能**为任意频道注册 Raw 回调 |
| 服务端退订 | `func (n *Node) Unsubscribe(userID string, channel string, opts ...UnsubscribeOption) error` | `CF/node.go#L1492` | 同上 |
| Broker→Node 入口 | `func (n *Node) HandlePublication(ch string, pub *Publication, sp StreamPosition, delta bool, prevPub *Publication) error` | `CF/node.go#L2202` | 只做分发，不注册订阅；装饰器应转发到它 |
| Hub | `func (n *Node) Hub() *Hub` | `CF/node.go#L329` | 可用于诊断，但 Raw 不应写入 Hub |
| Broker 选择 | 未导出 `func (n *Node) getBroker(ch string) Broker`；另有未导出 `getMapBroker` | `CF/node.go#L1749-1756`、`#L1758-1765` | 优先 `Config.GetBroker`，否则 `n.broker`；Centrifugo App 未设置 `GetBroker`（检索无匹配），所有普通频道都经装饰器。`mapBroker` 仅用于 `subscription_type` 为 `map*` 的命名空间，Raw 频道必须保持 `stream` |
| 内部订阅点 | — | `CF/node.go#L1347`（`Subscribe`）、`#L1419`（`Unsubscribe`） | Node 只在本地有订阅者时操作 Broker；空订阅后退订延迟约 1 秒（`#L1395-1425`） |

## 3. Broker 与事件接口

| 接口/方法 | 签名 | 位置 | 结论 |
| --- | --- | --- | --- |
| `Publication` | `type Publication struct` | `CF/broker.go#L9` | 携带 `Data []byte` 等字段 |
| `BrokerEventHandler` | 仅 3 个方法 | `CF/broker.go#L63-70` | `HandlePublication(ch string, pub *Publication, sp StreamPosition, useDelta bool, prevPub *Publication) error`、`HandleJoin(ch string, info *ClientInfo) error`、`HandleLeave(ch string, info *ClientInfo) error`；**没有** `HandleUnsubscribe` |
| `Closer` | `Close(ctx context.Context) error` | `CF/broker.go#L112-115` | Broker 可选实现；Node 停止时会调用 |
| `Broker` | `RegisterBrokerEventHandler(BrokerEventHandler) error`、`Subscribe(channels ...string) error`、`Unsubscribe(channels ...string) error`、`Publish(ch string, data []byte, opts PublishOptions) (PublishResult, error)`、`PublishJoin(ch, info) error`、`PublishLeave(ch, info) error`、`History(ch, opts) ([]*Publication, StreamPosition, error)`、`RemoveHistory(ch) error` | `CF/broker.go#L174-219` | 接口注释：`Subscribe`/`Unsubscribe` 对同一频道不会并发（`#L179-184`）；`Publish` 至多一次（`#L186-189`）；注意 `Publish` 的 options 是**结构体** `PublishOptions`，与 `Node.Publish` 的变参不同 |
| `reliableDeliverer` | 未导出接口，方法 `ReliableDelivery() bool` | `CF/broker.go#L238-240` | 外部包可实现该方法；Node 用 `ok && rd.ReliableDelivery()` 判断（`CF/node.go#L1957`），返回 false 与未实现等价 |
| `Controller` | `RegisterControlEventHandler(ControlEventHandler) error`、`PublishControl(data []byte, nodeID, shardKey string) error` | `CF/controller.go#L9-18` | **只有 2 个方法**；`HandleControl` 属于 `ControlEventHandler`（`#L4-7`） |
| MemoryBroker.Publish | `func (b *MemoryBroker) Publish(ch string, data []byte, opts PublishOptions) (PublishResult, error)` | `CF/broker_memory.go#L92` | 直接调用已注册 `eventHandler.HandlePublication`（`#L92-148`），因此单节点命令可回环到装饰器 |
| RedisBroker 实现 Controller | — | `CF/broker_redis.go#L76-77`（接口断言）、`#L511`、`#L523` | `RegisterControlEventHandler`（L511）、`PublishControl`（L523） |
| RedisBroker 注册事件 | `RegisterBrokerEventHandler(h BrokerEventHandler) error` | `CF/broker_redis.go#L543` | 启动 PUB/SUB 监听 |
| RedisBroker.Subscribe | `func (b *RedisBroker) Subscribe(channels ...string) error` | `CF/broker_redis.go#L1140` | 按频道 `SUBSCRIBE`/`SSUBSCRIBE`（`#L1140-1192`）；重复订阅由 Redis 语义与内部状态处理 |
| RedisBroker.Unsubscribe | `func (b *RedisBroker) Unsubscribe(channels ...string) error` | `CF/broker_redis.go#L1347` | 一一对应退订 |
| RedisBroker.Publish | `func (b *RedisBroker) Publish(ch string, data []byte, opts PublishOptions) (PublishResult, error)` | `CF/broker_redis.go#L884` | 通过脚本 `PUBLISH`/`SPUBLISH`，**没有本地直接投递**；本节点经 PUB/SUB 回环收到（`#L884-960` 起） |
| Redis at-most-once 说明 | — | `CF/broker_redis.go#L255-258`、`#L731-732` | 注释明确 Redis PUB/SUB 可能丢消息，不保证投递 |

结论：

1. 装饰器只需实现 `Broker` 的 8 个方法，并额外提供 `Closer`/`Controller`/`ReliableDelivery` 以保持透明。
2. Redis 模式下，同一节点发布的命令也会从 Redis 回环到本节点的代理 handler，单节点与多节点行为一致。
3. `HandleJoin`/`HandleLeave` 必须原样转发，否则原生 presence/join-leave 会退化。

### 3.1 M3 真实 Redis 实测补充

测试文件：`internal/rawdevice/redis_integration_test.go`（`//go:build integration`，命令 `go test -tags=integration ./internal/rawdevice/ -run Redis -count=1 -v`）。环境为 Redis 6.2.17 standalone（`redis_mode:standalone`），同一进程内两个真实 `centrifuge.Node`：Node A 承载 Raw 设备，Node B 模拟 PHP 侧；两者各自 `NewRedisShard` + `NewRedisBroker`，连接同一 Redis 且共享同一随机 prefix。

实测结论：

| 结论 | 证据（测试用例） |
| --- | --- |
| 设备在 A 的首条认证请求经 Redis 到达 B 的 `$device:auth` 订阅，`connection_id` 与 payload 字节原样 | `TestRedisCrossNodeDeviceFlow` |
| B 发布到 `$connection:{id}:response` 的认证成功 payload 原样到达 A 设备，A 的 `byDevice`/命令订阅随之生效 | `TestRedisCrossNodeDeviceFlow` |
| B 发布到 `$device:{id}:cmd` 的命令原样到达 A 设备；A 订阅了无本地设备的命令频道时 `Publish` 无错误且不误投递 | `TestRedisCrossNodeDeviceFlow`、`TestRedisCommandWithoutLocalDevice` |
| A 设备认证后的上行事件经 Redis 到达 B 的 `$device:{id}:event` 订阅，`connection_id`/`device_id`/`message_type`/payload 正确 | `TestRedisCrossNodeDeviceFlow` |
| 同一设备在 A、B 各有连接时，一次命令发布被两个节点各投递一次，设备收到重复命令（替换仅节点内生效） | `TestRedisSameDeviceOnTwoNodes` |
| B 关闭后以同 prefix 新建 B2 重新订阅，命令下行与事件上行继续工作，A 上设备连接不受影响；连接关闭后装饰器引用计数与 Manager 映射归零 | `TestRedisNodeRestartKeepsDeviceConnected`、`TestRedisCrossNodeDeviceFlow` |

以上测试不重试发布、不消费 history，所有等待带上限；未观察到消息丢失，但这不改变 Redis PUB/SUB 至多一次、断线即丢失的语义（`CF/broker_redis.go#L255-258`、`#L731-732`）。

## 4. 不存在 / 不可用的接口

| 需求 | 是否存在 | 结论与替代方案 |
| --- | --- | --- |
| 为任意频道注册 Publication 回调（不依赖客户端连接） | **不存在** | `Node` 无此 API；`Node.Subscribe` 只对已有用户连接生效（`CF/node.go#L1467`、`CF/hub.go#L174`）。替代：`Broker` 装饰器 + `BrokerEventHandler`（`CF/broker.go#L63-70`） |
| 用 `Node.Subscribe` 让 Raw Handler 收命令 | **不可用** | 需要先存在该 userID 的 `centrifuge.Client`；Raw 连接不是 Client，调用后无实际订阅，且不产生任意频道回调。替代：装饰器直接 `underlying.Subscribe(channel)` |
| 通过 Node 获得“仅本节点”或“过滤后的”Publication | **不存在** | Broker 的 `Publish` 面向所有节点（`CF/node.go#L967-985`）；过滤只能在装饰器分发阶段做 |
| 可靠投递 / 重放（Broker 层） | **不存在** | Broker 接口注释为 at most once（`CF/broker.go#L186-189`、`CF/broker_redis.go#L255-258`、`#L731-732`）。替代：业务层重试/幂等 |
| 从外部导入 centrifuge 的 `internal/websocket` | **不可用** | Go 的 internal 规则禁止跨模块导入 `CF/internal/websocket`。替代：仓库自带的 `internal/websocket`（见 §8）或 `github.com/coder/websocket` |
| Node 导出 Broker getter | **不存在** | 只有未导出 `getBroker`（`CF/node.go#L1749`）。替代：M1 在 `Components` 暴露 `Broker` |
| `Node.Run` 之后再替换 Broker 并自动补注册事件 | **不可依赖** | `RegisterBrokerEventHandler` 只在 Run 时调用一次（`CF/node.go#L353`）；替换必须发生在 Run 之前（`Setupper` 阶段满足） |

## 5. App 扩展点

| 项 | 复核结果 | 位置 |
| --- | --- | --- |
| `Extension` | `Name() string`（以及可选接口） | `internal/app/extension.go#L19` |
| `Setupper` | `Setup(*Components) error` | `internal/app/extension.go#L31` |
| `MuxExtender` | `ExtendMux(*MuxContext) error` | `internal/app/extension.go#L36` |
| `ConfigObserver` | `ConfigChangeRejected(err error)`、`ConfigReloaded(err error)` | `internal/app/extension.go#L41-46` |
| `Components` 字段 | `ConfigFile`、`Container`、`Node`、`ClientHandler`、API executors；**当前无 `Broker`** | `internal/app/extension.go#L49-59` |
| `Route` | `Name`、`Port`、`Pattern`、`Handler`、`Chain`、`IfAbsent`；`PortExternal`/`PortInternal`、`ChainBasic`/`ChainNone` | `internal/app/extension.go#L67-100` |
| `MuxContext` | `Config`、`Container`、`Node`、`Lifecycle`、`AddRoute` | `internal/app/extension.go#L104-134` |
| `AddRoute` | 必须在 `ExtendMux` 期间调用，之后调用会 panic | `internal/app/extension.go#L131`、`#L103-125` |
| 扩展点调用顺序 | `Setup`（New 第 7 阶段）→ `ExtendMux`（Start，早于 `node.Run`） | `internal/app/app.go#L477`、`#L532-547`；`internal/app/lifecycle.go#L269`、`#L299` |
| 生命周期 | `OnStop(name, func(ctx) error)`；`Go(name, func(ctx)) bool` | `internal/app/lifecycle.go#L94`、`#L111` |

结论：扩展点足以承载 Raw 设备功能；唯一缺口是 `Components` 不暴露 `Broker`，需要 M1 的最小改动（`internal/app/extension.go` + `internal/app/engine.go` + `internal/app/app.go`）。

## 6. 路由注册与冲突

| 项 | 复核结果 | 位置 |
| --- | --- | --- |
| 原生 WS 路由 | `wsPrefix := strings.TrimRight(cfg.WebSocket.HandlerPrefix, "/")`；空则 `/`；`handle(wsPrefix, connChain.Then(centrifuge.NewWebsocketHandler(n, wsConfig)))` | `internal/app/mux.go#L188-196` |
| UniWS 路由 | 独立前缀与 handler | `internal/app/mux.go#L246-261` |
| 扩展路由 | `Route.Pattern` 作为 `http.ServeMux` pattern；`IfAbsent` 可跳过已存在路由 | `internal/app/mux.go#L375-405` |
| 重复 pattern | 返回错误 `route %s: pattern %q is already registered` | `internal/app/mux.go#L383` |
| 非法/冲突 pattern | `handleRecover` 捕获 `ServeMux` panic 并转为错误，Start 失败 | `internal/app/mux.go#L410-415` |
| 与原生冲突 | 原生 WS 使用前缀 pattern（`/connection/websocket`），`/socket` 为 exact pattern，不冲突 | `internal/app/mux.go#L188-196` |

结论：`/socket` 通过 `AddRoute(Chain: ChainNone)` 注册即可；若运维把 `websocket.handler_prefix` 配成 `/socket`，`handleRecover` 会让启动失败并给出明确错误，满足“冲突不静默”的要求。

## 7. 关闭顺序

| 步骤 | 复核结果 | 位置 |
| --- | --- | --- |
| 1 | `a.lifecycle.quiesce()`（取消 producer ctx） | `internal/app/lifecycle.go#L448-450`、`#L178-183` |
| 2 | `stopServers`（不再接受新连接） | `#L457-459` |
| 3 | 停 consumers | `#L461-469` |
| 4 | 等待 producers（`wg.Wait()`） | `#L471-475` |
| 5 | `node.Shutdown(ctx)` | `#L477-490` |
| 6 | 等待/关闭 servers | `#L492-498` |
| 7 | 停 services | `#L500-504` |
| 8 | `OnStop` 按注册逆序执行 | `#L506-512` |

结论：`Lifecycle.Go` 的协程必须在步骤 4 前完成所有连接关闭与退订；`OnStop` 在 `node.Shutdown` 之后执行，不能假设 Broker 可用。`Closer` 的调用链为 Node → 装饰器 → 真实 Broker（幂等）。

## 8. 配置机制

| 项 | 复核结果 | 位置 |
| --- | --- | --- |
| 嵌套结构体 + 多格式 tag | `WebSocket` 结构体使用 `mapstructure/json/envconfig/yaml/toml/doc/default` | `internal/configtypes/types.go#L90-107` |
| 默认值样例 | `write_timeout default:"1000ms"`、`message_size_limit default:"65536"` | `internal/configtypes/types.go#L99-100` |
| 顶层配置结构 | `Config` 含 `WebSocket` 等字段 | `internal/config/config.go#L75-76` |
| 默认配置构造 | `DefaultConfig()` | `internal/config/config.go#L447` |
| 校验 | `cfg.Validate()` 在 `setupContainer` 中调用，失败则 `New` 失败 | `internal/app/app.go#L388-390`；`internal/config/validate.go` |
| 热加载范围 | 仅 channel options 与 token/sub-token verifier；其余需重启 | `internal/app/lifecycle.go#L367-369` |
| 入口 | `main.go` 仅调用 `app.Centrifugo(app.Options{})` | `main.go#L22-31`；`internal/app/cmd.go#L9` |

`raw_device` 作为新的顶层段加入：`Config.RawDevice configtypes.RawDevice`，字段名默认值见实施计划。`enabled=false` 时 `Setup`/`ExtendMux` 直接返回，不安装装饰器、不注册路由。

## 9. WebSocket 实现

| 候选 | 结论 | 依据 |
| --- | --- | --- |
| 仓库内 `internal/websocket` | **可用且推荐**。Centrifugo 模块内包，Gorilla 派生 API（`Upgrader`、`Conn.ReadMessage/WriteMessage/SetReadLimit/SetReadDeadline/SetWriteDeadline/WriteControl/SetPongHandler`、`FormatCloseMessage`），含客户端 `Dialer`；已被 `internal/uniws` 使用 | `internal/websocket/server.go`（`Upgrader`、`Upgrade`）、`internal/websocket/conn.go`、`internal/websocket/client.go#L31`；用法见 `internal/uniws/handler.go#L40-51`、`#L78`、`#L110`、`#L173-203` |
| `github.com/coder/websocket v1.8.15` | 可用备选。上下文式 API：`Accept`、`Conn.Read/Write/Ping/Close/CloseNow/SetReadLimit/CloseRead`；`AcceptOptions` 支持 `OriginPatterns`/`InsecureSkipVerify`；默认允许“无 Origin”请求；未在 `go.mod` require 中，但模块缓存与 `go.sum` 完整，可离线引入 | `D:\go_mod_cache\github.com\coder\websocket@v1.8.15\accept.go`、`conn.go`、`write.go` |
| centrifuge 的 `internal/websocket` | **不可导入**（跨模块 internal 限制） | `CF/internal/websocket/` 存在但 Go internal 规则禁止外部模块导入 |
| `github.com/gorilla/websocket` | 不可用（依赖不存在） | `go.mod`/`go.sum` 检索无匹配 |

结论与建议：

- M1 默认使用**仓库内 `internal/websocket`**：零依赖变更（保护用户已修改的 `go.mod`），与 `uniws` 同源，测试可复用其 `Dialer`。
- 若 M1 实验发现 Gorilla 式 API 的并发/关闭语义不满足需求，切换到 `coder/websocket` 的改动限定在 `internal/rawdevice/handler.go` 与 writer 的少量适配，并需要在 `go.mod` 增加一行 direct require（`go.sum` 已有 h1）。
- 两种实现都必须显式做 Origin 检查：`coder/websocket` 默认放行“无 Origin”及同 Host Origin，不能替代 `allowed_origins`；仓库内实现可直接复用 `internal/origin.NewPatternChecker`。

## 10. 原生通道约束（影响 PHP 消费端，仓库外）

| 事实 | 复核结果 | 位置 |
| --- | --- | --- |
| private 前缀 | 默认 `$`；private 频道客户端订阅必须携带订阅 token | `internal/configtypes/types.go#L548-550`；`internal/client/handler.go#L840-852` |
| 命名空间边界 | 默认 `:`；从去掉 private 前缀后的频道名中按第一个 `:` 切分 | `internal/configtypes/types.go#L551-552`；`internal/config/container.go#L101-110` |
| 未知命名空间 | 客户端订阅返回 `ErrorUnknownChannel` | `internal/client/handler.go#L797-808` |
| 客户端订阅门禁 | 需要命名空间 `allow_subscribe_for_client: true`（`SubscribeForClient` 默认 false） | `internal/configtypes/namespace.go#L149-150`；`internal/client/handler.go#L928` |
| 订阅 token 频道匹配 | token 的 `Channel` 必须与请求频道完全一致 | `internal/client/handler.go#L849-872` |

结论：冻结的频道名 `$device:auth`、`$device:{device_id}:event`、`$connection:{connection_id}:response` 在 Raw 侧（Broker 直接订阅/发布）**不受上述限制**；但 PHP 用原生 Client Protocol 订阅时，必须：

1. 配置 `device`、`connection` 命名空间（`channel.namespaces`），并设置 `allow_subscribe_for_client: true`（PHP 有 userID）或 `allow_subscribe_for_anonymous: true`；
2. 为每个频道提供订阅 token（因默认 private 前缀 `$`），或在运维上调整 `channel.private_prefix`（会影响既有原生客户端，不推荐）；
3. 或改用 Server API 的 `subscribe`（服务端订阅）代替客户端订阅。

该约束不影响本仓库实现，但必须在 M4 交付物与 M5 联调前置条件中写明。

## 11. 复核结论汇总

**可行性**：可行。核心机制为 `Broker` 装饰器 + `Components.Broker` 最小暴露，不需要修改 centrifuge 库，不需要改动原生协议路径。

**必须的最小改动**（M1）：

1. `internal/app/extension.go`：`Components` 增加 `Broker centrifuge.Broker`；
2. `internal/app/engine.go` + `internal/app/app.go`：保存并填入真实 Broker；
3. `main.go`：注册 `rawdevice` Extension；
4. `internal/configtypes/types.go`、`internal/config/config.go`、`internal/config/validate.go`：`raw_device` 配置段与校验。

**必须接受的事实**：at most once、断线丢失、重复命令；`Node.Subscribe` 不适用于 Raw；`OnStop` 阶段 Broker 可能已关闭；PHP 消费端存在 private/namespace/token 前置条件。

**与主代理预置事实的差异**（详见交付报告）：`Controller` 只有 2 个方法（无 `HandleControl`）；`BrokerEventHandler` 只有 3 个方法（无 `HandleUnsubscribe`）；仓库自带可导入的 `internal/websocket`，并非只能用 `coder/websocket`；`go.mod` 实际未 require `coder/websocket`（仅模块图/`go.sum` 可见）。

## 12. PHP 联调契约（Task 6）

本节冻结 PHP EasySwoole 后端、Centrifugo 与旧设备之间的线协议。实现位于 `internal/rawdevice/envelope.go`、`connection.go`、`manager.go`、`config.go`；以下契约由 `internal/rawdevice/contract_test.go` 的 `TestContract*` 用例以字面量 JSON 做字节级断言。

### 12.1 频道清单

| 频道 | 方向 | 发布方 | 订阅方 | 说明 |
| --- | --- | --- | --- | --- |
| `$device:auth` | 设备 → PHP | Raw Handler（设备首条消息） | PHP 原生客户端 | 所有未认证设备的认证请求 |
| `$connection:{connection_id}:response` | PHP → Raw Handler | PHP（Server API 发布） | Raw Handler（每连接独立订阅） | 认证响应，按 `connection_id` 隔离 |
| `$device:{device_id}:event` | 设备 → PHP | Raw Handler（认证后上行） | PHP 原生客户端 | 业务事件，`device_id` 来自认证结果 |
| `$device:{device_id}:cmd` | PHP → 设备 | PHP（Server API 发布） | Raw Handler（认证成功后订阅） | 下行命令，只投递给该设备当前活跃连接 |

频道名由服务端生成，设备不能指定或订阅；`device_id` 只信任 PHP 认证响应。

### 12.2 Envelope 字段与类型

认证请求（Raw → `$device:auth`）：

```json
{"connection_id":"<uuid>","message_type":1,"payload":<设备原始 JSON>}
```

设备事件（Raw → `$device:{device_id}:event`）：

```json
{"connection_id":"<uuid>","device_id":"394","message_type":1,"payload":<设备原始 JSON>}
```

认证响应（PHP → `$connection:{connection_id}:response`）：

```json
{"connection_id":"<uuid>","success":true,"device_id":"394","message_type":1,"payload":<写回设备的原始 JSON>}
```

命令（PHP → `$device:{device_id}:cmd`）：

```json
{"connection_id":"<uuid>","device_id":"394","message_type":1,"payload":<原样写给设备的 JSON>}
```

| 字段 | 类型 | 方向 | 约束 |
| --- | --- | --- | --- |
| `connection_id` | string | 双向 | Raw 生成的安全随机 UUID；认证响应必须与当前连接一致，否则丢弃并计数；命令中可选，若给出必须等于目标活跃连接 |
| `device_id` | string | 认证响应、事件、命令 | 认证成功后由 PHP 提供，必须匹配 `^[A-Za-z0-9_.-]{1,128}$`；事件中来自 Session；命令中可选，若给出必须等于频道中的设备 ID |
| `success` | bool | 仅认证响应 | 必填；缺失视为非法响应丢弃 |
| `message_type` | int | 双向 | 第一阶段只接受 `1`（文本帧）；其它值一律丢弃 |
| `payload` | JSON | 双向 | 设备业务 JSON，合法 JSON 文本；Raw Handler 不解析、不重排业务字段 |

上游 Envelope 的字段顺序固定为 `connection_id`、`device_id`（如有）、`message_type`、`payload`，`payload` 直接拼接原始字节。PHP 侧应按标准 JSON 解析，不应依赖字段顺序。

### 12.3 Payload 原样规则

- 设备上行：`payload` 与设备发送的帧字节完全一致，保留空白、字段顺序、数字写法（如 `1.0e+3`、`12.50`）、转义形式（如 `\u4e2d`、`\n`、`\"`）与 Unicode。
- 认证响应与命令下行：设备只收到 `payload` 原始字节，绝不收到 Envelope 包装；Raw Handler 不会重新序列化或重排空白。
- 内部 Envelope 只存在于频道消息中。
- 第一阶段仅支持文本 JSON：设备发送 Binary 帧时以 1003 关闭；`payload` 必须是合法 JSON（`json.RawMessage` 语义）。

### 12.4 认证成功与失败

`success=true`：

1. 校验 `connection_id`、`device_id`、`message_type=1`、`payload` 非空且为合法 JSON；
2. 绑定可信 `device_id`，进入 AUTHENTICATED；
3. 订阅 `$device:{device_id}:cmd`；
4. 将 `payload` 原样写回设备，此后设备上行进入 `$device:{device_id}:event`；
5. 同一设备已有旧连接时关闭旧连接，仅当前活跃连接接收命令。

`success=false`：

1. 不绑定 `device_id`（即使响应中携带该字段）、不建立命令订阅、不开放事件频道；
2. 若响应带 `payload`，先原样写回设备，再发送关闭帧（应用关闭码 4001）；
3. 清理该连接的响应频道订阅与连接映射。

非法响应（缺少 `success`、`connection_id` 不匹配、响应发布到错误的连接响应频道、`message_type` 不为 1、`device_id` 非法等）一律丢弃并计数，不改变 Session；认证超时由 `auth_timeout` 关闭连接。

### 12.5 PHP 实时订阅与 Server API

- PHP 实时消费 `$device:auth`、`$device:{device_id}:event` 必须使用 Centrifugo 原生 Client Protocol（WebSocket 客户端）。
- 这两个频道以默认私有前缀 `$` 开头，属于 private 频道，客户端订阅必须携带与频道完全一致的 Subscribe Token；同时需要配置对应命名空间（如 `device`、`connection`）并允许客户端订阅（`allow_subscribe_for_client: true`，匿名场景为 `allow_subscribe_for_anonymous: true`），否则返回 `unknown channel` / `permission denied`。详见 §10 与 `docs/implementation-plan.md` §8.5。
- `phpcent`（Server API HTTP 客户端）只用于发布认证响应、命令以及必要的 `history`/`subscribe` 服务端操作，不能作为实时订阅 SDK。
- 认证响应与命令建议使用 Server API `publish`；发布返回成功只代表 Broker 已接收，不代表设备已收到。

### 12.6 投递语义与重连建议

- 所有频道都是普通 Publication，语义为至多一次（at-most-once）；断线、节点重启或 Redis PUB/SUB 抖动期间的消息可能丢失，不存在重放、ACK、持久化重试或幂等保证。
- 设备断线重连后生成新的 `connection_id`，必须重新认证；断线期间下发的命令不会补发。
- PHP 消费者重连后应重新订阅 `$device:auth` 与相关事件频道；业务侧需按业务键做幂等，重要命令由业务层重试，不能把本链路当作可靠消息队列。
- 同一设备在多个 Centrifugo 节点各有一条连接时，一次命令会到达每个节点上的活跃连接（替换只在单节点内生效），PHP 侧应避免同一设备多节点并行接入或做业务去重。
