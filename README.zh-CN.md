<div align="center">
  <img src="docs/assets/logo.svg" alt="Axiom Logo" width="110" />
  <h1>Axiom</h1>
  <p><strong>一个最小化、可扩展的 AI Agent 执行内核。</strong></p>
  <p>Minimal by design. Extensible by nature.</p>
  <p><a href="README.md">English</a> | 简体中文</p>
</div>

> **状态：** 设计阶段，尚无实现、可安装库或稳定 API。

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

```mermaid
flowchart TD
    A["应用 / CLI / API Server"] --> P["公开 API"]
    P --> K
    subgraph K["Axiom Kernel"]
      E["执行引擎 / 状态机"]
      L["生命周期与执行限制"]
      C["上下文组装"]
      V["事件输出"]
      E --- L
      E --- C
      E --- V
    end
    K --> I["扩展契约"]
    I --> M["模型适配器"]
    I --> T["工具适配器"]
    I --> S["状态存储"]
    V --> O["外部事件消费者"]
```

箭头表示运行时交互，不是代码依赖方向。适配器实现内核定义的契约，由应用组装。

## v0.1 计划

领域模型（Agent、Session、Run、Step、Message）、状态机驱动的执行循环、模型与工具接口、串行工具调用、流式事件、内存状态、超时与取消、离线测试与最小运行示例。

MCP、RAG、长期记忆、语义压缩、跨进程恢复、审批策略、分布式调度、多 Agent、HTTP/SSE 服务和 UI 不属于第一版。未来必要的通用机制可加入内核，具体实现仍然可选。

## 文档

| 文档 | 内容 |
| --- | --- |
| [架构设计](docs/zh-CN/architecture.md) | 边界、组件、扩展 |
| [执行规范](docs/zh-CN/spec.md) | 契约、生命周期、流式输出和验收 |
| [路线图](docs/zh-CN/roadmap.md) | 渐进式开发 |
| [开发约束](AGENTS.md) | 人类及 AI 贡献者规范（英文权威版本） |

英文是设计的权威版本。中文同步维护。目前仅包含文档，Go/Rust、打包方式和许可证尚未最终确定。
