# Centrifugo 启动链路

> 预览方式：右键本文件 → **Open with Preview Enhanced**（需安装 Markdown Preview Enhanced 扩展）

## 主链路

- [main()](../main.go#L23) — 程序入口，创建 cobra root cmd，注入 Extension（rawdevice.New()），注册子命令
  - [app.Centrifugo()](../internal/app/cmd.go#L9) — 构建默认命令：flags + Run 闭包
  - [cli.Serve() 等子命令注册](../main.go#L24)
  - [root.Execute()](../main.go#L34) — 分发命令，默认走 Run 分支
- [Run()](../internal/app/run.go#L27) — 进程级循环（runner），支持 --watch-config-file 在同一进程里重建 App
  - [run()](../internal/app/run.go#L76) — 创建 runner，for 循环每次调 runApp()；重建时 restoreEnviron 恢复环境
    - [runApp()](../internal/app/run.go#L153) — 单个 App 的完整生命周期
      - [loadDotEnv()](../internal/app/run.go#L157) — .env 已存在的变量不覆盖
      - [watchBaseline()](../internal/app/run.go#L158) — --watch-config-file 时保存当前 config 快照
      - [New()](../internal/app/app.go#L216) — 构建阶段[(详情)](#new-app-go)
      - [Start()](../internal/app/lifecycle.go#L259) — 运行阶段（绑定监听 + serve）
      - [Wait()](../internal/app/lifecycle.go#L347) — 阻塞等待：信号 / restart channel / ExitRequested
      - [Shutdown()](../internal/app/lifecycle.go#L426) — 9 步停机，带 timeout 保护
      - [Close()](../internal/app/lifecycle.go#L794) — 停 signal、关 log writers

---

## New() {#new-app-go}

- [New()](../internal/app/app.go#L216) — phase 容器，顺序执行 phase，出错 cleanupFailedNew 倒序回滚
  - [setupConfigAndLogging](../internal/app/app.go#L292) — 加载 .env + config（flag > env > file），搭 zerolog，写 PID，设 maxprocs，打 banner
  - [setupContainer](../internal/app/app.go#L389) — 校验 config，建 config.Container，建独立的 metricsRegistry
  - [setupProxies](../internal/app/app.go#L427) — buildProxyMap：connect / refresh / subscribe / publish / rpc / sub_refresh
  - [setupNode](../internal/app/app.go#L441) — centrifuge.New() + 可选 OpenTelemetry tracing
  - [setupEngines](../internal/app/engine.go#L23) — configureEngines + configureMapBroker
  - [setupHandlers](../internal/app/app.go#L478) — JWT verifiers + clientHandler + 3 个 API Executor + 扩展 Setup
  - [setupServices](../internal/app/app.go#L566) — consumers（ingest manager）+ graphite + usage + notify handlers

---

## Start() 启动

- [Start()](../internal/app/lifecycle.go#L259) — 持 startMu，保证 Shutdown 能等它完整返回
  - [eachExtension(MuxExtender)](../internal/app/extension.go#L36) — 扩展 ExtendMux 阶段，往 muxCtx.routes 填 Route
  - [buildHTTPServers()](../internal/app/mux.go#L505) — 组装 mux + middlewares，提前 net.Listen 但还没 accept
  - [buildGRPCAPIServer / buildGRPCUniServer](../internal/app/lifecycle.go#L283) — 可选，同样先 bind 再跑
  - [node.Run()](../internal/app/lifecycle.go#L299) — centrifuge 库内部循环，跑 broker / presence manager / engine / controller
  - [services.Run + ingest.Run](../internal/app/lifecycle.go#L309) — 启动所有 service manager（goroutine 跑）
  - [signal.Notify](../internal/app/lifecycle.go#L318) — 订阅 SIGHUP / SIGINT / SIGTERM
  - [serve()](../internal/app/lifecycle.go#L887) — HTTP / gRPC / ACME / HTTP3 / WebTransport 真正开始 accept

---

## Shutdown() 关闭

- [shutdown()](../internal/app/lifecycle.go#L433) — 整个受 shutdown.timeout 限制，单步超时记日志带 goroutine stack 后跳过
  1. [lifecycle.quiesce()](../internal/app/lifecycle.go#L178) — stopping=true，ctx cancel，拒绝新 producer
  2. [等 startMu 释放](../internal/app/lifecycle.go#L451) — Start 还在跑就等它完整退出
  3. [servers stop](../internal/app/lifecycle.go#L459) — gRPC GracefulStop + HTTP Shutdown（不等 streaming 断完）
  4. [consumers drain](../internal/app/lifecycle.go#L463) — ingestCancel + 每个 consumer.Close 并发
  5. [producers wait](../internal/app/lifecycle.go#L472) — lifecycle.wg.Wait()（Lifecycle.Go 启动的）
  6. [node.Shutdown](../internal/app/lifecycle.go#L482) — 断所有客户端，关 engine
  7. [servers finish](../internal/app/lifecycle.go#L493) — 等 serversDone；超时 force close
  8. [services stop](../internal/app/lifecycle.go#L501) — serviceCancel + 等 serviceDone
  9. [stop steps 倒序](../internal/app/lifecycle.go#L507) — 注册顺序倒序：proxyMap → tracer → broker → redis shards → pid file …

---

## 关键跳转索引

| 目的 | 点击（直接跳行） |
|---|---|
| 改启动流程 | [app.go New() @ 216](../internal/app/app.go#L216) |
| 加 engine / broker | [engine.go configureEngines() @ 23](../internal/app/engine.go#L23) |
| 加 HTTP 端点 | [extension.go MuxExtender @ 36](../internal/app/extension.go#L36) |
| 改中间件链 | [mux.go Mux() @ 110](../internal/app/mux.go#L110) |
| 注册停机清理 | [lifecycle.go OnStop @ 94](../internal/app/lifecycle.go#L94) |
| 跑后台 producer | [lifecycle.go Go @ 111](../internal/app/lifecycle.go#L111) |
| 触发优雅退出 | [lifecycle.go Exit @ 144](../internal/app/lifecycle.go#L144) |
| 改 shutdown 步骤 | [lifecycle.go shutdown() @ 433](../internal/app/lifecycle.go#L433) |
| 扩展接入示例 | [main.go @ 24](../main.go#L24) |
| HTTP 路由 | [handler.go @ 41](../internal/api/handler.go#L41) |
