<div align="center">
  <img src="docs/assets/logo.svg" alt="Axiom Logo" width="110" />
  <h1>Axiom</h1>
  <p><strong>一个最小化、可扩展的 AI Agent 执行内核。</strong></p>
  <p>Minimal by design. Extensible by nature.</p>
  <p><a href="README.md">English</a> | 简体中文</p>
</div>

> **状态：** 可 import 的 Go 模块，核心契约已在 Issue #4 中确定；尚无可运行内核或稳定 API。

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

## v0.0.1 计划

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

英文是设计的权威版本。中文同步维护。内核采用 Go（最低 Go 1.26），Module 为 `github.com/rynvaro/axiom`，详见[技术决策](docs/zh-CN/decisions/0001-go.md)。包划分遵循[提案 0002](docs/proposals/0002-package-architecture.md)：`domain`（共享执行词汇——身份、配置、记录、生命周期、Usage、错误、校验、拷贝辅助；仅标准库）、`store`（持久化接口：Store 接口与 Commit 信封；`store.TerminalHistory` 是共用的终态发布规则，`store/memory` 是内存适配器）、`model`（模型接口：Model/Stream 接口、Request/Event/FinishReason；测试用的确定性脚本模拟模型在 model_fake_test.go）、`tool`（工具接口：Registry/Executor 接口、ErrToolInvariant、StaticRegistry、严格的 Draft 2020-12 子集校验，含一次编译的 Prepare/PreparedValidator，后端为 santhosh-tekuri/jsonschema/v6）、`event`（Run 事件流：Stream/Event/Type、流哨兵、有界进程内 RunStream）与根包 `axiom`（RunHandle 接口；Kernel 引擎在 Issue #9 中实现）。适配器依赖这些契约；内核不导入适配器包。不新增投机性包。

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
