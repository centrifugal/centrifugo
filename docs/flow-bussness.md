# Centrifugo raw device 业务链路

> 预览方式：右键本文件 → **Open with Preview Enhanced**（需安装 Markdown Preview Enhanced 扩展）

## 总览

raw device 是一个 **WebSocket over HTTP** 扩展端点，跑在独立路径上，不经过 centrifuge 内置的客户端协议。连接建立后，**首条上行消息即认证请求**，后端通过 broker 回写响应；认证通过后，设备的每条上行消息会带上可信的 `device_id` 发到专属事件通道，服务端的下行命令通过同一 broker 投递回该 device 的当前活动连接。

核心文件集中在 [internal/rawdevice/](../internal/rawdevice/)（27 个 Go 文件），由 [main.go](../main.go#L24) 在 App 构建时注入为 `rawdevice.New()` 扩展。

---

## 扩展注册 {#extension}

- [main()](../main.go#L23) — 入口构造 root cmd 时注入 `Extensions: []app.Extension{rawdevice.New()}`
  - [Extension.Setup()](../internal/rawdevice/extension.go#L38) — **New() 8-phase 中 Setup phase** 被调：校验 config（`validateAggregateChannel` / `validateReservedNamespaces`）→ [newManager()](../internal/rawdevice/manager.go#L83) 建连接池 → [newBrokerDecorator()](../internal/rawdevice/broker.go#L27) 包装 Node.Broker 并把 manager 注册为 publication sink → [newUpgrader()](../internal/rawdevice/ws.go#L20) 建 WS upgrader → [newHandler()](../internal/rawdevice/handler.go#L28) 组 handler（含全局限流 + IP 限流） → [Node.SetBroker()](../internal/rawdevice/extension.go#L70) 替换 broker → 注册 lifecycle.Go/OnStop（关机时 `mgr.closeAll`）
  - [Extension.ExtendMux()](../internal/rawdevice/extension.go#L90) — **Start() MuxExtender phase** 被调：往 external HTTP mux 注册路由 `Path → e.handler`

---

## 连接建立 {#connect}

```
设备 WebSocket 握手
    ↓
handler.ServeHTTP（全局限流 / IP 限流 / origin）
    ↓
manager.reserve（MaxConnections / MaxUnauthenticated）
    ↓
Subscribe(responseChannel)  ← 提前订阅，broker 错误能以 HTTP 状态报告
    ↓
Upgrader.Upgrade → newConnection → manager.add
    ↓
connection.run：go writeLoop + startTimers + ReadMessage 循环
```

- [handler.ServeHTTP()](../internal/rawdevice/handler.go#L41) — HTTP 入口：依次做 **Origin 校验** → **全局连接限流**（tokenBucket `MaxConnectionsPerSecond`）→ **per-IP 限流**（`ipRateLimiter`）→ **manager.reserve**（总量 + 未认证量双阈值）→ 生成 `uuid` 为 `connectionID` → 订阅每连接专属的 `responseChannel`（`connection_response_prefix + connectionID + ":response"`，提前订阅保证 broker 错误可用 HTTP 5xx 通知）→ WS Upgrade → [newConnection()](../internal/rawdevice/connection.go#L62) 构造 → [manager.add()](../internal/rawdevice/manager.go#L132) 入 byConn 表 → **失败路径全部反向 release/unsubscribe**
  - [clientIP()](../internal/rawdevice/handler.go#L105) — IP 提取：可配置 TrustForwardedFor 读 `X-Forwarded-For` 首个 IP，否则拆 `RemoteAddr`
  - [limiter.newTokenBucket()](../internal/rawdevice/limiter.go#L30) — 连接、消息速率限流器实现（无后台 goroutine，按需补 token）
  - [limiter.newIPRateLimiter()](../internal/rawdevice/limiter.go#L81) — per-IP 桶集合（空闲 TTL 扫描 + 容量上限淘汰 oldest）
- [connection.run()](../internal/rawdevice/connection.go#L83) — 单连接主循环：`go writeLoop()` → `startTimers()`（authTimer + idleTimer）→ `SetReadLimit` → 可选 `SetPongHandler` → **for ReadMessage** → `touchIdle()` → [handleFrame()](../internal/rawdevice/connection.go#L119)
  - [writeLoop()](../internal/rawdevice/connection.go#L433) — 唯一写 goroutine：select `writeCh` / `pingC` / `closeCh` / `gracefulCh`，ping 时 [sendPing()](../internal/rawdevice/connection.go#L465) 写 Ping control 并 arm pong timer
  - [startTimers()](../internal/rawdevice/connection.go#L538) — authTimer（AuthTimeout 内没收到后端响应则 [expireAuthentication()](../internal/rawdevice/session.go#L109) → close(AuthTimeout)）+ idleTimer（IdleTimeout 内没收到帧则 close(IdleTimeout)）

### 连接限流与拒绝原因

| 拒绝点 | 关闭原因 | HTTP / WS 状态 | 位置 |
|---|---|---|---|
| Origin 不匹配 | — | 403 | [handler.go#L42](../internal/rawdevice/handler.go#L42) |
| 全局连接速率 | — | 429 | [handler.go#L47](../internal/rawdevice/handler.go#L47) |
| per-IP 速率 | — | 429 | [handler.go#L54](../internal/rawdevice/handler.go#L54) |
| MaxConnections 满 | — | 503 | [manager.go#L101](../internal/rawdevice/manager.go#L101) |
| Upgrade 失败 | — | 底层 HTTP 错误 | [handler.go#L85](../internal/rawdevice/handler.go#L85) |
| manager.add 失败（stopping） | — | upgrade 后回滚 | [handler.go#L93](../internal/rawdevice/handler.go#L93) |

---

## 认证 {#auth}

```
首条 TextMessage
    ↓  session.state = Connected
handleFirstMessage → json.Valid → markAuthenticating
    ↓
encodeUpstream("auth") → Publish(auth_channel)
    ↓  broker
后端服务处理，Publish 到 responseChannel(connID)
    ↓  brokerDecorator.handlerProxy
manager.Dispatch → dispatchAuthResponse
    ↓
connection.handleAuthResponse
    ├── success=false  → rejectAuthentication → writeAuthPayload → closeAfterWrite(AuthFailed)
    └── success=true   → completeAuth(deviceID)
                           → subscribeCommandChannel(deviceEventPrefix + deviceID + cmdSuffix)
                           → manager.bindDevice → stopAuthTimer → enqueue(success payload)
                           → 若同 device 已有活动连接 → old.close(Replaced)
```

- [session.markAuthenticating()](../internal/rawdevice/session.go#L60) — 只允许从 `Connected → Authenticating`，重复首消息被静默丢弃
- [connection.handleFirstMessage()](../internal/rawdevice/connection.go#L166) — 认证请求构建：`json.Valid` 不通过直接 close(InvalidEnvelope) → [newEventID()](../internal/rawdevice/envelope.go#L24) 生成 v7 UUID → [encodeUpstream()](../internal/rawdevice/envelope.go#L35) 拼 Envelope（`connection_id + device_id="auth" + payload`，payload **原样追加** 避免 json.Marshal 转义 HTML）→ `publisher.Publish(auth_channel, envelope)`
- [broker.handlerProxy.HandlePublication()](../internal/rawdevice/broker.go#L164) — **broker 所有 publication 的拦截点**：先 `sink.Dispatch(channel, pub.Data)` 给 rawdevice manager，再转给 node handler
- [manager.Dispatch()](../internal/rawdevice/manager.go#L300) — 分发逻辑：`ConnectionResponsePrefix` 开头 → [dispatchAuthResponse()](../internal/rawdevice/manager.go#L310)；能反解出 deviceID（`EventChannelPrefix + * + CommandChannelSuffix`）→ [dispatchCommand()](../internal/rawdevice/manager.go#L330)；其余忽略
- [manager.dispatchAuthResponse()](../internal/rawdevice/manager.go#L310) — [decodeAuthResponse()](../internal/rawdevice/envelope.go#L89)（要求 `connection_id` 非空 + `success` 字段存在）→ `mgr.get(env.ConnectionID)` 查连接 → `connection.handleAuthResponse(env)`
- [connection.handleAuthResponse()](../internal/rawdevice/connection.go#L242) — 认证核心：
  - **失败分支**：`success=false` → [session.rejectAuthentication()](../internal/rawdevice/session.go#L96)（只允许 Authenticating → Rejected，防重复响应）→ [writeAuthPayload()](../internal/rawdevice/connection.go#L387) 排队响应体 → `closeAfterWrite(AuthFailed)`（优雅关，先 flush 写队列再发 close frame）
  - **成功分支**：校验 `device_id` 正则（`^[A-Za-z0-9_.-]{1,128}$`，见 [config.go#L15](../internal/rawdevice/config.go#L15)）+ `message_type == TextMessage` + `payload ≤ MaxMessageSize` → [session.completeAuth()](../internal/rawdevice/session.go#L83) 抢到 Authenticating → Authenticated 转移（**转移必须在 broker 订阅前**，防并发重复响应）→ [subscribeCommandChannel()](../internal/rawdevice/connection.go#L346)（`EventChannelPrefix + deviceID + CommandChannelSuffix`）→ [manager.bindDevice()](../internal/rawdevice/manager.go#L163) 把自己设为 device 当前活动连接，返回旧连接指针（若有则 `old.close(Replaced)`）→ `stopAuthTimer` → 原子计数 `authSuccess++` → `enqueue(success payload)` 回写设备

### Session 状态机 {#session}

```
Connected ──markAuthenticating()──▶ Authenticating
    │                                    │
    │                                    ├── rejectAuthentication() ──▶ Rejected ──▶ Closed
    │                                    ├── completeAuth(deviceID) ───▶ Authenticated
    │                                    └── expireAuthentication() ──▶ Closed（AuthTimeout）
    └── expireAuthentication() ──────▶ Closed（AuthTimeout 或 IdleTimeout）
Authenticated ──close()/cleanup() ──▶ Closed
```

| 状态 | 含义 | 上行处理 |
|---|---|---|
| `Connected` | WS 刚建立，等首消息 | 唯一合法态，`handleFirstMessage` |
| `Authenticating` | 已发认证请求，等后端响应 | **中间消息被丢弃**（`mgr.counters.droppedMessages++`） |
| `Authenticated` | 绑定可信 device_id，可业务收发 | `handleAuthenticatedMessage` |
| `Rejected` | 后端拒绝 | 不再读业务消息，写队列 flush 后 close |
| `Closed` | 终态 | — |

---

## 上行消息（设备发 → broker）{#upstream}

```
认证后 TextMessage
    ↓  session.state = Authenticated
handleAuthenticatedMessage → json.Valid
    ↓
newEventID → encodeUpstream(deviceID)
    ↓
Publish(eventChannel)        ← device 专属事件通道
Publish(aggregateChannel?)  ← 可选，全局广播
```

- [connection.handleAuthenticatedMessage()](../internal/rawdevice/connection.go#L200) — 业务上行入口：从 session 取可信 `deviceID`（**设备自身报的 ID 不被信任，只走后端认证下发**）→ `json.Valid` 校验 → [newEventID()](../internal/rawdevice/envelope.go#L24) → [encodeUpstream()](../internal/rawdevice/envelope.go#L35)（`connection_id + device_id + event_id + payload`）→ Publish 到 [config.eventChannel()](../internal/rawdevice/config.go#L175)（`EventChannelPrefix + deviceID + ":event"`）→ **若配置了 aggregateChannel**（需是 private channel，见 [validateAggregateChannel()](../internal/rawdevice/extension.go#L107)）→ 额外 Publish 一份

### 上行消息限流

[handleFrame()](../internal/rawdevice/connection.go#L140) 在 session 路由前统一跑 `msgLimiter.Allow()`——认证请求和认证后消息**共享同一个** per-connection token bucket（`MaxUpstreamMessagesPerSecond` / `MaxUpstreamMessageBurst`），超限 close(MessageRateLimit)。

---

## 下行消息（broker → 设备）{#downstream}

```
后端 Publish commandChannel(deviceID)
    ↓  brokerDecorator 引用计数 → handlerProxy 拦截
manager.Dispatch → commandChannelDevice 匹配 → dispatchCommand
    ↓
decodeCommandEnvelope → 校验 deviceID / messageType / payloadSize
    ↓
manager.deviceConnection(deviceID) → connection.deliverCommand
    ↓
enqueue → writeCh → writeLoop.select → writePayload → ws.WriteMessage(TextMessage)
```

- [manager.dispatchCommand()](../internal/rawdevice/manager.go#L330) — 命令分发：[decodeCommandEnvelope()](../internal/rawdevice/envelope.go#L105)（要求 `payload` 非空，`connection_id` 可选）→ 校验 `device_id == 通道反解` / `message_type ∈ TextMessage` / `payload ≤ MaxMessageSize` → [manager.deviceConnection()](../internal/rawdevice/manager.go#L153) 取当前活动连接（**仅本 node 上的连接**，共享 broker 场景下设备可能在其他 node）→ `connection.deliverCommand(env)`
- [connection.deliverCommand()](../internal/rawdevice/connection.go#L406) → 直接走 `enqueue`
- [connection.enqueue()](../internal/rawdevice/connection.go#L412) — **非阻塞写入**：先检查 closeCh/gracefulCh 已触发则返回 false → 选 writeCh：满了 → close(WriteQueueFull) 并记 slow consumer metrics
- [connection.writePayload()](../internal/rawdevice/connection.go#L507) — `WriteTimeout` 后 ws.WriteMessage(TextMessage)，写失败 close(WriteError) 并 Close WS

### Broker 订阅引用计数

[brokerDecorator.Subscribe()](../internal/rawdevice/broker.go#L54) / [Unsubscribe()](../internal/rawdevice/broker.go#L79) 做引用计数：多个 rawdevice 连接可能订阅同个 command channel（同一 device 在多 node 上），只有 ref 从 0→1 或 1→0 时才调 underlying broker。

### 命令丢弃原因（全部计数到 `commandsDropped`）

| 原因 | 检查点 |
|---|---|
| envelope 格式错误 | `decodeCommandEnvelope` 失败 |
| device_id 不匹配 | env.DeviceID ≠ 通道反解 |
| message_type 不支持 | 非 TextMessage |
| 本 node 上无活动连接 | `deviceConnection` 返回 nil（**非错误**——设备可能在其他 node） |
| connection_id 不匹配 | env.ConnectionID 存在但 ≠ 当前 |
| payload 过大 | > MaxMessageSize |
| 投递失败 | enqueue 返回 false（写队列满 / 连接已关） |

---

## 关闭与清理 {#shutdown}

```
close(reason)            closeAfterWrite(reason) —— 优雅关，先 flush writeCh
    │                          │
close(closeCh)             close(gracefulCh)
    ↓                          ↓
writeLoop 选 closeCh       writeLoop 选 gracefulCh
    ↓                          ↓
finishWriter              drainAndFinish → finishWriter
WriteControl(Close)       WriteControl(Close)
ws.Close()                ws.Close()
    │                          │
run() defer cleanup()
    ↓
releaseCommandSubscription  ← authMu 保护，防并发 late auth response 再订阅
manager.remove → unbindDevice(pointer compare，防旧连接误删新连接)
Unsubscribe(responseChannel)
session.markClosed
stopTimers
```

- [connection.close()](../internal/rawdevice/connection.go#L590) — **立即关**：写 closeCh，丢弃写队列，closeOnce 保证只发一次 close frame
- [connection.closeAfterWrite()](../internal/rawdevice/connection.go#L601) — **优雅关**：写 gracefulCh，writeLoop 先 drain writeCh 再发 close frame（认证失败时必须用，保证设备收到 payload）
- [connection.cleanup()](../internal/rawdevice/connection.go#L621) — run() defer 入口：`close()` → 等 writerDone（有 `WriteTimeout + 1s` 兜底，超时强关 WS）→ [releaseCommandSubscription()](../internal/rawdevice/connection.go#L364)（authMu 保护 `cleaned` 标记，late auth response 看到后不会再订阅）→ [manager.remove()](../internal/rawdevice/manager.go#L214)（**pointer compare unbindDevice**，旧连接 cleanup 不会误删新连接的 byDevice 映射）→ Unsubscribe(responseChannel) → `session.markClosed` → `stopTimers` → close(done)
- [manager.closeAll()](../internal/rawdevice/manager.go#L237) — 扩展 OnStop 回调：`stopping=true` → 遍历 byConn 调 `c.close(Shutdown)`
- [manager.waitEmpty()](../internal/rawdevice/manager.go#L252) — OnStop 第二阶段：轮询 `m.total == 0`，超时返回 ctx.Err()

### Close Code 映射（RFC 6455 private 4000-4999）

| reason | WS close code | 来源 |
|---|---|---|
| Replaced | 4000 | 同 device 重连，旧连接被替换 |
| AuthFailed | 4001 | 后端拒绝认证 |
| InvalidAuthResponse | 4002 | 后端返回格式错误 |
| Normal / Shutdown | 1000 | 正常 / App 关机 |
| BinaryFrame | 1003 | 只接受 TextMessage |
| MessageTooBig | 1009 | 超过 MaxMessageSize |
| AuthTimeout / IdleTimeout / WriteQueueFull / MessageRateLimit / PongTimeout | 1008 | PolicyViolation |

---

## 通道命名规则 {#channels}

由 [Config](../internal/rawdevice/config.go#L24) 字段拼出，**device_id 被严格校验**（`^[A-Za-z0-9_.-]{1,128}$`）防命名逃逸。

| 通道 | 格式 | 用途 | 构造函数 |
|---|---|---|---|
| auth_channel | 固定（配） | 设备首消息 → 后端认证 | `Publish(AuthChannel)` |
| responseChannel | `ConnectionResponsePrefix + connID + ":response"` | 后端 → 某连接的认证响应 | [responseChannel()](../internal/rawdevice/config.go#L169) |
| eventChannel | `EventChannelPrefix + deviceID + ":event"` | 设备认证后上行业务事件 | [eventChannel()](../internal/rawdevice/config.go#L175) |
| commandChannel | `EventChannelPrefix + deviceID + CommandChannelSuffix` | 后端 → 某 device 的下行命令 | [commandChannel()](../internal/rawdevice/config.go#L180) |
| aggregateChannel | 固定（配，需 private channel） | 可选，全局广播 | [extension.validateAggregateChannel()](../internal/rawdevice/extension.go#L107) |

反解：[commandChannelDevice()](../internal/rawdevice/config.go#L186) 用 prefix+suffix 匹配，`Dispatch()` 靠此区分 command channel 和 event channel。

---

## Envelope 编解码 {#envelope}

- [Envelope](../internal/rawdevice/envelope.go#L13) — JSON schema：

```jsonc
{
  "event_id":      "...v7 uuid...",   // 上行业务消息由 server 生成；认证请求 / 命令无此字段
  "connection_id": "...uuid...",       // server 生成，必填
  "device_id":     "...",              // 认证请求固定为 "auth"；命令可选
  "message_type":  1,                  // = websocket.TextMessage，当前只支持 Text
  "payload":       {...},              // 业务数据，原样透传（不被 json.Marshal 转义）
  "success":       true/false          // 仅认证响应存在
}
```

- [encodeUpstream()](../internal/rawdevice/envelope.go#L35) — **手动拼 JSON**，`payload` bytes 直接追加到 `{...,"payload":` 后，避免 `json.RawMessage` 被 re-compact / HTML escape
- [decodeAuthResponse()](../internal/rawdevice/envelope.go#L89) — 要求 `connection_id` + `success` 必填（`payload` 可空，认证失败允许无响应体）
- [decodeCommandEnvelope()](../internal/rawdevice/envelope.go#L105) — 要求 `payload` 必填（`connection_id` 可选，给后端选择用）

---

## 关键跳转索引

| 目的 | 点击（直接跳行） |
|---|---|
| 看扩展入口 / 启动装配 | [extension.go Setup @ 38](../internal/rawdevice/extension.go#L38) / [ExtendMux @ 90](../internal/rawdevice/extension.go#L90) |
| 看 HTTP / WS 连接入口 | [handler.go ServeHTTP @ 41](../internal/rawdevice/handler.go#L41) |
| 看连接读循环 / 帧路由 | [connection.go run @ 83](../internal/rawdevice/connection.go#L83) / [handleFrame @ 119](../internal/rawdevice/connection.go#L119) |
| 看 Session 状态机 | [session.go markAuthenticating @ 60](../internal/rawdevice/session.go#L60) / [completeAuth @ 83](../internal/rawdevice/session.go#L83) / [rejectAuthentication @ 96](../internal/rawdevice/session.go#L96) |
| 看认证请求构建 | [connection.go handleFirstMessage @ 166](../internal/rawdevice/connection.go#L166) |
| 看认证响应应用 | [connection.go handleAuthResponse @ 242](../internal/rawdevice/connection.go#L242) |
| 看上游业务消息发送 | [connection.go handleAuthenticatedMessage @ 200](../internal/rawdevice/connection.go#L200) |
| 看命令下行分发 | [manager.go dispatchCommand @ 330](../internal/rawdevice/manager.go#L330) |
| 看 broker 拦截点 | [broker.go handlerProxy.HandlePublication @ 164](../internal/rawdevice/broker.go#L164) |
| 看 manager 连接池 | [manager.go reserve @ 95](../internal/rawdevice/manager.go#L95) / [bindDevice @ 163](../internal/rawdevice/manager.go#L163) / [Dispatch @ 300](../internal/rawdevice/manager.go#L300) |
| 看 Envelope 编解码 | [envelope.go encodeUpstream @ 35](../internal/rawdevice/envelope.go#L35) / [decodeAuthResponse @ 89](../internal/rawdevice/envelope.go#L89) / [decodeCommandEnvelope @ 105](../internal/rawdevice/envelope.go#L105) |
| 看通道命名 / 反解 | [config.go responseChannel @ 169](../internal/rawdevice/config.go#L169) / [eventChannel @ 175](../internal/rawdevice/config.go#L175) / [commandChannelDevice @ 186](../internal/rawdevice/config.go#L186) |
| 看连接关闭 / 清理 | [connection.go close @ 590](../internal/rawdevice/connection.go#L590) / [closeAfterWrite @ 601](../internal/rawdevice/connection.go#L601) / [cleanup @ 621](../internal/rawdevice/connection.go#L621) |
| 看限流实现 | [limiter.go tokenBucket.Allow @ 46](../internal/rawdevice/limiter.go#L46) / [ipRateLimiter.Allow @ 93](../internal/rawdevice/limiter.go#L93) |
| 改 close code 映射 | [ws.go closeCodeFor @ 28](../internal/rawdevice/ws.go#L28) |
