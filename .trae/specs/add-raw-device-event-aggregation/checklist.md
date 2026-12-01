# Checklist

- [x] `Envelope` 新增 `event_id` 字段，仅已认证业务上行消息携带，认证请求/认证响应/下行命令 Envelope 的字节契约保持不变。
- [x] `event_id` 由服务端 UUIDv7 生成，设备 payload 中自带的 ID 不参与事件标识。
- [x] 已认证设备业务消息对设备专属频道与汇总频道使用同一份 Envelope 字节，`event_id`、`connection_id`、`device_id`、`message_type`、`payload` 完全一致。
- [x] 汇总频道只接收已认证业务消息，未认证、认证失败、认证中消息均不会触发汇总发布。
- [x] `raw_device.aggregate_channel` 默认 `$device:events`，设置为空字符串时可完全关闭汇总发布。
- [x] 设备专属频道 `$device:{device_id}:event` 的频道名称、发布方向与原有字段语义不变，仅附加 `event_id`；payload 原始字节未被重写。
- [x] 汇总频道发布失败与设备专属频道发布失败分别记录，不级联回滚、不重复发布，日志包含 `event_id`/`device_id`/`channel` 且不含完整敏感 payload。
- [x] 启动时校验汇总频道必须位于 `channel.private_prefix` 下，且不与认证频道或命令频道命名冲突，非法配置启动失败。
- [x] 未授权客户端在没有有效订阅 Token 时无法订阅汇总频道（依赖 Centrifugo 既有私有频道校验），普通设备无法通过 Raw Handler 订阅任何业务频道。
- [x] 新增 `raw_device_aggregate_publish_total{result}` 指标，success/error 分支均被覆盖，单元测试环境无指标时 nil 安全。
- [x] `raw_device` 单元测试、Raw Device WebSocket 集成测试、契约逐字节测试、Redis 多节点测试回归通过；新增测试覆盖双发布、汇总关闭、部分失败、权限校验。
- [x] `gofmt`、`go vet`、`go test ./internal/rawdevice/... ./internal/config/...` 执行成功；受外部依赖限制无法运行的测试已明确说明。
- [x] `docs/raw_device/connection.md` 已补充 `$device:events`、`aggregate_channel` 配置、Queue Consumer 订阅 Token 与单实例部署、消息可能丢失的说明。
- [x] 工作区中用户已有的无关修改未被回滚、覆盖或清理。
