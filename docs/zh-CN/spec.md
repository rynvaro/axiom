# 执行规范

[English](../spec.md) · [架构](architecture.md)

**状态：** v0.0.1 提议中的语言无关行为规范。接口名称为示意，尚非稳定 API。英文版本为权威；实现前需维护者审阅。

## 1. 数据与所有权

| 实体 | 最小字段/职责 |
| --- | --- |
| AgentDefinition | ID、指令、模型引用、允许的工具、默认限制 |
| Session | ID、Agent 引用、有序已提交消息、修订号 |
| Run | ID、Session ID、配置快照、状态、阶段、步数、Usage、时间、结果 |
| Step | ID、Run ID、序号、类型（模型/工具）、状态、尝试次数（初始 1）、耗时和结果/错误 |
| Message | ID、角色、类型化内容、可选工具调用或结果关联 |
| ToolCall | 调用 ID、注册工具名、完整 JSON 参数 |
| ToolResult | 调用 ID、成功/错误状态、结果内容 |
| Event | 规范版本、Run ID、序列号、类型、时间、可选 Step/Message/Call ID、载荷 |

ID 在其声明范围内唯一。启动时快照指令、工具定义、限制，不序列化密钥或活跃句柄。保留消息角色和调用/结果关联；工具内容是数据而非高权限指令。第一版支持文本和结构化工具调用/结果，不支持多模态。

Session 拥有已提交消息，Run 拥有执行进度和结果。同一 Session 最多一个活跃 Run，冲突返回 busy；不同 Session 可独立执行。不得隐式共享可变运行状态。

## 2. 概念接口

```text
Kernel.Start(sessionID, agentDefinition, userInput, limits) -> RunHandle
RunHandle.Events() -> ordered event stream
RunHandle.Wait() -> terminal RunResult
RunHandle.Cancel() -> acknowledgement
Kernel.GetRun(runID) -> state snapshot
Model.Stream(context, ModelRequest) -> ModelEvent stream
ToolRegistry.Resolve(name) -> ToolDefinition + ToolExecutor
ToolExecutor.Execute(context, validatedCall) -> ToolResult
Store.LoadSession(id), Store.LoadRun(id)
Store.Commit(expectedRevision, stateAndMessageChanges)
```

非流式 Provider 可把完整响应转换为单个最终事件，但不能声称是 token 流式。内核必须汇集完整标准响应。宿主注入模型、注册表、存储。第一版内存实现应原子更新相关状态和消息；持久化事务暂缓。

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

Running 各阶段均可通过外层边进入失败/取消。终态互斥且不可改变；取消与完成竞态以最先提交的终态为准。Waiting/Resume 暂缓。

## 4. 执行算法

1. 校验配置，独占 Session，快照限制，记录输入与初始 Run。
2. 由指令、有序消息、允许的工具 Schema 构造模型请求。
3. 每次模型/工具调用（含失败和无效尝试）计一步；调用前检查截止时间、取消、剩余步数。默认不重试。
4. 按调用 ID 累积文本及工具参数片段；不执行不完整参数。适配器将厂商索引映射为稳定 ID。
5. 完整响应有效后提交助手消息。无工具调用则提交最终 Completed；否则按声明顺序处理，每个调用生成一个关联结果，再调用模型。
6. 校验工具注册、允许列表、Schema 和限制。未知/禁用工具、错误参数不执行，作为结构化错误结果返回；普通工具失败也可交给模型。重复调用 ID 等非法响应结构属于致命协议错误。不得自动重放有副作用的工具。
7. 提交工具结果，重新构造上下文。致命模型/存储/协议错误或限制耗尽进入 Failed；接受取消后不启动新工作，通知活跃依赖。始终释放 Session 独占权。

被中断的工具批次不可破坏后续上下文。第一版保留执行记录，但下一次模型请求将未完成轮次整体排除，保留此前完整对话前缀；不隐式重试。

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
    K-->>C: message.completed
    K-->>C: tool.started / tool.completed
    K-->>C: run.completed / run.failed / run.cancelled
```

最低事件集合：run.started、model.started、message.delta、message.completed、model.completed、tool.started、tool.completed、tool.failed、run.completed、run.failed、run.cancelled。工具拒绝只发 tool.failed；模型失败可由终态错误表示。模型提供 Usage 时，在完成事件记录并只累计一次；未知不等于零。文本片段可能属于中间轮次，流失败不提交残缺消息，最终 RunResult 才是权威输出。

Run 内序号递增。第一版单个实时消费者即可；使用有界缓冲，消费者过慢时明确报告溢出并断开，不能无限阻塞引擎或谎称无损。Wait/GetRun 独立可用。终态提交后发终态事件；断开的消费者仍可 Wait。无持久化回放或重连保证，事件不得泄露凭据。

## 6. 执行限制与错误

宿主设置有限最大步数及 Run 超时；可选单调用超时不能超过 Run 截止时间。Usage 第一版仅记录，不执行 token/费用预算。取消传给适配器，但不能回滚外部副作用。

错误类别：输入非法、会话忙、模型/协议、工具拒绝/执行、限制耗尽、存储/内部、取消。携带安全错误描述和关联 ID。工具错误可恢复，除非无法维持内核不变量。第一版无自动重试、降级或恢复。

## 7. 验收

- 无工具回答、计算器工具后再次调用模型。
- 多工具顺序执行，未知/非法工具绝不执行。
- 拼接工具参数后校验；处理非法响应和重复 ID。
- 文本片段有序，区分临时、中间与最终输出。
- 流中途失败不提交残缺消息。
- 步数、超时、取消产生唯一终态。
- 消费者慢或断开不阻碍完成，溢出明确。
- Session 隔离和同 Session 并发拒绝。
- 中断批次不破坏后续上下文；存储失败明确报告。
- Usage 不重复累计，未知与零区分。
- 离线确定性测试；可选真实模型示例位于内核依赖图之外。

## 8. 暂缓

持久化 Checkpoint、租约、恢复和副作用幂等、暂停恢复、审批、并行工具、上下文中间件、Token 预算、多订阅者与回放、多 Agent 和调度。以真实需求推动设计，不提前新增空的公开接口。
