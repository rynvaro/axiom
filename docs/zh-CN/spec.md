# 执行规范

[English](../spec.md) · [架构](architecture.md)

**状态：** v0.0.1 语言无关行为规范，已与被接受的核心契约设计提案（[提案 0001](proposals/0001-core-contracts.md)，PR #12 接受、Issue #4 实现）对齐。包边界与 RunRef 身份映射遵循[提案 0002](proposals/0002-package-architecture.md)（维护者决定记录于 [Issue #15](https://github.com/rynvaro/axiom/issues/15#issuecomment-7314903248)，PR #16 合并的是提案文档）。接口名称为示意，尚非稳定 API。MUST 表示不变量，SHOULD 表示建议。实现前需维护者审阅。

## 1. 数据与所有权

| 实体 | 最小字段/职责 |
| --- | --- |
| AgentDefinition | ID、指令、模型引用、允许的工具、默认限制 |
| Session | ID、Agent 引用、有序已提交消息 |
| Run | Ref（Session ID + Run ID）、配置快照、状态、阶段、步数、Usage、时间、结果 |
| Step | ID、Run ID、序号、类型（模型/工具）、状态、尝试次数（初始 1）、耗时和结果/错误 |
| Message | ID、角色、类型化内容、可选工具调用或结果关联 |
| ToolCall | 调用 ID、注册工具名、完整 JSON 参数 |
| ToolResult | 调用 ID、成功/错误状态、结果内容 |
| Event | 规范版本、RunRef、序列号、类型、时间、可选 Step/Message/Call ID、载荷 |
| FailureHistoryPolicy | 失败历史发布策略：默认隔离 / 可选保留 |
| RunFailureNotice | 保留策略下失败 Run 的类型化终态通知 |

ID 在其声明范围内唯一。启动时快照指令、工具定义、限制，不序列化密钥或活跃句柄。保留消息角色和调用/结果关联；工具内容是数据而非高权限指令。系统指令由冻结的 Run 配置为每次模型请求合成，绝不存入 Run 记录或 Session 历史。第一版支持文本和结构化工具调用/结果，不支持多模态。

Session 拥有已提交消息，Run 拥有执行进度和结果。同一 Session 最多一个活跃 Run，冲突返回 busy；不同 Session 可独立执行。不得隐式共享可变运行状态。

跨越公开边界的可变数据值是独立拥有的深拷贝：双方不得共享可变别名。引擎绝不能把冻结的 RunConfig 或已存储的 Session/Run 快照的别名暴露给适配器或调用方。这适用于引擎组装的 model.Request 各值、tool.Registry.Resolve 返回的 ToolDefinition、model.Stream.Next 与 event.Stream.Next 返回的事件、RunHandle.Wait 返回的 RunResult，以及 Store 返回或接收的快照（Store 在保留输入快照前会深拷贝，绝不改调用方的输入；调用方调完可复用原来的）。Live 接口句柄不适用本规则：model.Stream、event.Stream、tool.Executor 与 RunHandle 各有自己的生命周期契约，不会被拷贝。Registry.Resolve 返回的 ToolDefinition 是拷贝的数据值，与它一同返回的 Executor 是 live 句柄。Registry（#7）、事件流（#8）、引擎（#9）与 Store（#5）各自在其边界一侧实现拷贝；本契约先定下规则，让适配器与调用方在这些 Issue 落地前就能依赖它。

消息角色不变量：system 和 user 消息只用文本；assistant 消息用文本和/或工具调用，绝不带工具结果；tool 消息恰好带一个工具结果且不带文本。工具输出只存在于工具结果中。无文本也无工具调用的 stop 响应属于协议错误，不是空消息。

失败历史发布按 Agent 配置、可按 Run 覆盖、启动时冻结。默认失败或取消的 Run 不向 Session 历史发布任何内容（隔离），下一 Run 从上一个已完成的对话前缀开始。选择保留时，只发布最长有效已提交前缀加一个类型化失败通知；未完成的工具调用批次及之后内容全部排除，不伪造结果，工具调用批次只有在结果按声明顺序紧跟调用消息时才发布，且消息 ID 在同一 Run 内唯一：重复的 ID 会截断已发布前缀并排除整个受影响批次。通知须警告被省略的调用可能已经产生外部影响。通知的 AfterMessageID 是该通知 Ref 所指失败 Run 的最后一条保留消息的 ID，若该 Run 未保留任何消息则为空；它绝不指向其他 Run 的消息。同一 Run 内向模型报告的工具错误不受该策略影响：它只约束跨 Run 发布。后续 Run 即使在隔离策略下也会收到已发布的通知，因为通知属于历史，不是被保留的失败。

## 2. 概念接口

```text
Kernel.Start(context, RunRequest) -> RunHandle
RunHandle.Ref() -> RunRef
RunHandle.Events() -> ordered event stream
RunHandle.Wait() -> terminal RunResult
RunHandle.Cancel() -> acknowledgement
Kernel.GetRun(RunRef) -> state snapshot
Model.Stream(context, model.Request) -> model.Event stream
tool.Registry.Resolve(name) -> domain.ToolDefinition + tool.Executor
tool.Executor.Execute(context, validatedCall) -> 输出文本或错误；引擎据此构造 ToolResult
store.Store.BeginRun(context, initialRun) -> Session and Run snapshots
store.Store.CommitRun(context, store.Commit) -> Run snapshot
store.Store.LoadSession(id), store.Store.LoadRun(RunRef)
store.Store.AbortRun(context, RunRef)
store.SessionDeleter.DeleteSession(context, id) -> optional removal of one idle Session aggregate
```

非流式 Provider 把完整文本和工具调用作为事件发出，再发完成事件，但不能声称是 token 流式。内核必须汇集完整标准响应。宿主注入模型、注册表、存储。第一版内存实现应原子更新相关状态和消息；持久化事务暂缓。

BeginRun 是一次原子操作：Session 不存在则创建，校验 AgentID 绑定，拒绝占用中的 Session 或同一 Session 内重复的 RunID，记录 Created 状态的 Run（含用户消息），按 RunID 独占 Session，返回带 Run 修订号的快照。出错时无部分修改。初始快照必须是 Created 状态的 Run，带有效 Run Ref、Config AgentID、已知的失败历史策略、正数的 MaxSteps 与 Timeout、非负的 InvocationTimeout、无 Steps、无终态 Failure，记录以用户消息开头。Store 在保留初始快照前会深拷贝，绝不改调用方的输入；调用方调完可复用原来的。CommitRun 检查身份、活跃独占权、期望的 Run 修订号、提交的 RunConfig 与入场时冻结的是否一致，以及提交的记录是否保留了入场时的初始记录前缀；在保留前深拷贝传入的完整下一快照并递增 Run 修订号，终态提交同时原子释放独占权。终态发布在同一事务内完成：Completed 时把整段已验证记录追加到 Session 历史，失败或取消时按冻结的失败历史策略执行。出错时无部分提交。Run 修订号每次提交变化；Session 没有修订号。AbortRun 幂等且校验归属：只释放该 Run 的独占权，绝不发布历史，不删除已有证据。存储实现必须返回快照的深拷贝，并在保留输入快照前深拷贝，绝不改调用方的输入。

DeleteSession（可选的 store.SessionDeleter 能力，提案 0005）原子删除一个空闲 Session 聚合：其 Session 记录、历史、失败通知与全部 Run 记录。不逐个改动已存快照。Session 不存在，或等待期间条目已被删除，都是幂等成功。空 ID 为 invalid_input。存在活跃独占权时（含异常清理失败后仍被占用的情况）报告 session_busy 且不做任何修改；删除不是强制中止、独占权修复或恢复机制。操作线性化前观察到的取消报告上下文错误且不修改。已选中条目的陈旧操作报告 not_found，绝不对分离状态操作或静默重定向到替代条目；BeginRun 对初始不存在的 ID 保留隐式创建规则。删除后，已返回的不可变快照与活跃终态 handle 仍可使用；之后再查 Store 报告 not_found，除非该 ID 此后被重建。SessionID 代表一次会话生命周期的身份，不是可复用的用户 ID 或槽位：重用已删除的 ID 仅在宿主侧对旧生命周期的未完成请求做了静默与隔离的前提下有效，因为重建后首次出现且完全相同的引用无法区分。Store 防止针对分离条目的操作与对已选中旧条目的静默重定向，但不承诺无条件的跨代安全。

## 3. 状态与阶段

Run 状态：Created、Running、Completed、Failed、Cancelled。Running 内部阶段：Preparing、CallingModel、Evaluating、ExecutingTool、Committing。

```mermaid
stateDiagram-v2
    [*] --> Created
    Created --> Running: Start
    Created --> Cancelled: Cancel
    state Running {
        [*] --> Preparing
        Preparing --> CallingModel
        CallingModel --> Evaluating: 完整响应
        Evaluating --> ExecutingTool: 有待执行调用
        ExecutingTool --> Committing: 结果就绪
        Committing --> ExecutingTool: 还有调用
        Committing --> Preparing: 全部处理完
    }
    Running --> Completed: 最终回答提交
    Running --> Failed: 致命错误或限制
    Running --> Cancelled: 接受取消
    Completed --> [*]
    Failed --> [*]
    Cancelled --> [*]
```

Running 各阶段均可通过外层边进入失败/取消。终态互斥且不可改变；取消与完成竞态以最先提交的终态为准。这句话确定的是哪个结果具有权威性。请求是否被接受另行决定：只有在引擎发布该 Run 的不可变终态快照之前，取消请求才会被接受；快照一旦发布，不再接受新的取消请求。因此，观察到终态事件（或其后流的正常结束）的消费者可以确定，随后的 Cancel 一定返回 false。而在发布之前被接受的取消，仍可能输给已经提交的终态结果，包括请求到达时已经在途的终态提交。Waiting/Resume 暂缓。

引擎在发出 run.started 或调用任何外部依赖之前，先把 Created 提交为 Running；启动前被取消的 Run 直接把 Created 提交为 Cancelled。如果终态提交本身失败，handle 仍然以 Failed 与存储错误返回，且没有权威的最终输出；GetRun 可返回上一次成功存储的非终态快照。引擎随后用新的有界清理上下文（不是已取消的 Run 上下文）尝试 AbortRun。清理失败时报告错误，Session 保持不可用，直到宿主介入，而不是冒两个写入者并存的风险。这是对常规终态提交与终态事件不变量、以及下文无条件释放措辞的明确例外。只有这条存储失败例外路径会发出带未持久化状态的 run.failed 事件。

取消是合作式的：取消会传给活跃的模型流与工具执行器，引擎等活跃调用返回后才释放 Session 独占权。忽略上下文的适配器可能延迟终止并保留独占权。取消不提供抢占、精确一次执行或回滚。

## 4. 执行算法

1. 校验配置，独占 Session，快照限制，记录输入与初始 Run。
2. 由指令、有序消息、允许的工具 Schema 构造模型请求。合成的系统消息只为本次请求由冻结的 Run 配置生成；已发布的失败通知按发布顺序传给模型，作为明确标注的内核来源、非特权运行时数据，至少包含此前 Run 的完整 Ref、终态、安全的错误码与错误信息、时间锚点和未完成批次警告。
3. 每次模型/工具调用（含失败和无效尝试）计一步；调用前检查截止时间、取消、剩余步数。默认不重试。
4. 按调用 ID 累积文本及工具参数片段；不执行不完整参数。适配器将厂商索引映射为稳定 ID。每个 tool_call_start 事件携带 Ordinal，即该调用在一次模型调用内的零基逻辑位置。适配器把厂商声明的位置（例如 OpenAI 的索引）映射为 Ordinal；没有独立声明位置的协议，由适配器显式按声明顺序赋值。CallID 仍是分片关联标识。流的到达顺序不决定执行顺序。适配器把厂商的完成原因归一化为 stop、tool_calls、length 或 content_filter 之一；无法识别的原因属于协议错误，绝不能当作成功停止。
5. 完整响应有效后提交助手消息。无工具调用则提交最终 Completed；否则按声明顺序处理，每个调用生成一个关联结果，再调用模型。声明顺序即 Ordinal 升序。成功的 tool_calls 完成要求已声明调用的 Ordinal 构成唯一的稠密集 0..n-1：负数 Ordinal、不同调用重复 Ordinal、完成时缺失或越界的 Ordinal 都属于协议错误；不执行工具，不提交残缺助手消息。未成功的 length 或 content_filter 完成不要求稠密集。无文本也无工具调用的 stop 响应属于协议错误，不是空的最终消息。引擎拒绝标准化的模型响应时（例如重复调用 ID 或空助手响应），失败属于协议错误；invalid_input 只保留给宿主输入与配置，不用于转发模型响应。length 或 content_filter 属于未成功完成：Run 以模型错误失败，有效 Usage 只计一次，模型步骤失败，不提交残缺消息，不执行工具，不发出 model.completed 或 message.completed 事件。未成功完成时非法的 Usage 属于协议错误；此前已记录的有效累计保持不变，Run 取消与截止时间的既有优先级不变。
6. 校验工具注册、允许列表、Schema 和限制。Schema 校验对每个已解析的允许定义都是强制的，包括宿主提供注册表中的定义。未知/禁用工具、错误参数不执行，作为结构化错误结果返回；普通工具失败也可交给模型。重复调用 ID、无效工具调用 Ordinal 等非法响应结构属于致命协议错误。工具 Schema 使用 JSON Schema Draft 2020-12 子集：只支持 type（单个字符串）、properties、required、additionalProperties（布尔或 Schema；缺省表示允许）、items、enum、description；拒绝 $ref、组合、条件、format 关键字、布尔 Schema（additionalProperties 除外）、远程引用、非法 JSON、尾随内容和重复对象键。不得自动重放有副作用的工具。
7. 提交工具结果，重新构造上下文。致命模型/存储/协议错误或限制耗尽进入 Failed；接受取消后不启动新工作，通知活跃依赖。始终释放 Session 独占权，但终态清理失败时除外，此时 Session 保持不可用，直到宿主介入（见第 3 节）。

工具执行器错误的映射顺序如下：(1) Run 上下文已结束时，Run 超时或取消结果优先，不论执行器返回什么错误；(2) 内核不变量失败，或受信任执行器返回的工具不变量哨兵，属于致命内部错误；(3) 只有单次调用上下文超时，属于工具错误（超时）；(4) 有效的 tool.PublicError 属于工具错误，并携带其授权消息：以第一个 errors.As 匹配为准，仅当其 Message 非空（含有非空白字符）、为合法 UTF-8 且至多 4096 个 UTF-8 字节时才采用，无效、超限或类型化 nil 匹配回落到固定通用消息，引擎不会越过无效的首个匹配继续查找；(5) 其他任何非空执行器错误都属于工具错误，消息为固定的 "tool execution failed"，即使它包装了上下文错误而相关上下文仍有效；(6) 上下文有效且错误为空属于成功。错误时返回的文本被忽略。任何已注册宿主的执行器都可以返回工具不变量哨兵；注册本身就是 v0.0.1 的信任边界，不是额外的特权或信任标记，该哨兵只用于真正的不变量失败，绝不用于普通业务错误。错误结果的工具结果文本为空，安全且关联的失败信息承载错误。

经过验证的 PublicError 消息出现在失败的 ToolResult（已提交的 transcript 与步骤）、tool.failed 事件、后续一次模型请求（如果发生）以及 Session 历史中：已完成的 Run 在 Retain 与 Isolate 下都会发布；失败或取消的 Run 在 Retain 下，仅当失败调用所在的批次在失败点之前已完成时，其有效保留前缀中包含该消息。模型可见性取决于后续请求实际包含该结果（正常的 staged transcript 或有效的已发布历史）；Store 提交失败时不保证任何结果发布。执行器作者对所授权消息的安全性负责，验证无法识别机密。

被中断的工具批次不可破坏后续上下文。第一版保留执行记录，但下一次模型请求将未完成轮次整体排除，保留此前完整对话前缀；不隐式重试。默认隔离策略下失败或取消的 Run 不发布任何内容；选择保留策略时只发布最长有效已提交前缀加一个类型化失败通知，见第 1 节。

## 5. 流式输出与事件

```mermaid
sequenceDiagram
    participant M as 模型适配器
    participant K as 内核
    participant C as 消费者
    M-->>K: 文本片段
    K-->>C: message.delta（临时）
    M-->>K: 工具参数片段
    M-->>K: 完整响应
    K->>K: 校验与提交
    K-->>C: model.completed
    K-->>C: message.completed
    K-->>C: tool.started / tool.completed
    K-->>C: run.completed / run.failed / run.cancelled
```

最低事件集合：run.started、model.started、message.delta、message.completed、model.completed、tool.started、tool.completed、tool.failed、run.completed、run.failed、run.cancelled。工具拒绝只发 tool.failed；模型失败可由终态错误表示。模型提供 Usage 时，在完成事件记录并只累计一次；未知不等于零。文本片段可能属于中间轮次，流失败不提交残缺消息，最终 RunResult 才是权威输出。

每个事件类型的必需载荷不同，无关载荷字段为空：

| 事件类型 | 必需载荷 |
| --- | --- |
| run.started | 除基础字段外无 |
| model.started | StepID |
| message.delta | MessageID、Delta |
| message.completed | MessageID、Message |
| model.completed | StepID；厂商上报 Usage 时带 Usage |
| tool.started | StepID、ToolCallID |
| tool.completed | StepID、ToolCallID |
| tool.failed | StepID、ToolCallID、Failure |
| run.completed | Result |
| run.failed | Failure |
| run.cancelled | Failure，取消原因 |

Run 内序号从 1 开始严格递增。临时的 message.delta 与随后的 message.completed 共用同一个预分配 MessageID。事件跟随它所描述的提交：run.started 跟随已提交的 Running 状态；model.started 与 tool.started 跟随已记录的步骤开始；model.completed 在 message.completed 之前，两者都跟随助手消息与模型步骤的成功提交（含 Usage）。正常终态事件跟随原子终态提交；只有第 3 节的存储失败例外路径会发出带未持久化状态的 run.failed 事件。

第一版单个实时消费者即可；使用有界缓冲，消费者过慢时明确报告溢出并断开，不能无限阻塞引擎或谎称无损。溢出错误与提前显式关闭的关闭错误不同，溢出在关闭后仍然报告。正常终态交付后流以 EOF 结束，正常耗尽后的关闭保留 EOF；被取消的读取报告上下文错误，且不取消 Run。关闭幂等，只断开消费者。Wait 独立可用且具权威性，包括终态存储失败的例外情形；GetRun 返回上一次成功存储的快照。断开的消费者仍可 Wait。无持久化回放或重连保证，事件不得泄露凭据。

## 6. 执行限制与错误

宿主设置有限最大步数及 Run 超时；可选单调用超时，其有效值受剩余 Run 时间限制。Usage 第一版仅记录，不执行 token/费用预算。取消传给适配器，但不能回滚外部副作用。

错误类别：invalid_input、session_busy、not_found、model_error、protocol_error、tool_rejected、tool_error、limit_exceeded、storage_error、internal_error、cancelled。携带安全错误描述和关联 ID。工具错误可恢复，除非无法维持内核不变量。负数、非法或溢出的 Usage 即使在未成功完成时也属于协议错误；该事件不累计任何非法或部分应用的 Usage。模型适配器用匹配 model.ErrProtocol 的错误报告违反所支持模型响应协议的情况（畸形的线上传输数据、不一致的工具调用身份、无效的工具调用 Ordinal、未知的 finish reason 或无效的终结帧）。引擎在上下文优先规则之后将其归类为 protocol_error，并使用固定的安全错误描述；在 Next 路径上，真正的提前 EOF 保留其现有的 protocol_error 诊断，且优先于 sentinel。一次调用在得到可用的 completed 事件之前返回非空错误时，计一次、Usage 未知，即使适配器已看到未上报的 usage 帧；此前已记录的有效 Usage 总量与上报调用次数保持不变。不得为此合成 completed 事件。已有 completed 事件的记账保持不变。第一版无自动重试、降级或恢复。

## 7. 验收

- 无工具回答、计算器工具后再次调用模型。
- 多个完整工具调用按声明的 Ordinal 顺序执行；未知/非法工具绝不执行。
- 拼接工具参数后校验；处理非法响应、重复 ID 与无效 Ordinal。
- 文本片段有序，区分临时、中间与最终输出。
- 流中途失败不提交残缺消息。
- 步数、超时、取消产生唯一终态。
- 消费者慢或断开不阻碍完成，溢出明确。
- Session 隔离和同 Session 并发拒绝。
- 中断批次不破坏后续上下文；存储失败明确报告。
- Usage 不重复累计，未知与零区分。
- 失败历史默认隔离；保留策略下只发布最长有效已提交前缀加一个类型化通知，未完成工具批次排除在外。
- length 与 content_filter 完成使 Run 以模型错误失败，有效 Usage 只计一次，不提交残缺消息。
- 空助手响应和非法 Usage 属于协议错误。
- 超出 Draft 2020-12 子集的工具 Schema、重复 JSON 键和非法 JSON 均被拒绝。
- 执行器错误按既定顺序映射：Run 上下文结束优先，其次工具不变量，再次单次调用超时，然后是携带授权消息的有效 tool.PublicError，其余执行器错误均作工具错误（固定通用消息）。
- 有效的 tool.PublicError 将其授权消息体现在失败的 ToolResult、tool.failed 事件、后续模型请求及按文档说明的 Session 历史中；无效、超限或类型化 nil 匹配回落到通用消息。
- 事件溢出、显式关闭、正常 EOF 与被取消读取彼此区分。
- Created 在发出 run.started 或调用任何外部依赖之前提交为 Running；启动前取消的 Run 直接把 Created 提交为 Cancelled。
- 系统指令按每次模型请求合成，绝不存入记录或历史。
- 终态提交失败时，活跃 handle 以 Failed 与存储错误返回且无权威最终输出；GetRun 返回上一次成功存储的非终态快照，并用新的有界清理上下文尝试 AbortRun。清理失败时 Session 保持不可用，直到宿主介入。
- BeginRun 是原子的：校验 AgentID 绑定，拒绝占用中的 Session 或同一 Session 内重复的 RunID，出错时无部分修改。
- 可选的会话删除原子删除一个空闲聚合；Session 不存在或已被删除是幂等成功，空 ID 为 invalid_input，存在活跃独占权时（含清理失败后卡住的情况）报告 session_busy 且不修改。
- 已选中条目的陈旧操作报告 not_found，不做分离写入、分离读取或静默重定向；BeginRun 对初始不存在的 ID 保留隐式创建，重建后首次出现的相同引用指向新的生命周期。
- 已返回的不可变快照与活跃终态 handle 在删除后仍可使用；即使持久化状态在终态提交与解析之间被删除，Wait 仍从独立的活跃快照解析。
- 事件载荷按必需/可选表执行；序号从 1 开始，临时与最终消息事件共用一个 MessageID，model.completed 在 message.completed 之前。
- 非流式 Provider 把完整文本与工具调用作为事件发出，再发完成事件；Wait 的上下文只取消等待本身，Wait 可多次调用。
- 同一条助手消息内重复的 ToolCall ID 被拒绝。
- 离线确定性测试；可选真实模型示例位于内核依赖图之外。

## 8. 暂缓

持久化 Checkpoint、租约、恢复和副作用幂等、暂停恢复、审批、并行工具、上下文中间件、Token 预算、多订阅者与回放、多 Agent 和调度。以真实需求推动设计，不提前新增空的公开接口。

ADR 0001 中列出的、被接受的核心契约提案已经解决的暂缓问题——Session 独占与修订号原子提交、中断轮次可见性（失败历史策略）、步骤与错误核算、取消与终态竞态（含终态提交时的存储失败）、流完成/错误/溢出信号、缺失数据下的 Usage 累计、模型/工具事件顺序与身份——现已成为本规范的一部分，见第 1–7 节。
