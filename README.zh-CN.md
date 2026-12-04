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

需要 **Go 1.26+**。模块路径：`github.com/rynvaro/axiom`。

![Axiom 公共 API 使用关系](docs/assets/diagrams/usage.svg)

宿主提供 Model、Tool Registry 和 Store，Axiom 负责执行循环。下面展示完整的 `main()` 集成流程；脚本模型与计算器的三个辅助定义（`scriptedModel`、`calculatorDefinition`、`calculatorExecutor`）位于示例源码中，此处省略，不是 Axiom 内置 API。

```go
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

func main() {
	// 1. Prepare dependencies.
	modelAdapter := &scriptedModel{}
	registry := tool.NewStaticRegistry()
	stateStore := memory.New()

	// 2. Register a tool.
	definition := calculatorDefinition()
	executor := calculatorExecutor{}

	if err := registry.Register(definition, executor); err != nil {
		log.Fatal(err)
	}

	// 3. Create the kernel.
	kernel, err := axiom.NewKernel(modelAdapter, registry, stateStore)
	if err != nil {
		log.Fatal(err)
	}

	// 4. Configure the agent and start a run.
	limits := domain.RunLimits{
		MaxSteps: 10,
		Timeout:  30 * time.Second,
	}

	agent := domain.AgentDefinition{
		ID:            "calculator-agent",
		Instructions:  "Use the calculator for arithmetic.",
		ModelRef:      "scripted",
		AllowedTools:  []string{"calculator"},
		DefaultLimits: limits,
	}

	request := domain.RunRequest{
		SessionID: "s1",
		Agent:     agent,
		Input:     "What is 12 + 30?",
	}

	runCtx := context.Background()
	handle, err := kernel.Start(runCtx, request)
	if err != nil {
		log.Fatal(err)
	}

	// 5. Consume provisional text deltas (optional).
	readCtx := context.Background()
	events := handle.Events()

	for {
		ev, err := events.Next(readCtx)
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

	// 6. Obtain the authoritative final result.
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancelWait()

	result, err := handle.Wait(waitCtx)
	if err != nil {
		log.Fatal(err)
	}
	if result.Status != domain.RunStatusCompleted || result.Final == nil {
		log.Fatalf("run ended as %s: %v", result.Status, result.Failure)
	}

	fmt.Println("Final:", result.Final.Text)
}
```

[完整离线示例与运行说明](examples/calculator/README.zh-CN.md) · [源码](examples/calculator/main.go)

交互式 [Chat 示例](examples/chat/README.md)展示了针对 OpenAI 兼容端点的真实多轮 Session：每轮用户输入对应一个 Run、已提交历史自动组装、工具调用与取消。

[Streaming 示例](examples/streaming/README.md)展示了通过实时事件流增量消费的单个有界 Run：Run 执行期间的文本增量与模型/工具生命周期事件，以及通过 Wait 获得的权威结果。

关闭事件流、取消读取或缓冲区溢出不会取消 Run。`Wait` 返回 nil error 只表示等待成功，仍需检查 Run 的终态和最终消息。

### 可选集成能力

- `tool.PublicError` 允许已注册执行器显式授权有界、安全的失败消息；普通错误仍会脱敏。见[提案 0004](docs/proposals/0004-public-tool-errors.md)。
- 宿主可通过对内存 Store 的类型断言发现 `store.SessionDeleter`，删除空闲 Session 聚合。活跃独占权不可删除；宿主准入与生命周期身份仍由外围管理。见[提案 0005](docs/proposals/0005-session-deletion.md)。
- [OpenAI 兼容适配器](adapters/openai/README.zh-CN.md) 将保留失败通知渲染为带标签的 JSON 运行时数据，不修改原始历史，不可表示的通知在 I/O 前拒绝。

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

生命周期、Context、事件和失败语义详见[执行规范](docs/zh-CN/spec.md)。API 为 pre-v1、尚未发布，目前暂无发布 Tag。第一个真实模型供应商适配器（OpenAI 兼容 Chat Completions）已包含在 [`adapters/openai`](adapters/openai/) 中。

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

领域模型（Agent、Session、Run、Step、Message）、状态机驱动的执行循环、模型与工具接口、串行工具调用、流式事件、内存状态、超时与取消、离线测试与最小运行示例，以及 OpenAI 兼容 Chat Completions 模型适配器。

MCP、RAG、长期记忆、语义压缩、跨进程恢复、审批策略、分布式调度、多 Agent、HTTP/SSE 服务和 UI 不属于第一版。未来必要的通用机制可加入内核，具体实现仍然可选。

## 文档

| 文档 | 内容 |
| --- | --- |
| [架构设计](docs/zh-CN/architecture.md) | 边界、组件、扩展 |
| [执行规范](docs/zh-CN/spec.md) | 契约、生命周期、流式输出和验收 |
| [路线图](docs/zh-CN/roadmap.md) | 渐进式开发 |
| [开发约束](AGENTS.md) | 人类及 AI 贡献者规范（英文权威版本） |
| [贡献指南](docs/zh-CN/contributing.md) | Issue、分支、PR 和审查流程 |

英文是设计的权威版本。中文同步维护。内核采用 Go（最低 Go 1.26），Module 为 `github.com/rynvaro/axiom`，详见[技术决策](docs/zh-CN/decisions/0001-go.md)。包划分遵循[提案 0002](docs/proposals/0002-package-architecture.md)：`domain`（共享执行词汇——身份、配置、记录、生命周期、Usage、错误、校验、拷贝辅助；仅标准库）、`store`（持久化接口：Store 接口、可选 SessionDeleter 与 Commit 信封；`store.TerminalHistory` 是共用的终态发布规则，`store/memory` 是内存适配器）、`model`（模型接口：Model/Stream 接口、Request/Event/FinishReason；测试用的确定性脚本模拟模型在 model_fake_test.go）、`tool`（工具接口：Registry/Executor 接口、ErrToolInvariant、PublicError、StaticRegistry、严格的 Draft 2020-12 子集校验，含一次编译的 Prepare/PreparedValidator，后端为 santhosh-tekuri/jsonschema/v6）、`event`（Run 事件流：Stream/Event/Type、流哨兵、有界进程内 RunStream）与根包 `axiom`（Kernel 公共 API、Start、GetRun 及唯一公共 RunHandle 接口）。私有单 Run 引擎（含准入与具体 Handle 实现）位于 `internal/execution`。`internal/nilcheck` 是仅依赖标准库、职责限定的 typed-nil 判断机制，由根包、执行引擎和工具注册共同使用。适配器依赖公共契约；内核不导入具体适配器包，示例仅使用公共包。第一个具体适配器是 `adapters/openai`，即模型接口的 OpenAI 兼容 Chat Completions 适配器。包边界详见[架构设计](docs/zh-CN/architecture.md#2-分层与依赖)。不新增投机性包。

## 开发验证

不使用 GitHub Actions。提交或更新 PR 前请在本地运行以下检查，并报告 Go 版本与实际结果；有条件时同时在 Go 1.26 和 Go 1.27 上验证。

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test ./...
go test -race ./...
go build ./...
```

聚焦运行：`go test ./tests/integration/...` 运行公共 Kernel 行为测试套件，`go test . ./domain ./model ./tool ./event ./store/... ./internal/...` 运行包内单元/组件测试（根目录直接 `go test` 仅运行导入冒烟测试）。

## 许可证

Axiom 采用 [Apache License, Version 2.0](LICENSE)（`Apache-2.0`）。以英文许可证正文为准。
