## 一、入口与装配

- [main.go](file:///e:/code/github/centrifugo/main.go#L23-L27) 把 `rawdevice.New()` 注册为 App 扩展；默认不启用时扩展完全 no-op。
- `Setup` 阶段（`node.Run` 之前）读取 `raw_device` 配置，用 `newBrokerDecorator` 包装原 Broker 并 `c.Node.SetBroker(decorator)`，同时注册关闭生命周期钩子 —— [extension.go](file:///e:/code/github/centrifugo/internal/rawdevice/extension.go#L37-L83)。
- `Start` 阶段通过 `ExtendMux` 把 `/socket` 挂到 external 端口，`ChainNone` 绕开原生中间件 —— [extension.go](file:///e:/code/github/centrifugo/internal/rawdevice/extension.go#L86-L98)。
- App 侧仅做了最小改动：`Components` 新增 `Broker` 字段，`configureEngines` 保存原始 broker —— [engine.go](file:///e:/code/github/centrifugo/internal/app/engine.go#L165-L168)、[app.go](file:///e:/code/github/centrifugo/internal/app/app.go#L533-L540)。

## 二、连接建立

`handler.ServeHTTP` 的处理顺序 —— [handler.go](file:///e:/code/github/centrifugo/internal/rawdevice/handler.go#L41-L100)：

1. Origin 校验 → 全局限流 → 单 IP 限流（`tokenBucket` / `ipRateLimiter`，[limiter.go](file:///e:/code/github/centrifugo/internal/rawdevice/limiter.go)）。
2. `mgr.reserve()` 同时检查总连接数与未认证连接数。
3. `uuid.NewRandom()` 生成服务端 `connection_id`，并算出 `$connection:{id}:response`。
4. **先订阅响应频道再 Upgrade**，这样 broker 订阅失败仍能返回 HTTP 错误。
5. `upgrader.Upgrade` → `newConnection` → `mgr.add` → `conn.run()`。

`connection.run` 内是单读循环 + 独立写协程结构 —— [connection.go](file:///e:/code/github/centrifugo/internal/rawdevice/connection.go#L83-L109)：设置 `ReadLimit`、Pong handler、读超时；只有 `writeLoop` 写数据帧，`close` 只关信号通道。

## 三、认证链路

1. **首帧即认证**：`handleFrame` 按 session 状态分流，`sessionStateConnected` 进入 `handleFirstMessage` —— [connection.go](file:///e:/code/github/centrifugo/internal/rawdevice/connection.go#L119-L174)。只校验 JSON 合法性，不解析 `action`，随后 `markAuthenticating` 并发布到 `$device:auth`。
2. **上行 Envelope**：`encodeUpstream` 手写 JSON，`payload` 原字节拼接、不重新编码 —— [envelope.go](file:///e:/code/github/centrifugo/internal/rawdevice/envelope.go#L22-L36)。认证请求无 `device_id`。
3. **PHP 回包**：PHP 发布到 `$connection:{id}:response`。Broker 事件先到装饰器的 `handlerProxy.HandlePublication`，先 `sink.Dispatch` 给 manager，再转交 Node —— [broker.go](file:///e:/code/github/centrifugo/internal/rawdevice/broker.go#L164-L173)。
4. **响应隔离**：`manager.Dispatch` 按频道前缀分流，`dispatchAuthResponse` 解码后按 `connection_id` 查连接并二次校验频道匹配 —— [manager.go](file:///e:/code/github/centrifugo/internal/rawdevice/manager.go#L293-L317)。
5. **状态推进**：`connection.handleAuthResponse` —— [connection.go](file:///e:/code/github/centrifugo/internal/rawdevice/connection.go#L201-L300)，依次校验：
   - `success` 缺失 / 失败 → `rejectAuthentication`，写回 payload 后 `closeAfterWrite(4001)`；
   - 成功但 `device_id` 非法、`message_type` 非文本、payload 超限 → 拒绝；
   - `completeAuth` 抢占状态（防重复响应）→ 订阅 `$device:{id}:cmd` → `bindDevice` → 停认证定时器 → 计数 → 替换同设备旧连接（关闭码 4000）→ `enqueue(payload)` 原样写回。
6. **失败/超时**：`authTimer` 到期调用 `expireAuthentication` 并关闭；`Authenticating` 期间收到的消息直接丢弃计数 —— [session.go](file:///e:/code/github/centrifugo/internal/rawdevice/session.go#L60-L117)。

关键细节：`payload` 用 `json.RawMessage`，写回时只取 `[]byte(env.Payload)`，Handler 不拼任何业务 JSON。

## 四、上行消息

认证后 `handleAuthenticatedMessage` —— [connection.go](file:///e:/code/github/centrifugo/internal/rawdevice/connection.go#L178-L196)：从 Session 取**受信任**的 `device_id`（不读设备自报字段），重新拼 Envelope 发布到 `$device:{device_id}:event`。PHP 侧用原生 Client Protocol 订阅该频道消费。

## 五、下行命令

1. PHP 用 Server API 发布到 `$device:{device_id}:cmd`。
2. 装饰器 `Dispatch` → `manager.dispatchCommand` —— [manager.go](file:///e:/code/github/centrifugo/internal/rawdevice/manager.go#L319-L358)：解码命令 Envelope，校验 `device_id` 与频道一致、`message_type` 为文本、`connection_id`（若带）匹配当前活跃连接、payload 不超限。
3. `deliverCommand` → 非阻塞 `enqueue` 到有界 `writeCh`；队列满则关闭慢消费者。
4. `writeLoop` 取队列 → `writePayload` 以 `TextMessage` 写回原始 payload —— [connection.go](file:///e:/code/github/centrifugo/internal/rawdevice/connection.go#L392-L495)。

## 六、频道与配置

由 [config.go](file:///e:/code/github/centrifugo/internal/rawdevice/config.go#L156-L185) 统一生成，均可在 `raw_device` 配置覆盖：

- 认证请求：`$device:auth`
- 认证响应：`$connection:{connection_id}:response`
- 上行事件：`$device:{device_id}:event`
- 下行命令：`$device:{device_id}:cmd`

默认关闭；配置项与校验在 [types.go](file:///e:/code/github/centrifugo/internal/configtypes/types.go#L109-L135) 和 [validate.go](file:///e:/code/github/centrifugo/internal/config/validate.go#L202-L286)。

## 七、并发、清理与可观测性

- `session` 用互斥锁保证状态迁移；`close` 用 `sync.Once`；写队列单写者。
- 清理 `cleanup` —— [connection.go](file:///e:/code/github/centrifugo/internal/rawdevice/connection.go#L580-L600)：先关连接、等 writer、释放命令订阅、`mgr.remove`、退订响应频道、标记 session closed。
- `manager` 用指针比较避免旧连接误删新连接（`unbindDeviceLocked` / `bindDevice`）—— [manager.go](file:///e:/code/github/centrifugo/internal/rawdevice/manager.go#L158-L192)。
- 关闭时 `closeAll(closeReasonShutdown)` + `waitEmpty`。
- 指标通过 [metrics.go](file:///e:/code/github/centrifugo/internal/rawdevice/metrics.go) 接入 Prometheus，nil 安全。

## 需要注意的两点

1. `MaxConnectionsPerDevice` 在 [config.go](file:///e:/code/github/centrifugo/internal/rawdevice/config.go#L130-L153) 被解析和校验，但 `manager` 的准入路径（`reserve`/`bindDevice`）**没有实际执行该限制**；当前同设备多连接由“新连接替换旧连接”策略兜底。
2. 第一阶段只接受文本帧：`frameTypeForMessageType` 仅放行 `TextMessage`，Binary 帧直接关闭 —— [ws.go](file:///e:/code/github/centrifugo/internal/rawdevice/ws.go#L61-L68)。