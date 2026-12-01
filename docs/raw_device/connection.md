这次我会以 `youyunyouyu/centrifugo` 仓库的 `dev` 分支为准，重点追踪你之前确定的设备接入方案：

**设备通过&#x20;**`raw_device`**&#x20;建立 WebSocket 连接，使用&#x20;**`/stocket`**&#x20;接入，由 Centrifugo 完成设备认证、授权，以及上下行 JSON 消息转发。**

我会把整个过程拆成四条链路：

1. **连接链路**：设备如何找到 `/stocket`，如何完成 WebSocket 握手。
2. **认证链路**：设备身份如何识别，凭证如何校验，认证成功后保存了什么信息。
3. **授权链路**：设备是否能发布消息、订阅频道，以及如何限制设备可操作的 Channel。
4. **消息链路**：设备上行消息如何发布，服务端下行消息如何推送，消息如何到达指定设备。

特别区分 HTTP 握手认证、WebSocket 连接后的业务认证，以及消息发布时的权限检查，避免把这几个阶段混为一谈。

## **一、先确认本次分析的代码版本**

**dev 分支最新实现**

已定位

## **d0ad748**

`d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0`

feat: 新增原始 WebSocket 设备支持功能

源码：2026-11-28 本次分析所定位的 dev 分支提交

[查看完整 Commit](https://github.com/youyunyouyu/centrifugo/commit/d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0?utm_source=chatgpt.com)

先纠正一个路径名称：代码默认注册的是 `/socket`，不是 `/stocket`。

本次新增的核心代码位于：

| 文件                                 | 主要职责                  |
| ---------------------------------- | --------------------- |
| `internal/rawdevice/extension.go`  | 扩展注册、初始化、生命周期         |
| `internal/rawdevice/handler.go`    | HTTP 请求及 WebSocket 握手 |
| `internal/rawdevice/connection.go` | 设备连接、认证状态、上下行消息       |
| `internal/rawdevice/session.go`    | 设备连接状态机               |
| `internal/rawdevice/manager.go`    | 连接管理、设备映射、消息分发        |
| `internal/rawdevice/broker.go`     | Broker 装饰器、订阅及消息拦截    |
| `internal/rawdevice/envelope.go`   | 内部消息 Envelope 编解码     |
| `internal/rawdevice/config.go`     | 配置及频道名称生成             |

## **二、整体架构：设备与 PHP 如何通信**

先理解一个最重要的设计：

**设备不直接使用 Centrifugo 的 Client Protocol，而是使用普通 WebSocket。**

设备与 Centrifugo 之间传递的仍然是原来的业务 JSON。Centrifugo 在内部负责认证协调、消息路由和频道转发。

[WebSockets, Server-Sent Events, and Long Polling: Choosing the Right Real-Time Communication Pattern | CloudRPS](https://images.openai.com/static-rsc-4/M5Z4YYEF8cR13L-fJ7jKZKehIJWrRLnLvbpG59TkVML1IU4iwOox1pjq6Rz2bjPhXHPsDTEqccuC4qSiiDWRjFZxfK0gOcBzYQ2D0bOCiJF3uuQbRN2KcAg83frUVpENsKvLUhQI0RfGRDGQfow5_VOH08Li512Boc62yhwEILo?purpose=inline)

[cloudrps.com](https://cloudrps.com/blog/websockets-sse-long-polling-explained/?utm_source=chatgpt.com)

实际架构如下：

**无人售货机设备**

原始 WebSocket JSON 协议，不需要升级

**WebSocket /socket**

**Centrifugo Raw Device Handler**

- HTTP Upgrade
- Connection / Session
- 身份认证协调
- 原始消息转发
- 连接管理

Broker Decorator 拦截 Publication

**Centrifugo Broker / Redis**

负责频道订阅、跨节点消息分发

**PHP EasySwoole**

认证、业务处理、命令发布

**React 管理后台**

继续使用原生 Centrifugo 协议

这里有两个不同的通信体系：

- 设备：Raw WebSocket → Raw Device Handler。
- PHP / React：Centrifugo 原生 Client Protocol 或 Server API。

它们共用 Centrifugo 的 Broker 和频道体系，但不共用设备连接协议。

## **三、第一条链路：设备建立 WebSocket 连接**

从程序入口开始追踪。

### **1. 注册 Raw Device 扩展**

`main.go`：

```
root := app.Centrifugo(app.Options{
    Extensions: []app.Extension{rawdevice.New()},
})
```

这里将 Raw Device 作为 Centrifugo 的 Extension 注册。

这样做的好处是：

- 不需要修改原生 WebSocket Handler。
- 不需要改变 React 客户端。
- Raw Device 可以独立管理连接。
- 可以接入 App 的生命周期管理。

### **2. Extension 初始化**

`internal/rawdevice/extension.go`：

核心执行顺序：

```
Extension.Setup()
    │
    ├── 读取 RawDevice 配置
    │
    ├── 判断 raw_device.enabled
    │
    ├── configFromTypes()
    │
    ├── validateReservedNamespaces()
    │
    ├── 创建 Origin 检查器
    │
    ├── newManager()
    │
    ├── newBrokerDecorator()
    │
    ├── c.Node.SetBroker(decorator)
    │
    ├── newHandler()
    │
    └── 注册关闭生命周期
```

这里有个关键点：

```
c.Node.SetBroker(decorator)
```

它将 Centrifugo 原来的 Broker 包装起来。

这个设计后面会详细解释，因为它解决了 Raw Handler 如何接收频道消息的问题。

### **3. 注册&#x20;**`/socket`**&#x20;路由**

`Extension.ExtendMux()`：

```
m.AddRoute(app.Route{
    Name:    "raw_device",
    Port:    app.PortExternal,
    Pattern: e.cfg.Path,
    Chain:   app.ChainNone,
    Handler: e.handler,
})
```

默认路径：

```
/socket
```

因此设备连接地址为：

```
wss://你的域名/socket
```

这里使用 `PortExternal`，也就是外部 HTTP 服务。

### **4. HTTP Upgrade 和连接初始化**

`internal/rawdevice/handler.go` 的 `ServeHTTP()` 是连接入口。

执行顺序：

```
设备发起 HTTP 请求
    │
    ▼
检查 Origin
    │
    ▼
检查全局连接速率
    │
    ▼
检查 IP 连接速率
    │
    ▼
manager.reserve()
    │
    ▼
uuid.NewRandom()
    │
    ▼
生成 connection_id
    │
    ▼
订阅认证响应频道
    │
    ▼
WebSocket Upgrade
    │
    ▼
newConnection()
    │
    ▼
manager.add()
    │
    ▼
connection.run()
```

特别注意：**先订阅认证响应频道，再执行 WebSocket Upgrade。**

这样可以保证连接一旦升级成功，就已经准备好接收 PHP 返回的认证结果。

每个连接都会生成一个随机 UUID：

```
connection_id = 7fxxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx
```

这个 ID 是服务端生成的，不允许设备自行指定。

它的主要作用是隔离同时发生的认证请求。

## **四、第二条链路：设备认证**

这是整个设计最重要的一部分。

代码并没有直接在 WebSocket 握手时验证设备账号密码，而是采用：

**设备发送认证消息 → Centrifugo 转发给 PHP → PHP 验证 → PHP 返回认证结果 → Centrifugo 绑定设备身份。**

### **1. 连接状态机**

`internal/rawdevice/session.go`：

**CONNECTED**

WebSocket 已建立

收到设备第一条消息

**AUTHENTICATING**

等待 PHP 认证响应

**AUTHENTICATED**

绑定可信 device_id

**REJECTED**

认证失败并关闭

**CLOSED**

连接关闭、资源清理

状态切换由 `session` 中的方法控制：

- `markAuthenticating()`
- `completeAuth()`
- `rejectAuthentication()`
- `expireAuthentication()`
- `markClosed()`

并通过 Mutex 保证并发安全。

### **2. 设备发送第一条认证消息**

设备不需要改变原来的 JSON 格式。

例如：

```
{
  "action": "login",
  "device_id": "394",
  "token": "device-token"
}
```

注意：这里的 JSON 只是示例，实际设备原始认证报文由你们现有协议决定。

对应代码：

`connection.handleFirstMessage()`。

主要处理：

1. 检查 JSON 是否合法。
2. 将状态从 CONNECTED 改为 AUTHENTICATING。
3. 调用 `encodeUpstream()` 包装内部消息。
4. 发布到认证频道。

认证频道：

```
$device:auth
```

### **3. Centrifugo 转发给 PHP**

PHP 需要使用 Centrifugo 原生 Client Protocol 建立连接，并订阅：

```
$device:auth
```

PHP 收到的是内部 Envelope，而不是设备原始 JSON。

例如：

```
{
  "connection_id": "7fxxxxxxxx-xxxx",
  "message_type": 1,
  "payload": {
    "action": "login",
    "device_id": "394",
    "token": "device-token"
  }
}
```

字段说明：

| 字段            | 用途                |
| ------------- | ----------------- |
| connection_id | 当前设备连接的唯一 ID      |
| message_type  | 原始 WebSocket 消息类型 |
| payload       | 设备原始业务 JSON       |

PHP 从 `payload` 中读取设备认证信息，执行原来的业务认证逻辑。

### **4. PHP 返回认证结果**

认证响应不能直接返回给某个设备的 WebSocket 地址，而是发布到该设备连接专属的频道：

```
$connection:{connection_id}:response
```

例如：

```
$connection:7fxxxxxxxx-xxxx:response
```

认证成功的 Envelope：

```
{
  "connection_id": "7fxxxxxxxx-xxxx",
  "success": true,
  "device_id": "394",
  "message_type": 1,
  "payload": {
    "code": 200,
    "message": "登录成功"
  }
}
```

这里有一个非常重要的安全设计：

**device_id 必须由 PHP 认证成功后返回，不能信任设备自己提交的 device_id。**

设备提交的 ID 只是认证凭据中的业务数据，不是 Centrifugo 绑定连接身份的依据。

### **5. Centrifugo 接收认证响应**

对应：

```
manager.Dispatch()
    │
    ▼
dispatchAuthResponse()
    │
    ▼
decodeAuthResponse()
    │
    ▼
根据 connection_id 找到连接
    │
    ▼
connection.handleAuthResponse()
```

随后：

- 验证连接 ID。
- 验证当前状态是否仍为 AUTHENTICATING。
- 检查 PHP 返回的 device_id。
- 检查 message_type。
- 绑定可信设备身份。
- 建立设备命令频道订阅。
- 写回认证响应。

如果认证失败：

- 不绑定 device_id。
- 不订阅命令频道。
- 写回 PHP 提供的失败 Payload（如果有）。
- 关闭连接。

如果超时，默认 `auth_timeout` 为 10 秒。

### **6. 认证成功后的身份绑定**

成功后执行：

```
old, bound := c.mgr.bindDevice(deviceID, c)
```

manager 中有两个核心映射：

```
byConn map[string]*connection

byDevice map[string]*connection
```

分别表示：

| 映射       | 作用                 |
| -------- | ------------------ |
| byConn   | connection_id → 连接 |
| byDevice | device_id → 当前活跃连接 |

新连接认证成功后，如果同一设备已有旧连接，会关闭旧连接。

这就是代码实现的：

**同设备新连接替换旧连接策略。**

## **五、第三条链路：设备认证成功后的上行消息**

认证成功后，设备继续发送原来的 JSON，不需要知道 Centrifugo 内部频道。

例如设备发送：

```
{
  "action": "heartbeat",
  "temperature": 25,
  "status": 1
}
```

对应代码：

`connection.handleAuthenticatedMessage()`。

处理过程：

```
设备发送 JSON
    │
    ▼
connection.handleFrame()
    │
    ▼
判断 Session 状态
    │
    ▼
AUTHENTICATED
    │
    ▼
读取 session.deviceID()
    │
    ▼
encodeUpstream()
    │
    ▼
Node.Publish()
    │
    ▼
$device:394:event
    │
    ▼
Broker / Redis
    │
    ▼
PHP 订阅者收到消息
```

PHP 需要订阅：

```
$device:394:event
```

收到的消息：

```
{
  "event_id": "0193xxxxxxxxxxxxxxxxxxxxxxxxxxxx",
  "connection_id": "7fxxxxxxxx-xxxx",
  "device_id": "394",
  "message_type": 1,
  "payload": {
    "action": "heartbeat",
    "temperature": 25,
    "status": 1
  }
}
```

其中 `event_id` 由服务端生成，是 UUIDv7，用于唯一标识这条已认证业务消息。

- 每条已认证业务消息都会生成唯一 `event_id`，不读取设备 `payload` 中的任何 ID。
- 设备专属频道消息只是**新增** `event_id` 字段，`connection_id`/`device_id`/`message_type`/`payload` 的语义与原始 `payload` 字节均保持不变；消费方应按 JSON 解析，不能依赖字段顺序。
- 认证请求、认证响应、下行命令 Envelope 不包含 `event_id`。

### **一个非常值得注意的实现细节：原始 JSON 不会被重新序列化**

`internal/rawdevice/envelope.go` 中的 `encodeUpstream()` 没有简单地使用：

```
json.Marshal(envelope)
```

而是手动拼接 JSON：

```
buf = append(buf, `,"payload":`...)
buf = append(buf, payload...)
```

这是为了避免 `encoding/json` 对 `json.RawMessage` 进行压缩和转义等处理。

因此设备发送的业务 Payload 可以保留：

- JSON 字段顺序。
- 原始空格。
- 数字表示形式。
- 字符串转义形式。

这对不能升级的旧设备非常重要。

## **六、第四条链路：PHP 下行命令到设备**

这是上行的反向过程。

假设 PHP 需要向设备 394 发送一个开门指令。

### **1. PHP 发布命令**

PHP 使用 `phpcent` 的 Server API 发布消息。

目标频道：

```
$device:394:cmd
```

发布的内容：

```
{
  "device_id": "394",
  "message_type": 1,
  "payload": {
    "action": "open_door",
    "door_id": 1
  }
}
```

这里要注意：

PHP 使用 Server API 发布消息，不需要自己维护设备 WebSocket 连接。

### **2. Centrifugo Broker 收到消息**

因为设备连接建立时，已经订阅了自己的命令频道：

```
cmdChannel := c.cfg.commandChannel(deviceID)

c.subscriber.Subscribe(cmdChannel)
```

所以设备所在节点能够接收到这个频道的 Publication。

### **3. Broker Decorator 拦截消息**

这是整个实现中最值得深入理解的代码。

`internal/rawdevice/broker.go`：

```
func (p *handlerProxy) HandlePublication(
    channel string,
    pub *centrifuge.Publication,
    position centrifuge.StreamPosition,
    delta bool,
    prevPub *centrifuge.Publication,
) error {
    if pub != nil {
        p.decorator.sink.Dispatch(channel, pub.Data)
    }

    handler := p.decorator.eventHandler()
    if handler == nil {
        return nil
    }

    return handler.HandlePublication(
        channel, pub, position, delta, prevPub,
    )
}
```

这里实际上执行了两件事情：

**第一件：分发给 Raw Device。**

```
p.decorator.sink.Dispatch(channel, pub.Data)
```

由 Raw Device Manager 判断消息是否属于设备命令。

**第二件：继续交给 Centrifugo 原生处理器。**

```
handler.HandlePublication(...)
```

这意味着 Raw Device 并没有取代 Centrifugo 原来的消息处理逻辑，而是在 Broker 回调中增加了一条处理分支。

### **4. Manager 找到设备连接**

`manager.dispatchCommand()`：

```
收到 Publication
    │
    ▼
decodeCommandEnvelope()
    │
    ▼
验证 device_id
    │
    ▼
验证 message_type
    │
    ▼
manager.deviceConnection(deviceID)
    │
    ▼
connection.deliverCommand()
    │
    ▼
connection.enqueue()
```

其中：

```
c := m.deviceConnection(deviceID)
```

根据设备 ID 找到当前连接。

之后：

```
func (c *connection) deliverCommand(env Envelope) bool {
    return c.enqueue([]byte(env.Payload))
}
```

注意这里没有把整个 Envelope 发给设备，而是只把：

```
env.Payload
```

放入写队列。

### **5. WebSocket Writer 写回设备**

每个设备连接有独立的 Writer Goroutine：

```
go c.writeLoop()
```

实际写入：

```
c.ws.WriteMessage(
    websocket.TextMessage,
    payload,
)
```

设备最终收到：

```
{
  "action": "open_door",
  "door_id": 1
}
```

而不是内部 Envelope。



实现目标

&#x20;设备看到的仍然是原有业务 JSON。



## **七、频道设计汇总**

这一版代码将设备通信拆成三种频道。

| 频道                          | 方向       | 用途       |
| --------------------------- | -------- | -------- |
| `$device:auth`              | 设备 → PHP | 设备认证请求   |
| `$device:{id}:event`        | 设备 → PHP | 设备业务事件   |
| `$device:{id}:cmd`          | PHP → 设备 | 服务端下发命令  |
| `$device:events`            | 设备 → 下游 Consumer | 所有已认证设备业务事件汇总（默认，可配置） |
| `$connection:{id}:response` | PHP → 设备 | 认证结果专属响应 |

该汇总频道由 `raw_device.aggregate_channel` 配置，默认 `$device:events`。

注意：最后一项虽然是 PHP → 设备的逻辑方向，但实际是 PHP 发布到 Centrifugo，由对应设备连接的 Raw Handler 接收。

**频道流向图**

**认证**

Auth

设备

$device:auth

PHP 认证

$connection::response

设备收到认证结果

**业务上行**

设备

$device::event

PHP 业务处理

**业务下行**

PHP 发布命令

$device::cmd

设备收到原始 JSON

### **设备事件汇总频道与双发布（新增）**

配置示例：

```json
"raw_device": {
  "enabled": true,
  "aggregate_channel": "$device:events"
}
```

- `aggregate_channel` 为空字符串即关闭汇总发布，可用于快速回滚；关闭后只发布 `$device:{device_id}:event`。
- 双发布流程：`handleAuthenticatedMessage` 只编码一次 Envelope，先发布设备专属频道，再发布汇总频道，两个频道消息字节完全一致（包括 `event_id`）。
- 可靠性边界：两次发布相互独立，允许部分成功；失败分别记录日志（包含 `connection_id`、`device_id`、`event_id`、`channel`，不打印完整 payload）与指标 `raw_device_aggregate_publish_total{result}`；不实现事务性发布、自动重试或补偿；普通 PUB/SUB 可能丢消息，不能宣称零丢失。
- 订阅权限：汇总频道必须位于 `channel.private_prefix`（默认 `$`）下，启动时校验；非法（公开频道、私有前缀为空、与 `auth_channel` 相同、匹配 `{EventChannelPrefix}{device_id}{CommandChannelSuffix}`）将启动失败。
- Queue Consumer 接入：使用独立的 Centrifugo 客户端身份与订阅 Token；连接 Token 的 `sub` 为 Consumer 身份，订阅 Token 的 channel 声明为 `$device:events` 且 user 必须与连接 Token 的 `sub` 一致；namespace `device`（私有前缀剥离后的前缀）必须已在 `channel.namespaces` 中配置。普通设备不走 Centrifugo Client Protocol，无法订阅该频道。
- 部署建议：第一阶段建议只运行一个 Consumer 实例，避免同一条 `event_id` 被多个实例重复处理；关键业务需在后续阶段评估 Redis Streams/Outbox 等持久化桥接。

## **八、一个关键技术问题：为什么需要 Broker Decorator？**

可能你会问：

为什么 Raw Device Handler 不直接使用：

```
Node.Subscribe(...)
```

原因是 `Node.Subscribe()` 的用途是让服务端代表已有用户连接订阅频道，而不是提供一个可以接收任意频道 Publication 的通用回调接口。

Raw Device 没有创建 Centrifugo 原生 Client，因此不能直接套用这套方式。

这版代码采用：

```
原始 Broker
    │
    ▼
Broker Decorator
    │
    ├── Publication → Raw Device Manager
    │
    └── Publication → 原生 Node Handler
```

并且实现了频道引用计数：

```
refs map[string]int
```

为什么需要引用计数？

例如：

- 设备 A 订阅 `$device:394:cmd`
- 设备 B 也订阅 `$device:394:cmd`
- A 断开连接

此时不能因为 A 断开，就直接取消整个频道订阅，因为 B 仍然需要它。

因此：

```
第一次 Subscribe：底层真正订阅
第二次 Subscribe：引用计数 +1
第一次 Unsubscribe：引用计数 -1
最后一次 Unsubscribe：底层真正取消订阅
```

这也是这次改造中比较重要的架构设计。

## **九、多节点 Redis 环境下的实际行为**

结合你之前的巴黎、东京节点部署思路，这部分必须特别关注。

假设：

```
             PHP
              │
             Redis
          ┌───┴───┐
          │       │
       Node A   Node B
          │       │
        设备394  设备395
```

如果设备 394 连接 Node A，PHP 在 Node B 发布：

```
$device:394:cmd
```

Redis Broker 将 Publication 分发给订阅该频道的节点，Node A 收到后找到本地设备连接。

因此：

- 设备连接在哪个节点，不影响 PHP 发布命令。
- PHP 不需要知道设备连接在哪个节点。
- 设备上行消息也能通过 Redis 到达 PHP 所在节点。

### **但我发现一个值得注意的边界问题**

当前 `manager.byDevice` 是节点本地内存映射，并不是 Redis 全局设备连接映射。

代码中的多节点集成测试甚至专门验证了这种情况：

```
Node A：设备394连接 A1
Node B：设备394连接 B1
```

两个节点分别完成认证后，各自都有：

```
byDevice["394"]
```

此时 PHP 发布一次：

```
$device:394:cmd
```

两个节点都会收到 Publication，两个本地连接都会投递命令。

也就是说，**当前代码的同设备新连接替换旧连接策略，只能保证单节点内生效，不能保证跨节点全局替换。**

这是需要特别关注的地方。

跨节点注意事项

当前实现更准确的行为是：

| 场景                            | 行为                  |
| ----------------------------- | ------------------- |
| 同节点设备重连                       | 新连接替换旧连接            |
| 不同节点同时存在同设备连接                 | 两个连接都可能收到命令         |
| 下行 Envelope 指定 connection_id  | 只有匹配的节点连接投递         |
| 下行 Envelope 不指定 connection_id | 所有持有该设备本地连接的节点都可能投递 |

如果生产环境要求严格的一台设备只能有一个有效连接，需要进一步实现跨节点连接注册、租约或节点路由机制。

一个较低改造成本的临时方案是：PHP 在下发命令时带上认证阶段得到的 `connection_id`，让其他节点的连接过滤掉不属于自己的命令。但还需要解决连接断开后 PHP 如何更新这个 ID 的问题。

## **十、连接安全和资源管理**

这次代码不仅实现了消息转发，还加入了不少生产环境需要的保护机制。

### **1. 消息安全**

| 防护             | 实现               |
| -------------- | ---------------- |
| 未认证不能上行        | Session 状态检查     |
| 不能伪造 device_id | 只使用 PHP 认证返回的 ID |
| 不能指定任意频道       | 服务端生成频道名称        |
| 认证响应不能串线       | connection_id 校验 |
| 不支持 Binary     | 关闭连接             |
| 非法 JSON        | 拒绝               |
| 超大消息           | ReadLimit 限制     |

### **2. 并发安全**

每条连接都有自己的：

```
writeCh    chan []byte
closeCh    chan struct{}
gracefulCh chan struct{}
```

写入操作统一由一个 Writer Goroutine 执行。

这避免多个 Goroutine 同时调用 WebSocket 数据写接口。

此外：

- Session 有独立 Mutex。
- Manager 有独立 Mutex。
- 认证订阅和连接清理使用 `authMu` 协调。
- 关闭操作使用 `sync.Once`。
- 旧连接清理通过指针比较，避免误删新连接。

### **3. 主要配置默认值**

| 配置               | 默认值       |
| ---------------- | --------- |
| enabled          | false     |
| path             | `/socket` |
| max_message_size | 65536 字节  |
| write_queue_size | 64        |
| read_timeout     | 120 秒     |
| write_timeout    | 10 秒      |
| idle_timeout     | 300 秒     |
| auth_timeout     | 10 秒      |
| ping_interval    | 0（关闭）     |
| pong_timeout     | 10 秒      |

另外还有：

- 最大连接数。
- 最大未认证连接数。
- 每秒连接速率。
- 单 IP 连接速率。
- 每秒上行消息速率。
- Origin 白名单。
- Prometheus 指标。

### **4. 断开清理**

连接断开时：

```
connection.cleanup()
    │
    ├── 停止 Writer
    ├── 释放命令频道订阅
    ├── manager.remove()
    ├── 取消认证响应频道订阅
    ├── 清理设备映射
    ├── 标记 Session CLOSED
    └── 停止所有定时器
```

这样可以避免设备频繁重连后，连接映射和频道订阅不断累积。

## **十一、我对当前实现的几个审查结论**

除了理解业务链路，我还发现几个值得在正式上线前确认的细节。

| 项目                      | 当前代码表现                               | 建议              |
| ----------------------- | ------------------------------------ | --------------- |
| 跨节点同设备重复连接              | 不能全局互斥                               | 优先解决            |
| Binary 消息               | 不支持                                  | 符合目前旧设备 JSON 需求 |
| 原始 Payload              | 保留 JSON 原始字节                         | 符合需求            |
| 认证响应                    | 连接 ID 隔离                             | 符合需求            |
| 命令投递                    | 普通 Publication                       | 不具备可靠送达保证       |
| MaxConnectionsPerDevice | 配置结构已定义，但 Manager 当前连接管理代码没有体现该限制的执行 | 不要依赖此项实现全局连接限制  |
| 设备离线状态                  | 当前阶段没有在线状态频道                         | 后续可扩展           |

还有一个重要区别：

**Redis Broker 的普通 Publication 不等于可靠消息队列。**

如果设备断开期间 PHP 发布了命令，不应该假设设备重新上线后还能收到这条命令。

对于开门、出货、支付等重要操作，后续仍然需要业务层 ACK、幂等和持久化机制。

## **十二、建议你接下来重点阅读的源码顺序**

不要从整个 Centrifugo 项目开始读。围绕这条设备链路，建议按以下顺序逐个文件学习：

1. **handler.go — 连接入口**

   理解 HTTP Upgrade、连接限制、UUID 生成、认证频道订阅。

   [阅读 handler.go](https://github.com/youyunyouyu/centrifugo/blob/d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0/internal/rawdevice/handler.go?utm_source=chatgpt.com)
2. **connection.go — 核心业务**

   理解认证、上行消息、下行消息、Writer Goroutine、连接关闭。

   [阅读 connection.go](https://github.com/youyunyouyu/centrifugo/blob/d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0/internal/rawdevice/connection.go?utm_source=chatgpt.com)
3. **session.go — 状态机**

   理解 CONNECTED、AUTHENTICATING、AUTHENTICATED 等状态如何切换。

   [阅读 session.go](https://github.com/youyunyouyu/centrifugo/blob/d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0/internal/rawdevice/session.go?utm_source=chatgpt.com)
4. **manager.go — 连接管理**

   理解设备 ID 与连接 ID 的映射、消息分发、连接替换。

   [阅读 manager.go](https://github.com/youyunyouyu/centrifugo/blob/d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0/internal/rawdevice/manager.go?utm_source=chatgpt.com)
5. **broker.go — Centrifugo 核心集成**

   理解如何拦截 Broker Publication，以及如何兼容原生 Node 消息处理。

   [阅读 broker.go](https://github.com/youyunyouyu/centrifugo/blob/d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0/internal/rawdevice/broker.go?utm_source=chatgpt.com)
6. **envelope.go — 内部消息协议**

   理解 PHP 与 Raw Device Handler 之间的消息契约。

   [阅读 envelope.go](https://github.com/youyunyouyu/centrifugo/blob/d0ad748edb16dec8ed51f178ceb2ca9277d3f2b0/internal/rawdevice/envelope.go?utm_source=chatgpt.com)

## **十三、这一版代码的核心设计总结**

我认为这次改造最重要的不是增加了一个 `/socket`，而是建立了一个独立的设备接入层：

1. 设备保留原有 WebSocket 和 JSON 协议。
2. Centrifugo 负责维护设备连接和认证状态。
3. PHP 继续负责设备身份认证和业务处理。
4. Redis Broker 负责跨节点消息分发。
5. Broker Decorator 将原始设备连接接入 Centrifugo 的频道体系。
6. 内部 Envelope 将设备业务数据与连接元数据隔离。
7. 已认证设备事件同时发布到设备专属频道与汇总频道，并通过服务端 event_id 与私有订阅 Token 保证可追踪与可授权。

**下一步最值得深入研究的是&#x20;**`broker.go`**&#x20;和&#x20;**`manager.go`**&#x20;之间的关系。**

因为这两个文件决定了 Raw Device 如何融入 Centrifugo 原有的 Pub/Sub 架构，也是整个改造最有技术含量、最容易产生隐藏问题的部分。