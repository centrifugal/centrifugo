# Tasks

- [x] Task 1: M0 源码分析、可行性验证与协议冻结：以当前工作区版本确认所有关键 API 和开放决策，未完成前不得开始 Raw Handler 大规模编码。
  - [x] SubTask 1.1: 固定实际 Git 基线、Go、`centrifuge`、WebSocket 和 Redis 依赖版本，记录现有工作区修改，确认 Node 初始化、Publish、服务端订阅、取消订阅、Publication 结构和 Shutdown 生命周期。
  - [x] SubTask 1.2: 验证 Raw Handler 可用的订阅接入点；重点解决当前 `Node.Subscribe` 不是任意 Publication 回调的问题，比较现有扩展机制与最小 Broker/Node 扩展方案，不虚构 API。
  - [x] SubTask 1.3: 通过源码或小实验确认 Redis 跨节点广播、同频道多节点订阅、重复连接投递和至少一次/至多一次语义，明确多连接重复命令风险。
  - [x] SubTask 1.4: 与需求方冻结认证 Envelope、原始响应 Payload 编码、首条认证消息规则、Binary Frame 范围、多连接策略、PHP 消费方式和上下线通知范围，并回写 `spec.md`。
  - [x] SubTask 1.5: 按 `docs/feat.md` 要求形成 `architecture-analysis.md`、`api-verification.md`、`implementation-plan.md`，所有结论附源码位置或实验依据；若需改变架构，先请求确认。

- [x] Task 2: M1 Raw WebSocket 最小双向原型：完成独立接入、配置和消息适配，仅在默认关闭且受控测试配置下开放原型能力。
  - [x] SubTask 2.1: 在 `internal/configtypes/types.go`、`internal/config/config.go`、`internal/config/validate.go` 增加 Raw Device 配置、默认值、元数据和校验测试；默认禁用，路径和限制非法时明确报错。
  - [x] SubTask 2.2: 新建 `internal/rawdevice/`，实现独立 WebSocket 握手、文本消息读取、原始 Payload Envelope、写序列化、基础超时和消息大小限制，不修改原生 Handler 协议。
  - [x] SubTask 2.3: 按 M1 已批准方案实现 Node/Broker 发布订阅适配，优先通过 `Setupper`、`MuxExtender` 和 Lifecycle 接入，并在 `main.go` 注册扩展；扩展点不足时只做经批准的最小 App 修改。
  - [x] SubTask 2.4: 使用模拟设备和模拟频道消费者验证 `/socket` 双向原始 JSON、Envelope 不泄露到设备、字节原样性、非法消息和超限消息处理，并验证原生 `/connection/websocket` 仍可用。

- [x] Task 3: M2 设备认证与连接管理：实现完整登录协调、设备身份绑定和并发安全 Session 生命周期。
  - [x] SubTask 3.1: 实现安全随机 `connection_id`、Session 状态机、并发安全连接与设备映射，以及已冻结的同设备多连接策略。
  - [x] SubTask 3.2: 实现 `$device:auth`、连接独立响应频道、PHP 认证响应解码、原始认证响应写回、认证超时、失败策略、重复/迟到响应防护。
  - [x] SubTask 3.3: 认证成功后绑定可信 `device_id`、建立 `$device:{device_id}:cmd` 订阅，并将后续上行发布到 `$device:{device_id}:event`；认证前禁止进入业务频道。
  - [x] SubTask 3.4: 实现断开、认证失败、写失败和重连时的订阅、定时器、Goroutine、队列及映射清理，所有删除按 `connection_id` 校验。
  - [x] SubTask 3.5: 覆盖状态迁移、认证成功/失败/超时、并发认证隔离、伪造 device_id、重复连接、并发写和清理等单元与 WebSocket 集成测试。

- [x] Task 4: M3 Redis 多节点支持：验证并实现跨节点设备事件和命令投递，确保多连接行为符合已冻结策略。
  - [x] SubTask 4.1: 建立至少两个 Centrifugo 节点和一个 Redis 的可重复集成测试环境。
  - [x] SubTask 4.2: 验证设备连接 Node 1、PHP 经 Node 2 发布命令的下行链路，以及设备上行经 PHP 模拟消费者接收的链路。
  - [x] SubTask 4.3: 验证同设备多连接、无目标本地连接节点、重复订阅、节点关闭/重启和设备重连，检查错误投递、重复投递和资源泄漏。
  - [x] SubTask 4.4: 将实测投递与丢失语义写入测试和技术说明，不将普通 PUB/SUB 宣称成可靠消息队列。

- [x] Task 5: M4 安全、可观测性和生产加固：在功能链路稳定后补齐限制、监控、优雅关闭和性能验证。
  - [x] SubTask 5.1: 完成总连接数、未认证连接数、可选单设备连接数、消息大小、认证/消息/IP 连接限流，以及 Read/Write/Idle/Auth Timeout、Ping/Pong 和 Origin 策略。
  - [x] SubTask 5.2: 完成有界写队列、慢消费者处理、写失败清理、无界 Goroutine 防护和与 App/Node/Broker 协调的优雅关闭。
  - [x] SubTask 5.3: 复用现有日志和 Prometheus 体系，增加规格要求的连接、认证、消息、错误和订阅指标，确保普通日志不输出敏感信息。
  - [x] SubTask 5.4: 执行安全测试、压力测试、竞态检查和资源泄漏检查，按需求方确认的并发连接数和吞吐量记录结果，未确认性能目标前不虚构验收数值。

- [x] Task 6: 整体验收与 PHP 联调准备：验证全部外部契约和原生兼容性，不直接实现外部 PHP 仓库。
  - [x] SubTask 6.1: 使用模拟 PHP EasySwoole 消费者完成认证、事件、命令及原始响应的端到端契约测试，整理 PHP 实时消费与 Server API 发布所需字段和频道。
  - [x] SubTask 6.2: 运行 Raw Device 全部单元/集成/多节点测试以及现有 App、Config、原生 WebSocket 和 Server API 回归测试。
  - [x] SubTask 6.3: 汇总实现内容、修改文件、核心设计、测试结果、已知消息丢失风险、未完成事项和生产联调/回滚注意点，逐项核对 `checklist.md`。

# Task Dependencies

- Task 2 depends on Task 1；订阅接入点和线协议未冻结时不得提前实施。
- Task 3 depends on Task 2。
- Task 4 depends on Task 3；Redis 语义预研已在 Task 1 完成，可减少返工。
- Task 5 depends on Task 3，多节点关闭与重连加固部分同时 depends on Task 4。
- Task 6 depends on Task 4 and Task 5。
- Task 1 各源码调查子任务可并行；SubTask 1.4 的业务决策与源码调查可并行，但其结论必须在 Task 2 前统一冻结。
