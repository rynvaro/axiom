<div align="center">
  <img src="docs/assets/logo.svg" alt="Axiom Logo" width="110" />
  <h1>Axiom</h1>
  <p><strong>一个最小化、可扩展的 AI Agent 执行内核。</strong></p>
  <p>Minimal by design. Extensible by nature.</p>
  <p><a href="README.md">English</a> | 简体中文</p>
</div>

> **状态：** 可 import 的 Go 模块，内核已可运行，附离线示例（Issue #9、#10）；API 为 pre-v1、未发布，尚无稳定 API。

Axiom 是独立发布、可嵌入的 Agent 执行内核。它负责一次 Agent Run 的基础执行机制：模型交互、工具协调、状态转换、上下文组装、执行限制和事件。

借鉴操作系统内核的机制与策略分离思想，Axiom 并不是完整的 Agent 产品、界面、托管服务或编排框架。上层应用和可选扩展在内核之上独立演进。

## 设计原则

- 最小而完备：能够独立完成有限的模型与工具调用循环。
- 机制优先于策略：业务规则留在外围。
- 依赖倒置：依赖契约，不依赖具体模型、协议、存储。
- 可组合、可嵌入：应用按需组装。
- 独立演进：独立发布，由真实集成需求推动更新。
- 可测试：使用确定性的模拟模型和工具离线验证。

## 架构

![Axiom 内核架构](docs/assets/diagrams/architecture.svg)

箭头表示运行时交互，不是代码依赖方向。适配器实现内核定义的契约，由应用组装。

## 快速开始

需要 Go 1.26 或更高版本，模块路径为 `github.com/rynvaro/axiom`。首次克隆仓库、安装 Go 工具链和下载模块依赖可能需要联网；依赖就绪后，示例本身无需网络请求或 API Key，使用的是脚本模型。

```sh
git clone https://github.com/rynvaro/axiom.git
cd axiom
go run ./examples/calculator
```

依赖就绪后，在仓库根目录可用 `GOPROXY=off go run ./examples/calculator` 检查离线运行。

代表性输出（每次运行的 Run ID 不同；Token 数量是脚本提供的模拟数据，而非真实模型计量）：

```
run 7cfd34e26d513fe2871505244274cd29 started in session s1
[1] run.started
[2] model.started
[3] model.completed (scripted usage: 10 in, 5 out)
[4] message.completed "" (1 tool call)
[5] tool.started call-1
[6] tool.completed call-1
[7] model.started
[8] message.delta "12 + 30 = "
[9] message.delta "42."
[10] model.completed (scripted usage: 10 in, 5 out)
[11] message.completed "12 + 30 = 42."
[12] run.completed
final: 12 + 30 = 42.
scripted usage: 2 model invocations, 20 input tokens, 10 output tokens, 30 total tokens
```

完整可运行源码见 [examples/calculator/main.go](examples/calculator/main.go)。核心写法（略有删节）：

```go
ctx := context.Background()
registry := tool.NewStaticRegistry()
if err := registry.Register(calculatorDefinition(), calculatorExecutor{}); err != nil {
	log.Fatalf("register calculator: %v", err)
}
kernel, err := axiom.NewKernel(&scriptedModel{}, registry, memory.New())
if err != nil {
	log.Fatalf("new kernel: %v", err)
}

handle, err := kernel.Start(ctx, domain.RunRequest{
	SessionID: "s1",
	Agent: domain.AgentDefinition{
		ID:           "calculator-agent",
		Instructions: "You are a calculator assistant. Use the calculator tool for arithmetic.",
		ModelRef:     "scripted",
		AllowedTools: []string{"calculator"},
		DefaultLimits: domain.RunLimits{
			MaxSteps: 10,
			Timeout:  30 * time.Second,
		},
	},
	Input: "What is 12 + 30?",
})
if err != nil {
	log.Fatalf("start run: %v", err)
}

for {
	ev, err := handle.Events().Next(context.Background())
	if err == io.EOF {
		break
	}
	if err != nil {
		log.Printf("read event: %v", err)
		_ = handle.Events().Close()
		break
	}
	fmt.Printf("[%d] %s\n", ev.Sequence, ev.Type)
	if ev.Type == event.EventRunCompleted || ev.Type == event.EventRunFailed || ev.Type == event.EventRunCancelled {
		break
	}
}

waitCtx, cancelWait := context.WithTimeout(context.Background(), 45*time.Second)
defer cancelWait()
result, err := handle.Wait(waitCtx)
if err != nil {
	log.Fatalf("wait for run: %v", err)
}
if result.Status != domain.RunStatusCompleted || result.Final == nil {
	log.Fatalf("run ended as %s: %v", result.Status, result.Failure)
}
fmt.Println(result.Final.Text) // 12 + 30 = 42.
```

`calculatorDefinition`、`calculatorExecutor` 与 `scriptedModel` 是示例本地的辅助定义，见 [examples/calculator/main.go](examples/calculator/main.go)；内核本身只认 `tool.Registry`、`model.Model` 与 `store.Store` 这几个接口。宿主从这些接口组装内核，内核从不导入适配器。

各处 context 的作用不同。传给 `Start` 的 context 是 Run 的生命周期：取消它会取消 Run；父级 deadline 或 Run 的 `Timeout` 到时会以 `limit_exceeded` 失败。传给 `Events().Next` 的 context 只管本次读取：取消它只会停掉这次读，不影响 Run。传给 `Wait` 的 context 只取消这次等待；Run 继续跑，之后再调 `Wait` 仍能拿到结果。`GetRun` 读取最近一次成功提交到 Store 的快照；`Cancel` 只有第一次被接受的请求返回 true，但不保证 Run 最终为 Cancelled。事件消费提前停止、关闭或溢出不会取消 Run；`Wait` 仍是最终结果的权威来源。`Wait` 返回 nil error 仅表示等待成功，还需检查 Run 状态和 Final。

API 为 pre-v1、未发布：正式发布前签名可能变化。不含任何真实模型或供应商集成，也暂无可安装的发布 tag。

## v0.0.1 已实现

领域模型（Agent、Session、Run、Step、Message）、状态机驱动的执行循环、模型与工具接口、串行工具调用、流式事件、内存状态、超时与取消、离线测试与最小运行示例。

MCP、RAG、长期记忆、语义压缩、跨进程恢复、审批策略、分布式调度、多 Agent、HTTP/SSE 服务和 UI 不属于第一版。未来必要的通用机制可加入内核，具体实现仍然可选。

## 文档

| 文档 | 内容 |
| --- | --- |
| [架构设计](docs/zh-CN/architecture.md) | 边界、组件、扩展 |
| [执行规范](docs/zh-CN/spec.md) | 契约、生命周期、流式输出和验收 |
| [路线图](docs/zh-CN/roadmap.md) | 渐进式开发 |
| [开发约束](AGENTS.md) | 人类及 AI 贡献者规范（英文权威版本） |
| [贡献指南](docs/zh-CN/contributing.md) | Issue、分支、PR 和审查流程 |

英文是设计的权威版本。中文同步维护。内核采用 Go（最低 Go 1.26），Module 为 `github.com/rynvaro/axiom`，详见[技术决策](docs/zh-CN/decisions/0001-go.md)。包划分遵循[提案 0002](docs/proposals/0002-package-architecture.md)：`domain`（共享执行词汇——身份、配置、记录、生命周期、Usage、错误、校验、拷贝辅助；仅标准库）、`store`（持久化接口：Store 接口与 Commit 信封；`store.TerminalHistory` 是共用的终态发布规则，`store/memory` 是内存适配器）、`model`（模型接口：Model/Stream 接口、Request/Event/FinishReason；测试用的确定性脚本模拟模型在 model_fake_test.go）、`tool`（工具接口：Registry/Executor 接口、ErrToolInvariant、StaticRegistry、严格的 Draft 2020-12 子集校验，含一次编译的 Prepare/PreparedValidator，后端为 santhosh-tekuri/jsonschema/v6）、`event`（Run 事件流：Stream/Event/Type、流哨兵、有界进程内 RunStream）与根包 `axiom`（Kernel，含 Start/GetRun、RunHandle 接口与执行引擎）。适配器依赖这些契约；内核不导入适配器包。不新增投机性包。

## 开发验证

不使用 GitHub Actions。提交或更新 PR 前请在本地运行以下检查，并报告 Go 版本与实际结果；有条件时同时在 Go 1.26 和 Go 1.27 上验证。

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test ./...
go test -race ./...
go build ./...
```

## 许可证

Axiom 采用 [Apache License, Version 2.0](LICENSE)（`Apache-2.0`）。以英文许可证正文为准。
