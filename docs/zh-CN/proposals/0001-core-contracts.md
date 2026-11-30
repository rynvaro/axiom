# 提案 0001 — v0.0.1 核心契约

[English](../../proposals/0001-core-contracts.md) · [Issue #4](https://github.com/rynvaro/axiom/issues/4) · [架构](../architecture.md) · [规范](../spec.md) · [ADR 0001](../decisions/0001-go.md)

**状态：提议中，等待维护者审查。** 这不是已发布 API，也不是开始实现的授权。接受后必须将语义变化同步到 spec，英文详细提案为权威审阅版本。具体 Go 签名可在不改变语义的前提下提出更符合 Go 习惯的方案；不预设目录。

## 1. 关键决策

| 决策 | 推荐 | 取舍 |
| --- | --- | --- |
| D1 历史发布 | Run 暂存完整对话，仅成功终态时原子发布至 Session；失败/取消保留执行记录但不进入后续模型上下文。 | 按已完成轮次即时发布能保留部分进度，但失败语义更复杂；此项细化现有规范，需确认。 |
| D2 流接口 | 支持 Context 的 Next/Close 拉取流；对外事件队列有界且不阻塞执行。 | 纯 Channel 还需要独立错误、关闭、取消约定。 |
| D3 会话独占 | Store 原子预占 Session，以 RunID 标识所有权，修订号校验提交。 | 单个 Kernel 的锁无法覆盖共享同一 Store 的其他实例。 |
| D4 取消 | 适配器协作式取消，唯一终态，不承诺抢占或回滚。 | 强行分离不合作的工具可能导致副作用交叠。 |
| D5 公开数据 | 小型可序列化快照、类型化错误和事件、明确关联标识。 | 厂商协议类型和任意 interface{} 会造成耦合。 |
| D6 包边界 | #4 按实际依赖图决定，内核拥有契约，不指定目录。 | 提前建包可能导致循环依赖和过早公开 API。 |

仅定义 #5～#9 所需的共同契约，不在 #4 实现各子系统。不包含 HTTP/SSE、MCP、RAG、持久化恢复、多 Agent、审批、调度或具体 Provider。

## 2. 领域模型与所有权

```mermaid
flowchart TD
    A["AgentDefinition 宿主配置"] --> R["Run 配置快照"]
    S["Session 已发布历史"] --> R
    R --> X["Run 执行记录 / 消息 / Step"]
    X -->|仅成功终态原子发布| S
    X --> E["Run 事件流"]
    R --> M["模型请求：指令 + 历史 + 当前 Run 消息"]
```

- AgentDefinition 是静态配置而非执行实例，启动时复制并冻结指令、ModelRef、工具定义与执行限制；运行时 executor 不序列化。
- Session 绑定 AgentID，可首次使用时创建，保存已发布历史；同一 Session 只允许一个活跃 Run。
- Run 保存用户输入、暂存消息、Step、Usage、阶段、状态和终态。Step 是一次模型或单工具尝试；Event 是观察信号，不是对话消息。
- AgentID、SessionID 由宿主提供，RunID 由内核生成并在 Store 范围唯一。StepID、MessageID 在 Run 内唯一；工具调用 ID 在一次模型响应内唯一，结合 RunID/ModelStepID 关联。不能把厂商 ID 当全局 ID。
- 状态与阶段分离；终态 Completed/Failed/Cancelled 不可变。系统指令从 RunConfig 构造，不接受用户消息冒充系统指令。可变数据跨边界须复制或明确独占权；外部修改快照不能污染存储。
- 第一版仅文本及结构化工具调用/结果，工具参数原始 JSON 文本可保留非法内容；不提前实现多模态、通用 Artifact 或结构化最终结果。具体字段及 Go 类型见英文提案 §2。

## 3. 公开 API 与取消

建议契约（精确字段、签名见英文版）：

```go
type RunHandle interface {
    ID() string
    Events() EventStream
    Wait(ctx context.Context) (RunResult, error)
    Cancel() bool
}
type EventStream interface {
    Next(ctx context.Context) (Event, error)
    Close() error
}
// #9 实现 Start(ctx, RunRequest) (RunHandle, error)
// #9 实现 GetRun(ctx, runID) (RunSnapshot, error)
```

Start 先校验、原子预占并记录初始 Run；拒绝则无句柄、不泄漏独占权。成功返回后，即使无消费者也执行。Start 的 Context 管 Run 生命周期，HTTP 断开是否取消由宿主管理；Wait 的 Context 只控制等待，可重复 Wait。Run 执行失败或取消在 RunResult 内表达，Wait 自身错误用于等待被中断。Cancel 返回首次取消请求是否接受，不保证取消赢过已经开始的成功终态提交。GetRun 查询 Store 快照；存储异常时句柄结果为准。暂不提供 Pause/Resume。

## 4. Model 与原生流式

```go
type Model interface {
    Stream(ctx context.Context, request ModelRequest) (ModelStream, error)
}
type ModelStream interface {
    Next(ctx context.Context) (ModelEvent, error)
    Close() error
}
```

ModelEvent 包含 text_delta、tool_call_start、tool_arguments_delta、completed。按调用声明顺序累积参数，完整响应后才能校验执行。文本片段立即向外发 message.delta，不等模型结束；非流式 Provider 只能适配完整输出，不伪造 token 流。

重复调用 ID、未声明调用的参数、错误 finish reason、completed 前 EOF 等属于协议错误；非法 JSON 参数属于工具拒绝。completed 仅一次并为最后语义事件，stop 无调用，tool_calls 至少一个；截断或过滤不得冒充正常完成。适配器需要遵守 Context，Close 幂等且不等待远端无限工作。

Usage 使用可选数值，nil 与 0 区分。输入、输出、总 Token 各自记录 KnownSum 与 ReportedInvocations；仅报告次数等于 ModelInvocations 才能称该指标完整。失败模型尝试也计次数，Usage 只对完成事件累计一次，不推测缺失值，溢出报错。

## 5. Tool 契约

```go
type ToolRegistry interface {
    Resolve(name string) (ToolDefinition, ToolExecutor, bool)
}
type ToolExecutor interface {
    Execute(ctx context.Context, call ToolCall) (string, error)
}
```

ToolDefinition 包含名称、描述和 JSON Schema。Start 冻结宿主允许的工具定义及 executor 引用，拒绝不合法配置。#7 实现注册和校验；#4/#7 明确支持的 Schema 方言，至少正确处理对象、必填、基本类型、嵌套对象/数组与 additionalProperties；不支持的 Schema 特性注册时拒绝。按需使用成熟校验库。

完整 JSON、Schema 和允许列表校验后才执行。每个尝试计一步（包括拒绝）；内核产生与调用关联的 ToolResult。未知/禁用/错参/普通工具错误交还模型，整体取消、截止时间或不变量破坏则终止 Run。工具串行执行、不自动重试或重放，不隐式授予 Shell 等权限。取消不撤销外部副作用。

## 6. Store、隔离和原子性

```go
type Store interface {
    BeginRun(ctx context.Context, initial RunSnapshot) (SessionSnapshot, RunSnapshot, error)
    CommitRun(ctx context.Context, change RunCommit) (RunSnapshot, error)
    LoadRun(ctx context.Context, runID string) (RunSnapshot, error)
    LoadSession(ctx context.Context, sessionID string) (SessionSnapshot, error)
    AbortRun(ctx context.Context, sessionID, runID string) error
}
```

BeginRun 原子检查 Agent 绑定、重复 RunID、Session 是否被占用；创建 Session（如不存在）、记录 Created Run（含用户输入）并预占，返回带修订号的快照。不同 Session 可并行，共享 Store 的多个 Kernel 也必须遵循独占约束。初版不提供任意历史修改接口。

CommitRun 检查 Run 身份、当前独占者与预期 Run 修订号，原子更新快照并递增修订号；终态提交同时释放预占。Completed 将完整暂存对话原子追加到 Session，Failed/Cancelled 不改变历史。快照整体提交是初版简化方案，可提出满足同等原子性的增量形式。

**D1 待批准：** 失败/取消 Run 的执行记录、已完成工具结果及 Step 仍可查询，但不进入下一次模型上下文，临时 Delta 不作为已提交消息。这与之前按轮次提交的描述需要同步调整。外部副作用不会回滚。

存储错误是致命错误。终态提交失败时，句柄返回 Failed/storage_error，无权威最终回答；GetRun 可能显示最后成功存储的非终态。使用新的有界清理 Context 调用 AbortRun，幂等且仅释放匹配 Run 的独占权，不发布历史、不删证据。清理失败则报告并让 Session 保持不可用，等待宿主处理，不能冒险引入两个写入者。此为正常终态提交/事件不变量及无条件释放规则的明确例外，接受后更新 spec。Store 错误要求确定性的全有或全无语义，不确定的分布式提交不在范围。

## 7. Event、顺序与背压

Event 具有版本（初始 1）、RunID、从 1 递增的 Sequence、Type、时间、相关 Step/Message/Call ID 和类型化载荷。临时 message.delta 和最终 message.completed 共享预分配 MessageID。事件是快照，不允许消费者通过事件改变执行。

正常顺序：

```text
run.started
  model.started
    message.delta ...
  model.completed
  message.completed
  tool.started
  tool.completed / tool.failed
  ... repeat model round ...
run.completed / run.failed / run.cancelled
```

开始事件对应已记录状态，模型完成与消息完成在完整助手消息/Step 提交后依次发出；拒绝工具直接 tool.failed。模型失败不发 model.completed，可由终态错误表示。通常终态提交后发终态事件，存储失败时允许上述明确例外。Created 取消可仅发终态事件。

每个 Run 启动前建立一个有限缓冲队列，Events() 返回同一单消费者流。Next 读到终态后正常 EOF；读 Context 取消只影响读取；Close 幂等并断开消费者。缓冲溢出时丢弃待读队列、断开并记录可观察且持续的 overflow 错误，不能静默丢数据或阻塞执行；终态事件可能因此丢失，但 Wait 独立可靠。无回放、重连保证、广播或 SSE 协议实现。事件与日志避免凭据、原始敏感错误；宿主负责保护消息和工具数据。

## 8. 生命周期、步数和错误

类型化 RunError 包含 Code、安全描述及关联 ID。错误类别包含输入错误、会话忙、未找到、模型/协议、工具拒绝/执行、限制、存储/内部错误及取消。事件溢出是消费者错误，不是 Run 失败。不得持久化任意 error 对象或堆栈。

每个 Run 由单一执行者串行推进状态。Step 从 1 计数，每次模型尝试或单工具尝试（含校验拒绝）计一步，事件/存储操作不计步。每步前检查取消、截止时间和预算；记录 Step 开始后才触发外部调用。最后一步可以成功完成；需要额外一步时才报预算耗尽。单调用超时受 Run 剩余时间约束；模型超时失败，单工具超时在整体 Run 仍有效时作为普通工具失败。Run 截止时间到为 Failed/limit_exceeded，显式取消或父 Context 取消为 Cancelled（父 Context 截止时间为限制失败）。

适配器协作式取消，返回前保留 Session 独占。忽略 Context 的适配器可能延迟终态，不通过无限创建 goroutine 假装抢占。终态提交由内核串行裁决，成功提交后不可改为取消。清理需新建有界 Context。不承诺 exactly-once、回滚或硬实时截止。

## 9. 开发交付与审查

| Issue | 职责 |
| --- | --- |
| #4 | 具体 Go 类型/接口、公开契约、必要的类型不变量测试，同步规范；不实现执行引擎。 |
| #5 | 内存 Store、独占、原子提交、修订号及异常测试。 |
| #6 | 标准模型流、确定性 Fake Model、片段拼接及 Usage。 |
| #7 | 工具注册、Schema 校验、串行执行语义及 Fake Tool。 |
| #8 | 有界事件流、溢出/关闭、执行控制基础。 |
| #9 | 执行引擎、公开 Start/GetRun、上下文和终态集成。 |
| #10 | 离线端到端测试与使用示例。 |

内核拥有契约，具体实现依赖契约，不允许循环依赖；根包或按需拆包由开发者提出并审阅，不预建空目录。

验收：维护者确认 D1–D6；接受后同步中英文 spec，避免两个权威规范；#4 测试身份关联、序列化、枚举/角色不变量、可选 Usage 及复制语义；下游覆盖独占与终态发布、失败隔离、存储清理、真增量流式、多调用顺序、非法流与工具拒绝、背压、取消竞态和重复 Wait。优先确定性同步屏障而非 sleep。按 ADR 本地执行 gofmt、vet、test、race、build 并报告实际版本和结果，不使用 GitHub Actions。设计 PR 不关闭 #4，不包含源码。
