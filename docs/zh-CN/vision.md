# Axiom 愿景

[English](../vision.md) · [首页](../../README.zh-CN.md) · [路线图](roadmap.md) · [Kernel 专项规划](plans/kernel.md)

**状态：** 与维护者讨论形成的长期方向，提交审查。本文件描述目标，而不是已发布架构，也不授权实现未来模块。当前行为契约仍以[执行规范](spec.md)为准，已接受的包边界见[提案 0002](proposals/0002-package-architecture.md)。

## 1. 目标

Axiom 的目标是成为面向 Go 应用的、以内核为基础的可组合 Agent Runtime 基础设施。其核心基础是可独立嵌入的执行内核：应用不应重复实现模型与工具调用循环、会话状态、执行控制、事件和可靠性机制。

随着项目演进，可复用的适配器与运行时扩展能够降低 KubeCause、RDMA Agent 等应用的开发成本。应用仍负责领域工具、指令、领域知识、业务权限、审批决策与用户体验。

开发者可以仅使用 Kernel，也可以按需组合其他模块。完整的 Runtime 组装入口是便捷能力，而非必经依赖或独立服务。

## 2. 目标架构

下图展示职责边界，不代表必须经过的执行阶段或具体 Go 包布局。除现有 Kernel 及其当前适配器外，其他均属于未来方向。

```mermaid
flowchart TB
    APP["Applications — KubeCause / RDMA Agent / others"]
    subgraph AX["Axiom ecosystem — logical responsibility boundaries"]
        API["Runtime API / Composition (optional)"]
        ORCH["Orchestration (optional)<br/>Manager / Planner / DAG / Scheduler / Workers"]
        EXT["Reusable runtime extensions (optional)<br/>Context policies / Memory / Recovery coordination"]
        CORE["Execution Kernel<br/>Run / Session / Model & Tool contracts / State / Events / Control"]
        AD["Adapters / Backends<br/>Model providers / MCP / Storage"]
    end
    APP --> API
    APP --> CORE
    API --> ORCH
    API --> EXT
    API --> CORE
    API --> AD
    ORCH --> CORE
    EXT --> CORE
    AD -. implements kernel-owned ports .-> CORE
```

箭头描述逻辑上的组装与使用关系，并非包级 import 依赖图。特别是适配器可以只依赖接口包，而不导入根包执行引擎。Kernel 不得导入具体适配器或上层 Runtime 模块。宿主可以直接组装 Kernel 和选定的适配器，无需经过 Runtime API 或 Orchestration。

| 职责 | 目标边界 |
| --- | --- |
| Execution Kernel | 正确执行一个有界 Run，包括 Session 隔离、执行记录与状态转换、统一的模型与工具协调、限制和事件；在有充分依据时提供通用控制与恢复原语。 |
| Adapters / Backends | 实现 Kernel 所拥有的模型供应商、MCP 工具、存储接口，处理供应商特定协议与基础设施细节。 |
| Context 和 Memory | 提供可复用的历史选择、摘要、检索与记忆策略；必要时由 Kernel 提供安全的上下文转换与注入机制。 |
| Recovery 协调 | 发现中断执行、安排执行所有权，并使用 Kernel 和 Store 契约触发恢复。不能再造一套执行引擎来重建执行了一半的 Run。 |
| Orchestration | 协调多个 Run、任务依赖、规划、调度和并发。确定性调度不应依赖 LLM 决策。 |
| Runtime API / Composition | 可选的便利组装、配置与所选模块的生命周期管理。 |
| Application | 领域指令、工具、数据、授权、业务决策与面向用户的接口。 |

## 3. 边界原则

- 机制优先于策略。如果扩展能够通过现有公共契约完整、可靠地实现，就留在 Kernel 外。如果正确性依赖内部状态转换、执行所有权、事务边界或精确的生命周期介入点，优先考虑最小的通用 Kernel 原语。
- 保持 Kernel 可独立使用，源码依赖无环，接口明确。不要让用户仅仅为了执行一个 Run 就必须导入编排、记忆服务或供应商 SDK。
- 通过设计消除可避免的复杂性。不要为了匹配架构图而增加投机性的包、抽象、Hook 或依赖。
- 区分逻辑职责、Go Package、Go Module 和 GitHub 仓库边界。它们不必重合。
- 对当前开发规模优先考虑统一、模块化的项目组织方式；最终打包及仓库拆分等待实际依赖、发布或维护需求提供依据。独立项目也可以在不修改 Kernel 内部的情况下基于它构建。不要仅因未来架构而提前创建目录或迁移现有包。
- 限制功能范围，而不是可靠性。保留当前隔离、有界执行、取消、工具授权和所有权等不变量。不能把持久化等同于恢复，也不承诺外部副作用恰好执行一次。
- 使用真实消费者验证每项扩展。不必等所有规划模块实现之后才尝试小范围真实集成。

## 4. 范围与非目标

长期愿景包含可选的、可复用的模型接入、上下文与记忆、持久化执行和恢复协调，以及多 Run 编排模块。这些是发展方向，不承诺全部实现或一同发布。

Kernel 不是完整 Agent 框架、应用、Web 服务、分布式调度服务、知识数据库或业务策略引擎。具体存储和供应商实现、检索与摘要算法、审批策略、应用 UI 和领域工具留在 Kernel 外。托管平台、管理控制台和分布式服务不属于当前项目承诺。

首版 v0.0.1 的范围保持不变。保留当前根包 Go API 及已接受的包设计。本文件不意味着重命名、迁移、新增 Runtime 门面、修改公共契约或发布版本。

## 5. 目标接入示例

未来 KubeCause 可以注册 Kubernetes 诊断工具，提供指令与知识，选择模型适配器和 Store，直接调用 Kernel 或使用可选 Runtime API。Axiom 负责模型与工具调用循环、Session 历史、执行状态和事件传递。未来可按需启用 Context、Memory 与 Recovery 扩展；KubeCause 保留诊断策略、集群权限、审批决策与 HTTP/UI 层。

这是接入目标，而非现有实现。从一条只读诊断路径开始，而非迁移整个应用。之后可以用 RDMA Agent 等具有实质差异的消费者检验同一执行机制是否真正与领域无关。

## 6. 项目演进方式

- [愿景](vision.md)：相对稳定的目标、目标边界与设计原则。
- [路线图](roadmap.md)：项目级阶段与进度。
- [Kernel 专项规划](plans/kernel.md)：持续更新、频繁讨论的当前 Kernel 工作及优先级。
- [架构](architecture.md)与[执行规范](spec.md)：已达成共识的架构与行为契约；未来候选项不能覆盖它们。
- [提案](proposals/)与[技术决策](decisions/)：具体公共契约、架构或重要工程决策的变更，在实现前审查。
- GitHub Issues 与 PR：有明确范围的实现任务及经审查的变更。

开启新讨论前先读取当前文档，将达成的共识与剩余问题更新到规划中；当具体契约或架构边界发生变化时使用 Proposal。不将聊天记录视为权威设计。愿景与专项规划可通过文档 PR 审查与更新，但不直接授权实现所有候选功能。近期工作仍聚焦于 Kernel 及其必要的验证性接入。
