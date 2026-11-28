# Centrifugo Raw WebSocket 接入改造需求与技术设计规范

**文档类型：** 技术需求与架构设计规范  
**项目名称：** Centrifugo Raw WebSocket Extension  
**目标：** 在 Centrifugo 中增加兼容旧设备协议的 Raw WebSocket 接入能力  
**文档用途：** 提供给 AI 编程工具，作为源码分析、架构设计、代码开发和测试的依据

---

# 1. 项目背景

## 1.1 业务背景

公司拥有大量部署在不同国家和地区的无人售货机及相关智能设备。

目前设备通过 WebSocket 与后端服务器建立长连接，实现以下功能：

- 设备登录和身份认证
- 设备状态上报
- 设备业务事件上报
- 设备运行数据上报
- 服务端向设备发送远程控制指令
- 服务端向设备下发参数修改指令
- 服务端向设备发送其他业务 JSON 消息

当前后端使用 PHP EasySwoole 实现，WebSocket 通信能力与业务逻辑耦合在一起。

现计划引入 Centrifugo，将实时通信基础设施与原有 PHP 业务系统解耦。

## 1.2 现有系统约束

以下约束属于本项目的强制要求：

1. 已经部署的设备数量较多，设备分布于全球多个国家。
2. 设备端程序无法修改，也不能要求客户升级设备。
3. 必须兼容现有设备的 WebSocket 连接方式。
4. 必须兼容现有设备的登录协议和业务 JSON 协议。
5. 设备发送的 JSON 消息不需要被 Centrifugo 解析业务字段。
6. 服务端向设备发送的 JSON 消息必须保持原有格式。
7. 不允许因为引入 Centrifugo 而要求设备升级客户端。
8. React 管理后台仍然使用 Centrifugo 原生客户端协议。
9. PHP EasySwoole 继续作为业务系统和设备认证的核心。
10. 希望尽量复用 Centrifugo 自身的 Broker、频道和跨节点消息分发能力。

## 1.3 当前存在的问题

当前 PHP EasySwoole 同时承担：

- WebSocket 连接管理
- 设备身份认证
- 设备连接状态管理
- 设备消息接收
- 设备消息发送
- 业务消息处理

随着设备数量增长，需要将实时通信连接层独立出来。

改造后，希望 Centrifugo 专注于实时通信和消息分发，PHP 继续负责业务处理和业务权限判断。

---

# 2. 项目总体目标

在 Centrifugo 源码中增加一个独立的 Raw WebSocket Handler。

该 Handler 专门负责兼容旧版设备的原始 WebSocket 通信协议。

最终需要同时支持两类客户端。

## 2.1 旧版设备客户端

旧设备使用原有 WebSocket 协议连接。

设备发送普通 JSON：

    {"action":"PClient/Auth/ping","param":{"req":"PClient/Auth/ping"}}

设备不需要理解 Centrifugo 协议，也不需要安装 Centrifugo SDK。

Raw Handler 负责：

- 接收设备原始 WebSocket 消息
- 将消息转发到 Centrifugo 频道
- 接收 Centrifugo 频道中的下行消息
- 将下行消息原样写回设备
- 管理设备连接
- 协助完成设备认证和设备身份绑定

## 2.2 Web 管理后台客户端

React 管理后台继续使用 Centrifugo 官方客户端 SDK。

必须保持：

- 原生 WebSocket 连接协议不变
- 原生客户端认证方式不变
- 原生频道订阅机制不变
- 原生 Publication 消息机制不变
- 原生 Server API 不变

**不能为了支持旧设备而破坏 Centrifugo 原生客户端功能。**

## 2.3 最终架构

    ┌─────────────────────┐
    │   旧版无人售货机     │
    │                     │
    │ 原始 WebSocket JSON  │
    └──────────┬──────────┘
               │
               │ /socket
               ▼
    ┌──────────────────────────────┐
    │          Centrifugo          │
    │                              │
    │  ┌────────────────────────┐  │
    │  │ Raw WebSocket Handler  │  │
    │  │                        │  │
    │  │ 连接管理                │  │
    │  │ 消息转发                │  │
    │  │ 身份绑定                │  │
    │  │ 频道订阅                │  │
    │  └───────────┬────────────┘  │
    │              │               │
    │              ▼               │
    │       Centrifugo Node        │
    │              │               │
    │              ▼               │
    │       Redis Broker           │
    │                              │
    │  ┌────────────────────────┐  │
    │  │ 原生 WebSocket Handler │  │
    │  └────────────────────────┘  │
    └──────────────┬───────────────┘
                   │
                   │ Centrifugo Client Protocol
                   ▼
    ┌──────────────────────────────┐
    │       PHP EasySwoole         │
    │                              │
    │  设备认证                    │
    │  业务消息处理                │
    │  设备状态管理                │
    │  远程控制                    │
    │  参数修改                    │
    └──────────────────────────────┘

    ┌──────────────────────────────┐
    │       React 管理后台         │
    │                              │
    │ Centrifugo 官方客户端 SDK    │
    └──────────────────────────────┘

---

# 3. 核心架构设计原则

## 3.1 独立 Raw Handler

必须新增独立的 Raw WebSocket Handler。

不能直接修改 Centrifugo 原生 WebSocket Handler 的协议实现。

建议路由：

| 路径 | 用途 |
|---|---|
| `/socket` | 旧设备原始 WebSocket 接入 |
| `/connection/websocket` | Centrifugo 原生客户端接入 |
| `/api` | Centrifugo 原生 Server API |

具体路由注册方式需要根据当前 Centrifugo 源码版本确认。

## 3.2 不将旧设备伪装成 Centrifugo 原生 Client

Raw Handler 管理的设备连接，不强制包装成 Centrifugo 原生 Client。

原因：

Centrifugo 原生 Client 使用自身的 Command、Reply、Push 等协议格式。

旧设备使用的是普通业务 JSON。

如果强行将旧设备接入原生 Client，需要额外处理：

- Centrifugo 协议编码和解码
- 原生 Push 消息提取
- Publication.Data 提取
- 自定义 Transport
- Client 生命周期
- 原生认证与订阅权限机制

这会增加不必要的复杂度。

因此本项目采用独立 Raw WebSocket 连接管理机制。

## 3.3 复用 Centrifugo Node

Raw Handler 应尽量通过 Centrifugo 内部 Node 的能力完成消息发布和订阅。

设计目标：

设备上行：

    Raw Handler
        |
        v
    Centrifugo Node.Publish
        |
        v
    Centrifugo Broker
        |
        v
    PHP 消费者

设备下行：

    PHP
        |
        v
    Centrifugo Server API / Publish
        |
        v
    Centrifugo Broker
        |
        v
    Raw Handler 订阅回调
        |
        v
    WebSocket 设备连接

注意：

上述 Node.Publish、Node.Subscribe 是设计层面的目标接口，不代表已经确认当前依赖版本存在对应签名。

AI 必须先检查当前 Centrifugo 版本和 centrifuge 核心库源码，确认真实 API。

如果 Node 不提供所需的服务端订阅接口，应提出基于当前版本可实现的替代方案，不得虚构 API。

## 3.4 明确功能边界

Raw Handler 负责：

- WebSocket 接入
- 连接生命周期
- 设备连接 ID
- 设备认证流程协调
- 设备 ID 与连接绑定
- 消息原样转发
- 设备命令频道订阅
- 连接清理

PHP 负责：

- 用户名和密码验证
- 设备身份认证
- 设备业务权限判断
- 设备业务消息处理
- 设备状态更新
- 远程控制业务
- 参数修改业务
- 业务消息持久化

Centrifugo 负责：

- 实时消息分发
- Broker
- Redis 跨节点消息分发
- 原生客户端通信
- 原生频道及相关功能

特别注意：

Raw Handler 管理的设备连接不自动具备 Centrifugo 原生 Client、Presence 和 JWT 客户端权限体系。

如果需要设备连接状态、在线设备列表等功能，必须明确由 Raw Handler 自行维护，或者另行设计同步机制。

---

# 4. WebSocket 消息协议设计

## 4.1 设备原始消息

设备使用原有业务 JSON 格式。

例如：

    {
      "action": "PClient/Auth/ping",
      "param": {
        "req": "PClient/Auth/ping"
      }
    }

Raw Handler 不应解析其中的 action、param 等业务字段。

必须尽可能保留原始消息字节。

不允许先解析成 Go map，再重新 JSON Marshal 后转发，因为这样可能改变：

- JSON 字段顺序
- 空白字符
- 数字表示形式
- 转义形式

业务协议由 PHP 原有业务代码处理。

## 4.2 内部消息 Envelope

由于消息需要经过 Centrifugo 频道进行分发，需要增加内部消息包装结构。

建议：

    type RawDeviceMessage struct {
        ConnectionID string          `json:"connection_id"`
        DeviceID     string          `json:"device_id,omitempty"`
        MessageType  int             `json:"message_type"`
        Payload      json.RawMessage `json:"payload"`
    }

字段说明：

| 字段 | 说明 |
|---|---|
| connection_id | Raw Handler 生成的连接唯一标识 |
| device_id | 认证成功后绑定的设备 ID |
| message_type | WebSocket 消息类型 |
| payload | 设备原始消息 |

`payload` 使用 json.RawMessage，避免内层 JSON 被重新序列化。

如果设备协议只允许文本 JSON，可以先实现文本消息，但代码结构应为后续支持 Binary Frame 留出空间。

注意：

如果 Payload 可能不是合法 JSON，则不能使用 json.RawMessage 包装。应改为 Base64 或其他二进制安全的编码方式。

## 4.3 消息原样转发要求

下行消息到达 Raw Handler 后：

1. 解析内部 Envelope。
2. 提取 Payload 原始字节。
3. 根据 MessageType 选择 WebSocket Frame 类型。
4. 原始字节直接写入设备连接。

不能将整个内部 Envelope 发送给设备。

设备只能收到原有业务 JSON。

---

# 5. 频道设计

统一采用以下频道约定。

| 频道 | 方向 | 用途 |
|---|---|---|
| `$device:auth` | 设备 → PHP | 设备登录认证请求 |
| `$connection:{connection_id}:response` | PHP → Raw Handler | 指定连接的认证响应 |
| `$device:{device_id}:event` | 设备 → PHP | 设备业务事件 |
| `$device:{device_id}:cmd` | PHP → 设备 | 远程控制和业务命令 |

以上频道是本项目自定义的频道命名约定，不是 Centrifugo 内置频道。

## 5.1 认证频道

    $device:auth

所有尚未认证的设备，将登录消息发布到该频道。

## 5.2 连接响应频道

    $connection:{connection_id}:response

每个连接拥有独立响应频道。

例如：

    $connection:abc123:response

用于 PHP 将认证结果返回到对应的 Raw Handler 连接。

必须使用连接 ID 隔离响应，防止多个设备同时登录时出现响应串线。

## 5.3 设备事件频道

    $device:{device_id}:event

认证成功后，设备上行的业务消息发布到该频道。

## 5.4 设备命令频道

    $device:{device_id}:cmd

Raw Handler 在设备认证成功后订阅对应设备的命令频道。

PHP 向该频道发布的消息，将由 Raw Handler 转发给设备。

## 5.5 频道权限要求

设备不能自行指定发布频道或订阅频道。

频道名称必须由 Raw Handler 根据服务端认证结果生成。

设备 ID 必须来自 PHP 的认证结果，不能信任设备自行声明的 device_id。

---

# 6. 设备认证与连接生命周期

## 6.1 连接建立

设备通过原有域名和 WebSocket 路径连接：

    wss://原有域名/socket

Raw Handler 收到连接后：

1. 检查 WebSocket 握手。
2. 创建唯一 connection_id。
3. 初始化连接 Session。
4. 设置连接超时。
5. 进入未认证状态。
6. 建立认证响应频道订阅。

建议 Session 状态：

    CONNECTED
        |
        v
    AUTHENTICATING
        |
        +------> AUTHENTICATED
        |
        +------> REJECTED
        |
        +------> CLOSED

## 6.2 设备登录

设备发送原有登录 JSON。

Raw Handler 不负责验证用户名、密码，也不负责解析业务字段。

Raw Handler 将消息包装后发布到：

    $device:auth

示意：

    {
      "connection_id": "abc123",
      "message_type": 1,
      "payload": {
        "action": "原有登录动作",
        "param": {}
      }
    }

注意：上面的 payload 是示意结构，实际转发必须保留设备原始 JSON。

## 6.3 PHP 认证

PHP 消费者订阅：

    $device:auth

收到消息后：

1. 获取 connection_id。
2. 提取原始 payload。
3. 调用现有 EasySwoole 设备登录逻辑。
4. 验证账号密码。
5. 获取真实 device_id。
6. 判断设备是否允许登录。
7. 生成认证结果。
8. 发布到对应 connection_id 的响应频道。

认证成功响应建议：

    {
      "connection_id": "abc123",
      "success": true,
      "device_id": "394",
      "message": "ok"
    }

认证失败响应建议：

    {
      "connection_id": "abc123",
      "success": false,
      "message": "authentication failed"
    }

实际字段需要根据现有 PHP 业务登录逻辑确定。

## 6.4 Raw Handler 处理认证结果

收到 PHP 响应后：

认证成功：

1. 验证 connection_id 与当前连接匹配。
2. 将 device_id 绑定到 Session。
3. 将连接状态更新为 AUTHENTICATED。
4. 建立设备命令频道订阅。
5. 将原有认证成功响应写回设备。
6. 允许后续业务消息进入设备事件频道。

认证失败：

1. 将原有失败响应写回设备。
2. 不建立设备业务频道订阅。
3. 按照现有设备协议决定是否关闭连接。
4. 清理临时响应订阅。

## 6.5 认证超时

必须支持认证超时。

建议初始默认值：

    auth_timeout = 10s

超过认证时间仍未收到 PHP 响应：

- 记录认证超时日志。
- 清理临时订阅。
- 关闭连接或执行明确的失败策略。

超时值必须可配置。

## 6.6 认证前消息限制

未认证设备只能进行登录认证流程。

未认证状态下：

- 不允许发布设备业务事件。
- 不允许订阅设备命令频道。
- 不允许指定 device_id。
- 不允许指定任意频道。

认证成功后才能开放对应设备的业务消息转发。

## 6.7 认证后设备上行

设备发送业务消息后：

Raw Handler 将原始消息发布到：

    $device:{device_id}:event

PHP 消费者收到后：

- 提取原始 payload。
- 调用现有业务处理逻辑。
- 根据业务类型处理设备消息。

Raw Handler 不需要理解业务 JSON 的具体含义。

## 6.8 设备下行

PHP 需要向设备发送命令时：

发布到：

    $device:{device_id}:cmd

Raw Handler 收到 Publication 后：

1. 获取对应设备连接。
2. 提取原始 payload。
3. 按照原始消息类型写入 WebSocket。
4. 不修改业务 JSON 内容。

---

# 7. 连接管理设计

Raw Handler 必须具备独立的连接管理器。

建议核心结构：

    type DeviceSession struct {
        ConnectionID string
        DeviceID     string
        Conn         *websocket.Conn
        State        SessionState
        CreatedAt    time.Time
        AuthenticatedAt time.Time
    }

    type ConnectionManager struct {
        // connection_id -> session
        Connections map[string]*DeviceSession

        // device_id -> connections
        DeviceConnections map[string]map[string]*DeviceSession
    }

以上结构仅用于说明设计意图，实际实现必须考虑并发安全。

## 7.1 连接唯一性

每个 WebSocket 连接都必须拥有唯一 connection_id。

建议使用密码学安全随机数生成。

不能使用设备 ID 直接作为连接 ID。

## 7.2 一个设备多个连接

必须支持对同一设备重复连接的管理。

需要定义策略：

- 允许一个设备同时存在多个连接。
- 或者新连接登录成功后，旧连接下线。
- 不能因为旧连接关闭而误删新连接。
- 必须处理设备重连和网络抖动。

建议初始版本采用明确的连接代数或连接 ID 校验机制。

## 7.3 并发写入

WebSocket 连接必须保证写操作安全。

要求：

- 同一个连接不能被多个 Goroutine 并发写入。
- 使用写锁或单独写消息队列。
- 设置 WriteTimeout。
- 写失败时清理连接。
- 不允许无限制堆积待发送消息。

## 7.4 断开连接清理

设备断开时必须：

1. 标记 Session 为 CLOSED。
2. 取消设备命令频道订阅。
3. 取消临时认证响应订阅。
4. 从连接管理器中删除连接。
5. 从设备连接映射中删除连接。
6. 清理相关资源。
7. 通知业务系统设备连接状态变化（如果该功能已纳入实现范围）。

清理时必须校验 connection_id，避免旧连接关闭时误删新连接。

---

# 8. 多节点部署设计

系统需要支持部署多个 Centrifugo 节点。

例如：

    Device A
       |
       v
    Centrifugo Node 1

    Device B
       |
       v
    Centrifugo Node 2

    PHP EasySwoole
       |
       v
    Centrifugo Server API
       |
       v
    Redis Broker
       |
       +------ Node 1
       |
       +------ Node 2

## 8.1 Redis Broker

多个 Centrifugo 节点使用 Redis Broker 实现跨节点消息分发。

要求：

- 设备连接可以分布在不同 Centrifugo 节点。
- PHP 可以通过任意可用节点发布设备命令。
- 命令可以到达持有目标设备连接的节点。
- 设备事件可以由其他节点上的 PHP 消费者接收。

## 8.2 重要验证项

必须验证当前版本 Redis Broker 的实际分发语义。

尤其需要确认：

- Node.Subscribe 的订阅行为。
- 跨节点消息分发行为。
- 相同频道在多个节点订阅时的消息投递范围。
- 是否会出现一条命令被同一设备的多个连接重复收到。
- 多连接情况下如何避免重复执行。

不能只凭理论推断 Redis Broker 一定满足预期。

## 8.3 本地连接管理

每个 Centrifugo 节点只管理当前节点持有的 WebSocket 连接。

不能假设一个节点可以直接访问另一个节点的内存连接对象。

跨节点通信必须依赖 Centrifugo 的消息分发能力或其他明确的协调机制。

---

# 9. PHP EasySwoole 接入设计

PHP 仍然作为业务处理核心。

但是需要明确：PHP 的 phpcent Server SDK 主要用于服务端 API、Publish 等操作，并不等于实时订阅客户端。

## 9.1 PHP 发布设备命令

PHP 可以使用 phpcent 或其他兼容的 Server API 客户端发布消息。

目标频道：

    $device:{device_id}:cmd

消息格式必须符合 Raw Handler 内部 Envelope 约定。

## 9.2 PHP 接收设备上行消息

PHP 必须具备实时消费 Centrifugo 频道消息的能力。

需要实现：

- 连接 Centrifugo 原生 WebSocket Client Protocol。
- 订阅 `$device:auth`。
- 订阅 `$device:{device_id}:event`，或者采用合适的集中消费方式。
- 接收消息并交给现有 EasySwoole 业务逻辑。

也可以评估其他实时消费方案，但必须满足消息接收需求。

不能将 phpcent Server SDK 当成实时订阅 SDK 使用。

## 9.3 PHP 消费者设计

建议将实时通信消费者与现有业务逻辑分离。

示意：

    EasySwoole
        |
        +-- DeviceAuthHandler
        |
        +-- DeviceEventHandler
        |
        +-- DeviceCommandService
        |
        +-- CentrifugoConsumer

要求：

- 消费者断线自动重连。
- 订阅恢复。
- 日志记录。
- 异常隔离。
- 认证请求超时处理。
- 避免业务处理阻塞 WebSocket 接收循环。

## 9.4 可靠性说明

Centrifugo 实时 PUB/SUB 不应直接等同于可靠持久化消息队列。

PHP 消费者断线期间，普通实时 Publication 可能无法被消费。

对于重要业务消息，例如：

- 设备登录
- 订单事件
- 故障事件
- 资金相关事件
- 远程控制命令

后续需要设计 ACK、持久化、重试和幂等机制。

第一阶段可以先完成实时转发 MVP，但必须明确消息丢失风险，不能宣称已经具备可靠消息队列能力。

---

# 10. 安全设计

## 10.1 身份认证

设备身份认证必须由 PHP 现有业务认证逻辑完成。

Raw Handler 不应该自行信任设备提交的 device_id。

设备身份只能在 PHP 认证成功后绑定。

## 10.2 频道权限

设备不能自由选择：

- Publish Channel
- Subscribe Channel
- Device ID
- Connection Response Channel

所有频道由服务端代码生成。

## 10.3 消息大小限制

必须支持最大消息尺寸配置。

建议初始默认值：

    max_message_size = 64KB

实际大小应根据现有设备协议和历史消息确定。

## 10.4 连接数量限制

必须支持：

- 最大总连接数
- 可选的单设备连接数限制
- 未认证连接数量限制

超过限制时，应拒绝新连接并记录原因。

## 10.5 连接超时

必须支持：

- ReadTimeout
- WriteTimeout
- Ping/Pong
- IdleTimeout
- AuthTimeout

## 10.6 Origin 检查

设备可能不是浏览器客户端，不能单纯依靠 Origin 作为设备身份认证。

Origin 检查应作为可配置的 WebSocket 握手安全策略。

## 10.7 速率限制

建议支持：

- IP 连接频率限制
- 登录请求频率限制
- 单连接消息频率限制
- 单连接消息大小限制

---

# 11. 可靠性与可观测性

## 11.1 日志

必须记录：

- WebSocket 连接建立
- WebSocket 连接关闭
- connection_id
- device_id
- 认证成功和失败
- 认证超时
- 消息发布失败
- 消息订阅失败
- WebSocket 写入失败
- 连接异常
- 订阅清理失败

不要在普通日志中记录明文密码、Access Token 等敏感信息。

## 11.2 指标

建议增加以下监控指标：

| 指标 | 说明 |
|---|---|
| raw_device_connections | 当前 Raw WebSocket 总连接数 |
| raw_device_authenticated_connections | 已认证连接数 |
| raw_device_auth_failures_total | 认证失败次数 |
| raw_device_auth_timeouts_total | 认证超时次数 |
| raw_device_messages_received_total | 上行消息数量 |
| raw_device_messages_sent_total | 下行消息数量 |
| raw_device_publish_errors_total | 消息发布错误数量 |
| raw_device_write_errors_total | WebSocket 写入错误数量 |
| raw_device_active_subscriptions | 当前订阅数量 |

应尽量复用 Centrifugo 现有的指标与监控体系。

---

# 12. 源码改造方案

## 12.1 基本原则

本项目基于 Centrifugo 现有源码进行二次开发。

必须遵循：

1. 优先新增代码，不修改原生核心逻辑。
2. 不破坏 Centrifugo 原有协议。
3. 不破坏现有原生 WebSocket 接入。
4. 不随意修改 Broker 实现。
5. 不重复实现 Centrifugo 已有能力。
6. 遵循当前项目的代码规范。
7. 保持模块职责清晰。
8. 尽量降低未来升级 Centrifugo 的维护成本。

## 12.2 建议目录结构

在 Centrifugo 项目中新增：

    internal/
    ├── rawdevice/
    │   ├── handler.go
    │   ├── connection.go
    │   ├── manager.go
    │   ├── session.go
    │   ├── message.go
    │   ├── publisher.go
    │   ├── subscriber.go
    │   ├── auth.go
    │   ├── config.go
    │   ├── metrics.go
    │   └── errors.go
    │
    ├── app/
    │   ├── app.go
    │   └── mux.go
    │
    └── ...

文件职责：

| 文件 | 职责 |
|---|---|
| handler.go | WebSocket 握手和消息读写入口 |
| connection.go | 单个 WebSocket 连接的生命周期 |
| manager.go | 所有设备连接的管理 |
| session.go | 设备连接 Session 和状态 |
| message.go | 内部消息 Envelope |
| publisher.go | 向 Centrifugo 发布消息 |
| subscriber.go | 订阅设备命令和认证响应 |
| auth.go | 认证流程协调 |
| config.go | Raw Handler 配置 |
| metrics.go | 指标采集 |
| errors.go | 错误定义 |

实际目录需要根据 Centrifugo 当前版本结构调整，不要求为了符合示意结构而破坏现有项目组织方式。

## 12.3 预计需要改动的位置

优先研究：

- `internal/app/app.go`
- `internal/app/mux.go`
- `internal/config/` 相关代码
- Centrifugo Node 初始化代码
- Server Shutdown 生命周期

需要完成：

1. 初始化 Raw Handler。
2. 注册独立 WebSocket 路由。
3. 注入 Centrifugo Node 或必要的消息接口。
4. 注册 Raw Handler 配置。
5. 支持启用和禁用。
6. 在应用关闭时清理 Raw Handler。
7. 保证原生 Handler 不受影响。

不要直接认定上述文件在所有 Centrifugo 版本中都存在，必须先阅读当前仓库。

---

# 13. 配置设计

建议新增以下配置项：

    raw_device:
      enabled: true

      path: /socket

      max_connections: 100000

      max_message_size: 65536

      read_timeout: 120s

      write_timeout: 10s

      idle_timeout: 300s

      auth_timeout: 10s

      auth_channel: "$device:auth"

      event_channel_prefix: "$device:"

      command_channel_suffix: ":cmd"

      connection_response_prefix: "$connection:"

以上为初始设计提案，不是 Centrifugo 官方配置。

要求：

- 提供默认值。
- 支持配置校验。
- 支持关闭 Raw Handler。
- 不影响 Centrifugo 原有配置。
- 配置错误时给出明确错误提示。
- 不允许使用不安全的默认认证策略。

---

# 14. 技术实现要求

## 14.1 版本锁定

正式编码前，必须确认：

- Centrifugo 的具体版本或 Git Tag。
- centrifuge 核心库版本。
- Go 版本。
- Redis Broker 使用方式。
- 当前项目使用的 WebSocket 库。

不得直接使用未经确认的 master 分支 API。

## 14.2 API 源码核查

AI 必须首先核查以下内容：

1. Centrifugo Node 的初始化方式。
2. Node.Publish 的真实函数签名。
3. 是否存在 Node.Subscribe。
4. 如果存在，Subscribe 的真实函数签名。
5. PublicationEvent 的真实结构。
6. 订阅取消方式。
7. Redis Broker 跨节点消息分发机制。
8. 应用 Shutdown 生命周期。
9. 当前 HTTP 路由注册方式。
10. Centrifugo 原生 WebSocket Handler 的实现位置。

如果某个接口不存在：

- 不得自行编造。
- 不得只写一个无法编译的伪代码接口。
- 必须给出当前版本可用的替代实现。
- 说明替代实现的维护成本和限制。

## 14.3 WebSocket 实现要求

必须考虑：

- 并发安全
- 单连接写锁
- 读写超时
- Ping/Pong
- 最大消息大小
- 连接取消
- 优雅关闭
- 资源清理
- 慢消费者处理
- 消息队列上限

## 14.4 代码质量

要求：

- 使用 Go 惯用写法。
- 采用清晰的模块职责划分。
- 避免过度抽象。
- 避免不必要的全局变量。
- 关键逻辑必须有单元测试。
- 错误必须显式处理。
- 不允许静默忽略错误。
- 不允许无限制创建 Goroutine。
- 不允许无界消息队列。
- 不允许重复实现已有的 Centrifugo 能力。

---

# 15. 测试方案

## 15.1 单元测试

必须覆盖：

- connection_id 生成
- Session 状态变化
- 设备 ID 绑定
- 认证成功
- 认证失败
- 认证超时
- 重复认证响应
- 连接关闭
- 订阅取消
- 并发写入
- Envelope 编解码
- 消息类型处理

## 15.2 WebSocket 集成测试

使用模拟设备客户端。

验证：

1. 能够通过 `/socket` 建立连接。
2. 能够发送旧设备 JSON。
3. Raw Handler 能够收到原始消息。
4. 消息能够进入 Centrifugo 频道。
5. PHP 模拟消费者能够收到消息。
6. PHP 能够返回认证结果。
7. Raw Handler 能够将认证响应写回设备。
8. 认证成功后设备能够发送业务消息。
9. PHP 能够向设备命令频道发布消息。
10. 设备能够收到原始 JSON。

## 15.3 消息原样性测试

重点测试：

发送：

    {"a":1,"b":"hello","c":{"x":true}}

接收：

    {"a":1,"b":"hello","c":{"x":true}}

必须保证内层业务 JSON 的字节内容没有被重新序列化修改。

如果启用 Binary Frame，也需要测试二进制消息原样传输。

## 15.4 安全测试

必须覆盖：

- 未认证设备不能进入业务频道。
- 设备不能指定任意频道。
- 设备不能伪造 device_id。
- 不同连接的认证响应不能串线。
- 认证失败不能建立命令订阅。
- 超大消息被拒绝。
- 高频消息受到限制。
- 非法消息不会导致服务崩溃。

## 15.5 多节点测试

至少启动两个 Centrifugo 节点和一个 Redis。

测试：

1. 设备连接 Node 1。
2. PHP 通过 Node 2 发布设备命令。
3. Node 1 能够收到命令。
4. Node 1 能够将命令发送给设备。
5. 设备上行消息能够被 PHP 消费。
6. 多连接情况下消息不会错误发送。
7. 节点重启后连接能够重新建立。

---

# 16. 分阶段开发计划

必须按阶段实施，不允许未经验证直接完成全部改造。

## M0：源码分析与技术可行性验证

目标：

确认当前 Centrifugo 版本是否能够支持所需 Raw Handler 架构。

工作内容：

- 确认版本和依赖。
- 阅读 Node 初始化代码。
- 核查 Publish API。
- 核查 Subscribe 能力。
- 核查 Redis Broker。
- 阅读原生 WebSocket Handler。
- 确认路由注册位置。
- 输出源码分析报告。

交付物：

    docs/
      architecture-analysis.md
      api-verification.md
      implementation-plan.md

验收标准：

所有关键 API 都有源码依据，不存在虚构接口。

## M1：Raw WebSocket 最小原型

目标：

实现最基本的双向消息转发。

工作内容：

- 创建 Raw WebSocket Handler。
- 注册 `/socket`。
- 建立 WebSocket 连接。
- 接收原始 JSON。
- 发布到指定频道。
- 订阅指定命令频道。
- 将命令原样写回设备。

暂时不实现完整设备认证。

验收标准：

模拟设备能够完成双向原始 JSON 消息转发。

## M2：设备认证与连接管理

目标：

实现完整的设备登录流程。

工作内容：

- connection_id
- 临时认证响应频道
- PHP 认证流程
- device_id 绑定
- Session 状态管理
- 认证超时
- 设备命令频道订阅
- 断开清理
- 重复连接处理

验收标准：

多个设备同时登录，认证响应不串线；未认证设备无法进入业务频道。

## M3：Redis 多节点支持

目标：

支持多个 Centrifugo 节点分布式接入设备。

工作内容：

- Redis Broker 验证
- 跨节点发布和订阅
- 多节点连接管理
- 多连接命令投递策略
- 节点关闭和重启测试

验收标准：

设备连接在 Node 1，PHP 从 Node 2 发布命令，设备仍然可以收到命令。

## M4：安全性、可观测性和性能优化

目标：

满足生产环境使用要求。

工作内容：

- 限流
- 消息大小限制
- 连接数量限制
- Ping/Pong
- 指标
- 日志
- 优雅关闭
- 压力测试
- 内存和 Goroutine 优化

验收标准：

达到约定的并发连接数和消息吞吐量，并且无明显资源泄漏。

## M5：生产集成

目标：

与现有 PHP EasySwoole 系统正式集成。

工作内容：

- PHP 实时消费者
- 设备认证业务对接
- 设备事件处理
- 设备远程命令发布
- 生产配置
- 部署文档
- 回滚方案

验收标准：

旧设备无需升级即可通过新系统正常连接，原有业务流程保持兼容。

---

# 17. 非目标范围

以下内容不属于第一阶段的开发目标：

1. 修改设备端程序。
2. 重新设计设备业务 JSON 协议。
3. 让设备直接使用 Centrifugo 官方 SDK。
4. 将设备强制包装为 Centrifugo 原生 Client。
5. 修改 Centrifugo 原生客户端协议。
6. 重写现有 PHP 设备业务逻辑。
7. 第一阶段就实现完整可靠消息队列。
8. 第一阶段就实现复杂设备在线状态统计平台。
9. 自行实现 Centrifugo Broker。
10. 未经验证修改 Centrifugo 核心消息分发机制。

---

# 18. 需要进一步确认的技术问题

以下内容必须在开发前通过源码分析或实验确定。

| 问题 | 要求 |
|---|---|
| Centrifugo 版本 | 确定具体 Git Tag |
| Node.Publish | 确认真实 API |
| Node.Subscribe | 确认是否存在及具体签名 |
| 服务端订阅 | 确认是否支持 Raw Handler 使用 |
| Redis Broker | 确认跨节点订阅投递语义 |
| 多连接 | 确定一条命令是否允许被多个连接收到 |
| PHP 消费 | 确定 Centrifugo Client Protocol 实现方案 |
| 消息可靠性 | 明确普通 Publication 的丢失风险 |
| 连接状态 | 确定是否需要同步到 PHP |
| 二进制消息 | 确定是否需要支持 Binary Frame |

AI 不得自行假设这些问题已经解决。

---

# 19. AI 编程工具执行规范

本文件是本项目的核心需求文档。

AI 开发工具必须遵守以下规则。

## 19.1 开发前

首先阅读：

- 本需求文档
- Centrifugo 项目目录
- 当前 Go 版本
- go.mod
- 当前配置系统
- 当前应用初始化流程
- 原生 WebSocket Handler
- Broker 和 Node 相关源码

在没有完成源码分析之前，不允许直接开始大规模编码。

## 19.2 架构约束

必须遵守：

- Raw Handler 独立实现。
- 不破坏原生 WebSocket Handler。
- 不修改设备原有业务协议。
- 不让设备指定任意频道。
- 不让 Raw Handler 承担 PHP 业务认证。
- 不把 PHP Server SDK 当作实时订阅 SDK。
- 不虚构 Centrifugo API。
- 不把伪代码当作可编译代码。
- 不将普通 PUB/SUB 描述为可靠消息队列。

## 19.3 开发过程

每个阶段必须：

1. 先分析当前代码。
2. 给出实施计划。
3. 明确需要修改和新增的文件。
4. 完成代码。
5. 执行格式化。
6. 执行单元测试。
7. 执行必要的集成测试。
8. 检查原生 Centrifugo 功能是否受到影响。
9. 更新相关技术文档。

未经确认，不得擅自扩大本阶段范围。

## 19.4 输出要求

每个阶段完成后必须提供：

- 实现内容
- 修改文件列表
- 核心设计说明
- 测试结果
- 已知问题
- 未完成事项
- 下一阶段建议

如果发现原设计在当前 Centrifugo 版本下无法实现，必须先解释原因并提出替代方案，不允许擅自改变架构后直接继续开发。

---

# 20. 最终验收标准

项目最终必须满足：

- [ ] 旧设备无需升级即可连接。
- [ ] 旧设备继续使用原始 WebSocket JSON 协议。
- [ ] Raw Handler 与 Centrifugo 原生 Handler 独立。
- [ ] React 管理后台继续使用原生 Centrifugo SDK。
- [ ] 设备登录由 PHP 现有业务逻辑完成。
- [ ] 设备认证结果可以准确返回对应连接。
- [ ] 设备身份由 PHP 认证结果绑定。
- [ ] 未认证设备不能进入业务频道。
- [ ] 设备上行消息可以转发给 PHP。
- [ ] PHP 可以向指定设备发布命令。
- [ ] 设备下行消息保持原始 JSON 格式。
- [ ] 支持设备断线和重连。
- [ ] 支持多个设备同时连接。
- [ ] 支持 Redis Broker 跨节点消息分发。
- [ ] 不存在连接资源泄漏。
- [ ] 不存在明显的并发写入问题。
- [ ] 关键逻辑具备自动化测试。
- [ ] 具备必要的日志和监控指标。
- [ ] Centrifugo 原生功能不受影响。
- [ ] 所有依赖 API 都经过实际源码核查。

---

# 21. 项目最终架构总结

本项目的核心思想是：

**在 Centrifugo 中增加一种新的 WebSocket 接入协议，而不是改变 Centrifugo 原有协议。**

旧设备：

    原始 WebSocket
        |
        v
    Raw Handler
        |
        v
    Centrifugo Node / Broker
        |
        v
    PHP EasySwoole

React 管理后台：

    Centrifugo 官方 SDK
        |
        v
    Centrifugo 原生 WebSocket Handler
        |
        v
    Centrifugo Node / Broker

PHP 负责设备身份认证和业务处理。

Raw Handler 负责兼容旧设备、连接管理和原始消息转发。

Centrifugo 负责实时消息分发和跨节点通信。

整个改造必须以兼容现有设备、尽量减少 Centrifugo 核心修改、保持原生功能不受影响为最高优先级。