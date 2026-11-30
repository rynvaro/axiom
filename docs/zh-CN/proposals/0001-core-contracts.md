# 提案 0001 — v0.0.1 核心契约

[English](../../proposals/0001-core-contracts.md) · [Issue #4](https://github.com/rynvaro/axiom/issues/4) · [架构](../architecture.md) · [规范](../spec.md) · [ADR 0001](../decisions/0001-go.md)

**状态：提议中——需要维护者审查。** 本提案仅用于设计，不是已发布的 Go API，也不构成实施授权。在提案被接受且其语义变更同步至现有规范之前，现有规范仍是权威依据。下文的具体标识符和文件组织方式均为建议；在 #4 审查期间，可以提出语义等价、符合 Go 习惯的签名，但不得改变语义。

## 1. 范围与决策摘要

定义 #5（存储）、#6（模型）、#7（工具）、#8（事件与控制）和 #9（引擎）所需的共享契约。不在 #4 中实现这些子系统。不包含模型提供商 SDK、HTTP/SSE、MCP、RAG、持久化恢复、审批、调度器、多 Agent 协议或新的生产依赖。维护者有意暂不确定包及目录布局。

| 决策 | 推荐方案 | 替代方案及取舍 |
| --- | --- | --- |
| D1. 历史发布 | 暂存整个 Run 的对话记录，仅在成功完成时原子发布至 Session。失败或取消的 Run 仍可查询。 | 每次模型/工具轮次完成后立即发布：保留部分进度，但会使失败轮次语义及后续上下文更复杂。这是对规范 §4 的明确细化，需要批准。 |
| D2. 模型与事件流 | 支持 Context 的拉取式流（Next/Close），有界且非阻塞的公开事件队列。 | 仅使用 Channel 也符合 Go 习惯，但需要额外的错误/终止机制，并谨慎处理生产者取消。 |
| D3. Session 所有权 | 按 Session 原子预占，以 Run ID 标识所有者；校验修订号后原子写入。 | 当多个引擎实例共享同一 Store 时，仅靠引擎进程内互斥锁无法保证正确性。 |
| D4. 取消 | 适配器协作式取消；唯一终态，不承诺强制抢占或回滚。 | 强行分离任意卡住的工具可能过早释放资源，并允许外部副作用重叠。 |
| D5. 公开数据 | 小型、具有可序列化结构的快照，类型化错误/事件，明确的模型/工具关联及独立 Run ID。 | 使用提供商协议结构体或任意 interface{} 载荷会让消费者与实现耦合。 |
| D6. 包边界 | 在 #4 按真实依赖图决定；契约由内核拥有，具体组件实现契约。 | 现在提前创建公开包：可能造成循环导入及过早的公开 API 承诺。 |

## 2. 领域模型与所有权

```mermaid
flowchart TD
    A["AgentDefinition (host configuration)"] --> R["Run configuration snapshot"]
    S["Session (published history)"] --> R
    R --> X["Run transcript + steps + outcome"]
    X -->|successful terminal commit only| S
    X --> E["Per-run event stream"]
    R --> M["Model request = instructions + history + current transcript"]
```

AgentDefinition 是 Start 的不可变输入（复制配置，而不是活跃执行实体）。Session 绑定一个 AgentID，可在首次使用时创建，并拥有已发布历史。Run 属于一个 Session，表示一次有界执行，拥有自己的输入、暂存对话记录、Step 及终态结果。Step 表示一次模型调用尝试或一次单独的工具调用尝试。Event 是观察信号，不是对话消息或命令。

ID 契约：AgentID 和 SessionID 是宿主提供的非空、不透明标识符；RunID 由内核生成，在共享 Store 中唯一；StepID 和 MessageID 在 Run 内唯一（消息身份由 RunID/MessageID 组合确定）；ToolCallID 经适配器标准化，在其所属模型响应内唯一，关联范围由 RunID 和模型 StepID 确定。引擎在记录 Step 之前分配 ID 和序号。不得将提供商的调用 ID 当作全局 ID。按需使用显式类型别名或定义字符串类型，不为生成 UUID 专门引入依赖。快照中不包含秘密、Context、Channel、执行器句柄或可变的提供商对象。

### Go 类型结构示例

```go
type AgentDefinition struct {
    ID string
    Instructions string
    ModelRef string
    AllowedTools []string
    DefaultLimits RunLimits
}
type RunLimits struct {
    MaxSteps int
    Timeout time.Duration
    InvocationTimeout time.Duration // Zero means no separate limit.
}
type RunRequest struct {
    SessionID string
    Agent AgentDefinition
    Input string
    Limits *RunLimits // Optional complete override, not a field merge.
}
type RunConfig struct {
    AgentID string
    Instructions string
    ModelRef string
    Tools []ToolDefinition
    Limits RunLimits
}
type SessionSnapshot struct {
    ID, AgentID, ActiveRunID string
    Revision uint64
    History []Message
}
type RunSnapshot struct {
    ID, SessionID string
    Revision uint64
    Config RunConfig
    Status RunStatus
    Phase RunPhase
    Steps []Step
    Transcript []Message
    Usage UsageSummary
    CreatedAt, StartedAt, EndedAt time.Time
    Failure *RunError
    FinalMessageID string
}
type Step struct {
    ID string
    Ordinal int
    Kind StepKind // model or tool
    Status StepStatus // running, succeeded, failed, cancelled
    Attempt int // Always 1 in v0.0.1.
    ModelStepID, ToolCallID string // Tool steps only.
    StartedAt, EndedAt time.Time
    Failure *RunError
}
type Message struct {
    ID, RunID string
    Role MessageRole
    Text string
    ModelStepID string
    ToolCalls []ToolCall
    ToolResult *ToolResult
}
type ToolCall struct {
    ID, Name string
    Arguments string // Exact assembled JSON text; can be invalid.
}
type ToolResult struct {
    ModelStepID, CallID string
    Text string
    Failure *RunError
}
```

状态、阶段、消息角色、Step 类型/状态及错误类别使用类型化枚举。终态为 Completed、Failed 或 Cancelled；Phase 仅在 Running 时有意义。每次请求模型时由 RunConfig 合成系统指令，而不是接受用户提供的特权消息。Transcript 保存 user、assistant 和 tool 消息。Assistant 工具调用与后续 Tool 消息须保留关联关系；每个调用对应一个工具结果。工具结果文本可以以文本形式承载 JSON，但通用多模态、结构化输出和 Artifact API 暂缓。安全保留非法参数文本，而不是强行放进无法序列化非法 JSON 的 json.RawMessage。适配器在重放历史时如果无法表示某个格式错误的调用，必须报告协议错误，而不能静默丢弃关联关系。

跨越内核边界的所有可变切片、Map、字节缓冲区和指针均须复制，或明确记录独占所有权。公开快照是副本；外部修改不得改变存储状态。Start 时冻结已解析的允许工具定义和执行器引用；执行器仍是活跃运行时依赖，而非存储配置。共享适配器与外部资源的并发安全由宿主或适配器负责。在预占 Session 之前验证 ID 非空、MaxSteps/Timeout 为正数、InvocationTimeout 非负。不存在隐式的默认无限执行。

## 3. 公开 API 与生命周期

```go
type RunHandle interface {
    ID() string
    Events() EventStream
    Wait(ctx context.Context) (RunResult, error)
    Cancel() bool
}
type RunResult struct {
    RunID, SessionID string
    Status RunStatus
    Final *Message
    Usage UsageSummary
    Failure *RunError
}
type EventStream interface {
    Next(ctx context.Context) (Event, error)
    Close() error
}
// Intended engine methods (implement in #9, not #4):
// Start(ctx context.Context, request RunRequest) (RunHandle, error)
// GetRun(ctx context.Context, runID string) (RunSnapshot, error)
```

Start 验证配置，在返回句柄之前原子预占 Session 并记录初始 Run。被拒绝的 Start 返回类型化错误且无句柄，不泄漏预占权。成功的 Start 创建且仅创建一次执行，即使消费者从不读取事件也会执行。传入的 Context 管理 Run 的生命周期；如果 HTTP 宿主希望连接断开后 Run 仍继续执行，则必须提供独立管理的 Context。Wait 的 Context 只控制等待；可以多次调用 Wait，且不会取消 Run。Wait 以值的形式返回终态 RunResult（包括 Failed/Cancelled）；它自身的 error 用于表示等待被中断。GetRun 返回 Store 快照；对于 §6 中异常的存储失败情形，活跃句柄的结果为权威结果。

Cancel 幂等，仅在首次取消*请求*被接受时返回 true，不保证最终终态为 Cancelled。如果成功完成的终态提交已经进行中，完成可能赢得竞态。引擎是状态转换的唯一写入者，在观察到取消后停止发起新工作。终态结果不可变。Run 截止时间到期为 Failed/limit_exceeded；显式取消或父 Context 取消为 Cancelled。父 Context 的截止时间到期则视为截止时间/限制失败。暂不提供 Pause 或 Resume API。

## 4. Model 接口与真实流式输出

```go
type Model interface {
    Stream(ctx context.Context, request ModelRequest) (ModelStream, error)
}
type ModelRequest struct {
    ModelRef string
    Messages []Message
    Tools []ToolDefinition
}
type ModelStream interface {
    Next(ctx context.Context) (ModelEvent, error)
    Close() error
}
type ModelEvent struct {
    Kind ModelEventKind
    TextDelta string
    CallID, ToolName, ArgumentsDelta string
    FinishReason FinishReason
    Usage *Usage
}
type Usage struct {
    InputTokens, OutputTokens, TotalTokens *int64
}
type TokenTally struct {
    KnownSum int64
    ReportedInvocations int
}
type UsageSummary struct {
    ModelInvocations int
    Input, Output, Total TokenTally
}
```

一次模型调用接收包含以下带类型标记事件的有序流：

| 类型 | 必要字段及含义 |
| --- | --- |
| text_delta | TextDelta；立即发出对应的公开 message.delta。 |
| tool_call_start | CallID、ToolName；唯一调用 ID；声明工具调用顺序。 |
| tool_arguments_delta | 已存在的 CallID、ArgumentsDelta；按原文精确拼接。 |
| completed | FinishReason（stop 或 tool_calls）、可选 Usage；恰好一次，且为最后一个语义事件。 |

未知事件类型、重复调用 ID、未声明调用的 Delta、不一致的结束原因或在 completed 之前收到 EOF，均属于协议失败。tool_calls 结束原因要求至少一个调用；stop 则要求没有调用。截断或提供商内容过滤导致的终止必须报告为失败，不得冒充完整的成功回答。内核在 completed 时停止消费并关闭流；适配器不得再发出语义事件。非流式适配器可发出完整文本/调用后再发 completed，但不得伪造逐 Token 流式输出。

从系统指令、已发布的 Session 历史及当前 Run 对话记录构建 ModelRequest。绝不执行参数片段；在 completed 后才校验拼接完整的调用。普通的非法 JSON 参数属于工具拒绝结果，与非法流式消息结构不同。

Usage 各字段独立可选：nil 表示未知，零表示已知的零。校验计数非负；不得根据不完整的数据捏造 TotalTokens，也不得用零代替未知值。每次模型尝试（包括失败尝试）恰好增加一次 ModelInvocations。收到 completed 后，将每个已报告的数值累计一次，并增加其 ReportedInvocations。KnownSum 是已知小计，只有当 ReportedInvocations 等于 ModelInvocations 时才是精确总计。算术溢出时必须失败，不得回绕。提供商和流实现必须遵守 Context 取消，在取消时及时返回，并保证 Close 幂等且不因远端工作而阻塞。不得仅为掩盖忽略 Context 的适配器而无限制地创建 Goroutine。

## 5. Tool 接口

```go
type ToolDefinition struct {
    Name, Description string
    InputSchema json.RawMessage
}
type ToolRegistry interface {
    Resolve(name string) (ToolDefinition, ToolExecutor, bool)
}
type ToolExecutor interface {
    Execute(ctx context.Context, call ToolCall) (string, error)
}
```

Registry 由宿主拥有；Start 时解析每个允许的名称，捕获对应的不可变定义及活跃执行器。在接受 Run 之前拒绝无效的 Registry 条目或配置（包括无效 Schema）。模型选择的名称若不在快照/允许列表中，则拒绝调用；不得隐式授予 Shell、网络或文件操作权限。#7 实际实现注册及 Schema 校验；#4 定义契约。在 #4/#7 实现之前提出并记录支持的 JSON Schema 方言与校验行为，不得静默宣称支持完整方言。至少正确校验对象参数、必填字段、基本类型、嵌套对象/数组以及 additionalProperties；不支持的 Schema 特性必须在注册时拒绝，而非忽略。根据 ADR，允许使用经过审查的成熟校验器。

每次调用尝试均消耗一步，即使在调用工具之前被拒绝。Execute 前校验完整 JSON、Schema 和允许列表；仅有效调用可到达执行器。由引擎而不是执行器生成带关联标识的 ToolResult。普通工具错误和拒绝作为安全的结构化结果交给模型；取消、截止时间到期或不变量破坏则对 Run 构成致命错误。执行器必须遵守传入的 Context；取消不能撤销已发生的外部副作用。此版本不提供重试、并行工具执行或隐式回退。绝不自动重放有副作用的操作。

## 6. Store、Session 隔离与失败原子性

```go
type Store interface {
    BeginRun(ctx context.Context, initial RunSnapshot) (SessionSnapshot, RunSnapshot, error)
    CommitRun(ctx context.Context, change RunCommit) (RunSnapshot, error)
    LoadRun(ctx context.Context, runID string) (RunSnapshot, error)
    LoadSession(ctx context.Context, sessionID string) (SessionSnapshot, error)
    AbortRun(ctx context.Context, sessionID, runID string) error
}
type RunCommit struct {
    ExpectedRunRevision uint64
    Next RunSnapshot
}
```

BeginRun 是一个原子操作：Session 不存在时创建它，验证 AgentID 绑定关系，拒绝已被占用的 Session 或重复 RunID，记录 Created 状态的 Run（包含用户消息），以 RunID 预占 Session，并返回已分配修订号的快照。出错时不得发生部分修改。共享 Store 必须协调所有调用者，包括多个 Kernel 实例。不同 Session 可以并发执行。Session 修订号在预占、释放、历史发布时变化；Run 修订号在每次提交时变化。Start 使用返回的 Session 历史作为稳定的上下文前缀。v0.0.1 不提供公开的历史修改操作。

CommitRun 检查身份、活跃预占权和预期 Run 修订号，复制传入的完整下一状态快照并递增 Run 修订号；终态提交还须原子释放预占权。在 Completed 时，在同一事务内将完整且经过验证的对话记录（从输入到最终 Assistant 回答）追加至 Session 历史。Failed/Cancelled 的终态提交不改变 Session 历史。出错时不得部分提交。完整快照是初期为了简单性作出的取舍，不是持久化存储格式或性能保证；#4 可以提出保持相同原子性的增量表示。

**D1 需要批准：** 与部分发布的对话不同，失败或取消的 Run 不会改变模型可见的 Session 历史。暂存的对话记录、已完成的工具结果及已记录的 Step 仍可以通过 Run 快照查询。流式输出的部分文本不是已提交的 Message。这可从后续上下文中消除悬空工具调用，但不会消除外部副作用，也不保证用户能够在后续提示词中引用失败轮次。

Store 错误属于致命错误，不是普通工具结果。如果终态提交本身失败，句柄仍以 Failed/storage_error 结束，且没有权威最终输出；GetRun 可能显示最后一次成功存储的非终态快照。使用新的、有界的清理 Context（而不是已经取消的 Run Context）尝试调用 AbortRun。AbortRun 幂等，检查所有者，仅释放该 Run 的预占权，不发布历史，不删除已记录的证据。如果清理失败，报告错误并让 Session 保持不可用，直到宿主介入，而不是冒险允许两个写入者。这是对正常终态提交/终态事件不变量以及之前无条件释放表述的明确例外；接受提案后必须反映到规范中。Store 实现必须提供确定性的全有或全无错误语义；结果不确定的分布式提交不在范围内。

## 7. Event 契约、顺序与背压

```go
type Event struct {
    Version uint16 // Initial event schema version 1.
    RunID string
    Sequence uint64
    Type EventType
    Timestamp time.Time
    StepID, MessageID, ToolCallID string
    Delta string
    Message *Message
    Usage *Usage
    Failure *RunError
    Result *RunResult
}
```

使用带类型标记的载荷契约：必填字段取决于 Type，无关的载荷字段应缺省。事件 ID 与真实 Run/Step/Message/Call 身份关联；临时 message.delta 与 message.completed 共享预分配的 MessageID。Sequence 从 1 开始，在每个 Run 内严格递增；不保证全局顺序或持久化投递。公开事件是副本。不必向消费者公开原始工具参数片段。事件及日志不包含凭据、提供商请求头或原始敏感错误；宿主负责保护可能敏感的消息及工具数据。

正常顺序：

```mermaid
sequenceDiagram
    participant H as Host
    participant K as Kernel
    participant M as Model
    participant T as Tool
    H->>K: Start
    K-->>H: run.started
    K-->>H: model.started
    K->>M: Stream
    M-->>K: text_delta
    K-->>H: message.delta (immediate)
    M-->>K: completed (tool_calls)
    K-->>H: model.completed
    K-->>H: message.completed
    K-->>H: tool.started
    K->>T: Execute
    T-->>K: result
    K-->>H: tool.completed
    Note over K,M: Repeat model round
    K-->>H: run.completed (after terminal commit)
```

run.started 在 Running 状态提交后发出；model.started/tool.started 在 Step 开始被记录后发出；message.delta 是临时内容，先于完成事件发出。拼接完成的 Assistant 消息和模型 Step（包括 Usage）成功提交后，依次发出 model.completed 和 message.completed。被拒绝的工具发出 tool.failed 而不发 tool.started；普通执行错误在 tool.started 之后发出 tool.failed。工具结果事件在结果记录后发出。致命的模型失败不发 model.completed，由终态失败描述；如果无法提交结果，失败或中断的工具尝试可由终态失败表示。正常终态事件在原子终态提交之后发出；只有 §6 的存储失败例外路径允许在状态未持久化时发出 run.failed。在 Created 阶段取消可以只发终态事件。

每个 Run 拥有一个预先分配的有界实时队列，在执行开始前即可使用。Events() 返回同一个单消费者流；无回放、广播或 SSE 传输。Next(ctx) 等待下一事件，正常终态投递结束后返回 io.EOF；读取被取消时返回 Context 错误（不取消 Run）；因消费者过慢而分离时返回可区分的溢出错误。Close 幂等，仅分离消费者。溢出状态会持续保留，且独立于队列容量而可观察；丢弃尚未读取的缓冲事件并分离，绝不静默跳过事件或阻塞 Run。只要消费者保持连接且容量允许，正常终态事件必须可读取；溢出可能阻止终态事件投递，但 Wait 仍然独立且权威。#8 必须定义并测试缓冲容量及关闭同步；保持容量有限，避免竞态或 Goroutine 泄漏。不得人为延迟或切分完整文本来伪造流式输出。

## 8. 生命周期、步数统计与错误

```go
type RunError struct {
    Code ErrorCode
    Message string
    RunID, StepID, ToolCallID string
}
```

使用机器可读的错误码：invalid_input、session_busy、not_found、model_error、protocol_error、tool_rejected、tool_error、limit_exceeded、storage_error、internal_error 和 cancelled。事件流溢出是独立的消费者错误，不是 Run 失败。暴露给 Go 调用者的错误值可以实现 error 接口；仅持久化安全的类型化数据，而非任意 error 对象或堆栈。绝不包含秘密；对公开错误按需保留 errors.Is/errors.As 的行为。

引擎将每个 Run 的状态转换串行化；不同 Session 可以并发执行。Step 序号从 1 开始，统计每次模型调用尝试和每次工具调用尝试（包括校验拒绝），不统计 Delta、阶段转换或存储调用。在预留下一 Step 之前检查取消、Run 截止时间和剩余预算。在发起外部调用之前持久化 Step 开始记录；如果持久化失败，不得发起调用。最后一个可用 Step 可以是成功完成的模型 Step；只有需要再执行一步时才以 limit_exceeded 失败。InvocationTimeout 受 Run 剩余时间限制；模型超时使 Run 失败；仅单个工具超时时，如果整个 Run 仍有效，则视为普通工具失败。如果在作出终态决策之前观察到 Run 截止时间到期或取消，则优先处理。定义确定性的竞态测试，而不是声称提供实际时钟时间保证。

协作式取消传递给活跃模型流/工具执行器；等待其返回后再释放 Session。忽略 Context 的适配器可能延迟终止并继续占用预占权。不得假装取消提供抢占、exactly-once 执行或回滚。终态结果选定后绝不发起新的调用。终态提交竞态由引擎串行裁决；成功提交之后发生的取消不能将 Completed 改为 Cancelled。即使 Run Context 已到期，也使用有界清理 Context 进行终态持久化及释放。

## 9. 包与实现边界

契约不得导入具体适配器或引擎实现。保持依赖图无环；只要维护者批准，单一公开根包或职责集中的多个包均可接受。不要仅为对应架构图而创建目录。#4 交付真实的 Go 类型、接口、文档及契约不变量测试；不提供占位引擎实现、伪生产提供商或空子系统。#5～#8 基于已同意的契约实现；#9 集成并实现公开的 Start/GetRun；#10 进行端到端验证。

| 负责人 | 交付内容 |
| --- | --- |
| #4 | 具体且经过审查的签名、枚举、类型化载荷、所有权/复制规则；仅提供契约本身所需的校验辅助函数；更新规范和测试。 |
| #5 | 原子内存 Store、预占、快照、修订号及失败测试。 |
| #6 | 标准化模型流和确定性 Fake Model、拼接/Usage 测试。 |
| #7 | Registry、Schema 校验、串行执行语义及 Fake Tool。 |
| #8 | 有界事件流、溢出/关闭及执行控制基础机制。 |
| #9 | 引擎生命周期、公开 Start/GetRun、上下文组装、集成及终态语义。 |
| #10 | 离线公开 API 验收矩阵、示例及文档。 |

## 10. 验收与审查

- [ ] 维护者在实现之前接受 D1～D6 或要求修改。
- [ ] #4 将已接受的提案同步至 spec.md 和中文译本，不存在互相冲突的权威规范。在代码/GoDoc 中记录确切的已批准 Go 签名。
- [ ] 契约测试覆盖 ID/关联关系、不包含活跃对象的序列化、枚举/角色不变量、可选 Usage（包括零），以及存在辅助代码处的修改隔离。
- [ ] 下游测试覆盖原子 Session 准入和终态发布、失败/取消历史隔离、存储失败清理、提供商完成之前的真实增量 Delta、多调用顺序、非法流、校验拒绝、溢出/关闭、截止时间/取消竞态及重复 Wait。尽可能使用确定性同步屏障，而非依赖时间的 Sleep。
- [ ] 在本地运行 gofmt、go vet、go test、go test -race 和 go build，记录实际 Go 版本/结果；不使用 GitHub Actions。
- [ ] 本提案不规定源码布局，不扩大 v0.0.1 范围。此设计 PR 不关闭 #4。
