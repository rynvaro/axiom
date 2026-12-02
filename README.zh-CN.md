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

## 快速开始

### 运行离线示例

需要 **Go 1.26+**，模块路径为 `github.com/rynvaro/axiom`。首次下载 Go 工具链和模块依赖可能需要联网，示例本身无需联网或 API Key。

```sh
git clone https://github.com/rynvaro/axiom.git
cd axiom
go run ./examples/calculator
```

关键输出（省略其他事件）：

```text
...
[5] tool.started call-1
[6] tool.completed call-1
...
[8] message.delta "12 + 30 = "
[9] message.delta "42."
...
[12] run.completed
final: 12 + 30 = 42.
```

脚本模型请求调用计算器，Axiom 执行工具，模型随后流式返回答案。完整输出中的 Token 数量是脚本数据，并非真实模型计量。依赖就绪后，可用 `GOPROXY=off go run ./examples/calculator` 检查离线运行。

[完整可运行示例 →](examples/calculator/main.go)

### 集成 Axiom

![Axiom 公共 API 使用关系](docs/assets/diagrams/usage.svg)

宿主提供 `model.Model`、`tool.Registry` 和 `store.Store`，Axiom 负责执行循环。以下代码是在 Go 函数中依次执行的步骤，使用 [main.go](examples/calculator/main.go) 中示例本地的 `calculatorDefinition`、`calculatorExecutor` 和 `scriptedModel`。代码展示真实的公共 API；完整示例包含 import 和适配器实现。

**1. 注册工具并创建 Kernel**

工具定义包含 JSON Schema，Executor 负责执行操作。注入模型、工具注册表和内存 Store。

```go
registry := tool.NewStaticRegistry()
if err := registry.Register(calculatorDefinition(), calculatorExecutor{}); err != nil {
	log.Fatal(err)
}

kernel, err := axiom.NewKernel(&scriptedModel{}, registry, memory.New())
if err != nil {
	log.Fatal(err)
}
```

**2. 定义 Agent 并启动 Run**

指定模型、允许使用的工具和执行限制。Session 标识会话，返回的 Handle 标识本次 Run。

```go
agent := domain.AgentDefinition{
	ID:           "calculator-agent",
	Instructions: "Use the calculator for arithmetic.",
	ModelRef:     "scripted",
	AllowedTools: []string{"calculator"},
	DefaultLimits: domain.RunLimits{
		MaxSteps: 10,
		Timeout:  30 * time.Second,
	},
}

handle, err := kernel.Start(context.Background(), domain.RunRequest{
	SessionID: "s1",
	Agent:     agent,
	Input:     "What is 12 + 30?",
})
if err != nil {
	log.Fatal(err)
}
```

**3. 消费流式文本（可选）**

文本 Delta 是临时输出。读取事件直到 EOF 或读取错误，然后解除消费端连接。关闭事件流、取消读取或缓冲区溢出都不会取消 Run。

```go
events := handle.Events()
for {
	ev, err := events.Next(context.Background())
	if err == io.EOF {
		break
	}
	if err != nil {
		log.Printf("read event: %v", err)
		break
	}
	if ev.Type == event.EventMessageDelta {
		fmt.Print(ev.Delta)
	}
}
_ = events.Close()
fmt.Println()
```

**4. 获取最终结果**

独立于事件消费等待结果。返回 nil error 只表示等待成功，并不代表 Run 执行成功；仍需检查终态和最终消息。

```go
waitCtx, cancelWait := context.WithTimeout(context.Background(), 45*time.Second)
defer cancelWait()

result, err := handle.Wait(waitCtx)
if err != nil {
	log.Fatal(err)
}
if result.Status != domain.RunStatusCompleted || result.Final == nil {
	log.Fatalf("run ended as %s: %v", result.Status, result.Failure)
}

fmt.Println(result.Final.Text) // 12 + 30 = 42.
```

### 核心 API

| API | 用途 |
| --- | --- |
| `axiom.NewKernel(model, registry, store)` | 组装注入的依赖。 |
| `kernel.Start(ctx, request)` | 接纳并执行 Run；`ctx` 管理 Run 的生命周期。超过截止时间以 `limit_exceeded` 失败。 |
| `handle.Events().Next(ctx)` | 读取实时事件；取消读取只影响本次读取。 |
| `handle.Wait(ctx)` | 获取权威的终态结果；取消等待不会取消 Run。 |
| `handle.Cancel()` | 请求协作式取消；true 表示首次接受请求，不保证最终取消。 |
| `handle.Ref()` | 返回 Run 标识（SessionID 与 RunID）。 |
| `kernel.GetRun(ctx, ref)` | 查看最近一次成功提交到 Store 的快照。 |

生命周期、Context、事件和失败语义详见[执行规范](docs/zh-CN/spec.md)。API 为 pre-v1、尚未发布，目前暂无发布 Tag，也不包含真实模型供应商适配器。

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
