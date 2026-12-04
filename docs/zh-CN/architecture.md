# 架构设计

[English](../architecture.md) · [首页](../../README.zh-CN.md)

**状态：** 已接受的架构基线，A0（Issue #26 / PR #27）同步了已实现的包边界。未来机制均明确标注；这不代表版本已经发布或达到生产就绪状态。

## 1. 定位与边界

Axiom 是独立的执行库，而不是空壳或完整产品。最小执行单位为有限的 Run。通过注入依赖，即使没有网络、数据库或界面也应能运行。独立发布，消费者固定版本并按需升级。已确定采用 Go，详见[技术决策](decisions/0001-go.md)。非原生语言可在外围通过服务或绑定接入。借鉴操作系统的机制与策略分离，不照搬特权级或动态模块加载。

| 内核 | 外围 |
| --- | --- |
| 执行引擎、合法状态转换、终态 | 业务 Prompt、工作流 |
| 模型/工具契约及协调 | Provider SDK、MCP、HTTP/本地适配器 |
| 基础上下文、消息语义 | RAG、长期记忆、摘要压缩 |
| Run 状态、会话隔离、状态契约 | SQLite、Redis、持久化恢复编排 |
| 取消、限制、Usage 记录 | 成本分析、模型路由、重试策略 |
| 有序事件 | SSE、WebSocket、UI、日志监控 |
| 未来的暂停/恢复机制 | 审批规则、审批页面 |
| 单 Run 执行 | DAG、调度、多 Agent |

外围能力不代表 Axiom 必须实现它们。只有现有机制无法满足真实的通用需求时，才考虑扩展内核。

## 2. 分层与依赖

![依赖方向](../assets/diagrams/dependency-direction.svg)

箭头表示外部模块的代码依赖方向，内核内部方框表示逻辑组成。适配器实现内核契约，应用负责组装；内核不导入适配器。没有真实需求时不暴露内部实现，也不引入动态插件或依赖注入框架。

共享执行词汇仍归属 `domain`（仅标准库）；`store`、`model`、`tool`、`event` 拥有各自聚焦的端口契约。根包 `axiom` 拥有公共 `Kernel`、`NewKernel`、`Start`、`GetRun` 及唯一公共 `RunHandle` 接口、依赖组装和面向宿主的错误映射。A0（[Issue #26](https://github.com/rynvaro/axiom/issues/26)、[PR #27](https://github.com/rynvaro/axiom/pull/27)）将内聚的 Run 准入与启动流程、执行状态、模型/工具循环、事件、终态处理及具体 Handle 放入 `internal/execution`。具体 Handle 通过 Go 结构化接口满足根包接口；引擎不导入根包或具体适配器。根包与引擎均可导入公共领域与端口包。根包、执行引擎与 `tool` 共用 `internal/nilcheck`，该叶子包仅依赖标准库；各调用方保留自身的校验与错误策略。宿主、适配器及示例仅使用相关公共包。这一实现组织方式保持[提案 0002](proposals/0002-package-architecture.md)及上图所示逻辑架构不变。

内存 Store 适配器在 `store/memory` 中：每个 Session 一个条目，各有自己的锁，持有其 Run 与 Session 快照；终态发布规则是纯函数 `store.TerminalHistory`，供未来适配器共用。可选 `store.SessionDeleter` 能力（提案 0005）允许宿主删除空闲 Session 聚合，保持必选 Store 接口、独占权检查及不同 Session 的独立并发。宿主生命周期准入与保留策略留在 Kernel 外。`tool.PublicError`（提案 0004）复用现有 Executor 错误与 ToolResult 路径，不引入新的执行边界。

## 3. 领域模型

![领域模型](../assets/diagrams/domain-model.svg)

AgentDefinition 定义指令和能力；Session 是对话边界；Run 是一次有限执行；Step 是一次模型调用或单个工具调用。Message 是可记录的语义结构，而非厂商协议数据。详见[执行规范](spec.md)。

## 4. 执行流程

```mermaid
sequenceDiagram
    participant App as 应用
    participant K as 内核
    participant M as 模型
    participant T as 工具
    participant S as 存储
    App->>K: Start
    K->>S: 记录输入和初始状态
    loop 直到终态或限制耗尽
        K->>M: 标准请求
        M-->>K: 流式片段 / 完整响应
        K-->>App: 有序事件
        K->>S: 提交助手消息
        opt 完整且通过校验的工具调用
            K->>T: 执行调用
            T-->>K: 结果
            K->>S: 记录结果
            K-->>App: 工具事件
        end
    end
    K->>S: 记录终态
    K-->>App: 终态事件 / 结果
```

引擎控制循环和状态转换。可以用 for 驱动状态机；状态机负责合法执行。v0.0.1 串行调用工具、仅进程内状态，不因此自动获得持久化恢复能力。

## 5. 四种扩展边界

| 边界 | 作用 | 第一版 |
| --- | --- | --- |
| Public API | 启动、观察和取消 | 必需 |
| Interface | 提供模型、工具、存储 | 必需 |
| Event | 观察执行、不直接干预 | 必需 |
| Hook / Policy | 检查或干预执行 | 有实际需求时再实现 |

![事件流](../assets/diagrams/event-stream.svg)

事件与传输协议无关，消费者不能通过事件通道改变执行；控制通过显式 API 完成。

### 外部组合边界

内核不感知 Agent 间的协作关系。外部消费者可以通过已有 Start / Wait / GetRun / Cancel 和按 Run 有序的事件，在不同 Session 中组合独立执行；前一次 Run 的结果由消费者转换为下一次 Run 的输入。当前契约提供文本输入、最终结果及关联标识，不要求内核实现消息路由、共享产物存储、任务依赖或全局预算。同一 Session 仍只允许一个活跃 Run；共享适配器和外部资源的并发安全需由宿主与适配器保证。若真实用例需要结构化输入输出、产物引用、暂停恢复或跨 Run 关联，先评估现有接口，再按需扩展通用机制；这些不是 v0.0.1 的新增承诺。

## 6. 可靠性与信任边界

模型与工具结果均为不可信数据。只执行宿主注册并允许的工具，校验参数，不隐式授予 Shell、网络或文件权限。密钥留在适配器。Run 有有限步数和截止时间，支持协作式取消；取消不能撤销已发生的外部副作用。终态不依赖消费者在线。

持久化、跨进程租约、幂等、不确定副作用的恢复、审批和多 Run 调度均需另行定义契约。

## 7. 演进

先用确定性模拟组件验证最小库，再由真实应用推动扩展。若发现缺少通用机制，则先更新设计和测试，再修改内核、发布新版本。保持业务策略在外围，避免为了可能的未来需求建立抽象。
