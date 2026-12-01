# 提案 0002 — Go Package 架构与公共 API

[English](../../proposals/0002-package-architecture.md) · [Issue #15](https://github.com/rynvaro/axiom/issues/15)

**状态：已采纳，授权实施。** 维护者已于 2026-12-01 在 [Issue #15](https://github.com/rynvaro/axiom/issues/15#issuecomment-7314903248) 中正式采纳 Alternative D，并授权按既定顺序实施。PR #16 合并的是中英文提案文档；真正的架构批准和实施授权由 Issue #15 中单独记录的维护者决策完成。

## 1. 背景与决策标准

Axiom 是面向生产环境的可嵌入执行内核，不是演示项目。限制的是功能范围，而不是机制的工程质量。**我们应该追求通过设计消除复杂度，而不是通过增加代码来管理原本可以避免的复杂度。**

#4 只有契约与辅助方法时，初始单 Package 布局是合理的：避免凭空猜测导入边界和公开私有辅助方法。随着 #5 出现具体 Store 实现，以及 Model、Tool 端口的独立可替换性，一个真实边界已经显现：供应商或存储适配器应能实现自己的端口，而不必依赖执行引擎或其他适配器。Go Package 约束可见性和导入方向，文件名前缀不能。这是重新审视布局的原因，而不是生产项目的标签或文件数量。当拆分没有可论证的设计收益时，保留内聚的单包仍是有效备选方案。

证据基线：main 为 `d9dc13386833ba6700dbcd6c9c570bc305322531`；#4 已合并。PR #14 的 `f0885b2b8248431944d452ec8bf2aeab70b86b61` 包含初始内存 Store 和拟议工程原则。#5 已获维护者认可的方向是 Session 聚合、RunRef 组合身份、独立 Session 锁、不可变快照以及删除未被使用的 Session revision。重设计实现尚未合并。#6–#9 属于后续实现。尚未发布稳定公共 API。

### 当前代码的实际依赖

| 现有声明 | 直接领域/契约依赖 |
| --- | --- |
| AgentDefinition、RunRequest | RunLimits、FailureHistoryPolicy、AgentDefinition |
| RunConfig | ToolDefinition、RunLimits、FailureHistoryPolicy |
| Message | MessageRole、ToolCall、ToolResult |
| ToolResult、Step | RunError |
| RunFailureNotice | RunStatus、RunError |
| SessionSnapshot | Message、RunFailureNotice |
| RunSnapshot | RunConfig、Step、Message、UsageSummary、RunStatus、RunPhase、RunError |
| RunResult | Message、UsageSummary、RunStatus、RunError |
| ModelRequest | Message、ToolDefinition、RunFailureNotice |
| ModelEvent | ModelEventKind、FinishReason、Usage |
| Event | EventType、Message、Usage、RunError、RunResult |
| Store | RunSnapshot、SessionSnapshot、RunCommit（包含 RunSnapshot） |
| Model、ModelStream | ModelRequest、ModelEvent |
| ToolRegistry、ToolExecutor | ToolDefinition、ToolCall |
| RunHandle | EventStream、RunResult |

这是单个 Go Package 内部的类型依赖图，而不是已经存在的导入图。若将 ToolDefinition/ToolCall/ToolResult 整组搬入行为型 tool 包，持久化的 Run 和 Message 类型便会依赖该包。如果 tool 包反过来导入 run/error 数据，就很可能出现循环。同样，在尚未明确共享 Transcript 和错误词汇归属时拆分 Session 与 Run，也会产生缺乏独立价值的依赖边。

现有 `clone.go` 拥有 ToolDefinition、RunConfig、Step、Message、ToolResult、RunFailureNotice、SessionSnapshot、RunSnapshot 的深拷贝辅助方法；`validate.go` 拥有其局部不变量和 UsageSummary.Add。#14 的 `store.go` 拥有独占、CAS、发布、前缀选择和锁。任何 Package 提案都必须解释这些机制的归属，而不只是搬运类型。

## 2. 备选方案

| 方案 | 优点 | 成本 / 暂不首选的原因 |
| --- | --- | --- |
| A. 公共契约与引擎均保留根包，适配器导入根包 | 单一导入；保留现有方法和测试；即时迁移成本最低。宿主组装所有适配器时可行。 | 适配器传递依赖引擎实现；根包不能反向导入适配器；私有辅助方法面临跨包边界问题；引擎内部与公共领域共用命名空间。若拆包无法证明公共 API 成本合理，仍是有效回退方案。 |
| B. 单一底层 contracts/types 包，根包引擎与适配器均依赖它 | 依赖图简单无环；#4 迁移容易；允许独立的私有引擎包。 | 仅凭“存放契约”定义的包所有权较弱。模型流协议、注册表操作和 Store 事务都会修改同一包，容易成为杂物包。 |
| C. 完全拆成 agent/session/run/message/model/tool/event | 在领域真正独立时命名清晰；API 局部化。 | 当前 RunConfig、Message、RunError、Usage 和快照构成内聚的共享词汇。每个名词单独拆包会产生过多依赖、别名或微型包，且存在循环风险。 |
| D. 共享执行领域值 + 聚焦的端口包 | 紧密关联的跨组件值集中；拆分 model/tool/store/event 行为；适配器只依赖相关端口及共享值；根包保留面向组装的 API。 | 增加导入路径、合理范围内的公共拷贝/历史辅助机制、#4 和 #5 迁移成本、更多需维护的公共 API。必须通过依赖图和使用示例证明这些成本合理。 |

**已采纳决策：Alternative D。** 维护者已于 2026-12-01 在 Issue #15 中正式批准该包架构。下文保留各方案的比较与取舍，作为决策依据；不再将 A/B/C/D 的选择视为尚未解决的问题。本决策基于实际依赖图与类型所有权，而不是为了追求模块化外观。如果后续实现证据表明当前边界会导致重复类型或仅服务于实现的公共辅助方法，应针对具体问题做最小幅度调整，并通过独立 Issue/PR 记录。

命名：如果执行词汇保持内聚，倾向 `domain`，而不是认为所有项目都必须存在领域层。`schema` 更偏数据表示，对生命周期语义不够明确；`contracts`、`types`、`api` 和 `common` 并非禁止，但名称本身不能建立所有权。优先选择与导出声明组合后可读的短名称。参见 [Go 包命名](https://go.dev/blog/package-names)和[模块布局](https://go.dev/doc/modules/layout)。确切命名与公共符号名称属于审查决策。

## 3. 拟议所有权与导入边界

保留一个 Go Module（`github.com/rynvaro/axiom`）。目录树是目标示意，不是创建空包的命令。不引入独立 Go Module、供应商 SDK 或推测性目录。

```text
axiom/                 # Kernel 构造、Start/GetRun、RunHandle
  domain/              # 执行身份、配置、Transcript、生命周期、Usage、错误
  store/               # Store 端口、提交信封、共享存储发布规则
    memory/            # 具体内存适配器（Issue #5）
  model/               # 模型端口与归一化流协议（Issue #6）
  tool/                # 注册表/执行器端口、注册与校验（Issue #7）
  event/               # 公共执行事件协议与流端口（Issue #8）
  internal/            # 仅在存在真实边界时放置私有代码
    execution/         # #9 的候选包，不是必须预建的包
  docs/
  examples/            # #10
```

| Package | 拥有 | 允许导入的项目包 | 禁止导入 |
| --- | --- | --- | --- |
| domain | 跨组件执行值、局部校验、值拷贝语义、类型化错误 | 无 | 根包、端口、实现 |
| store | Store 接口、Commit 信封、确定性发布规则 | domain | 根包、memory、model/tool/event 实现 |
| store/memory | Session entry/索引、锁、CAS 事务、不可变快照所有权 | store、domain | 根包、其他实现 |
| model | Model/Stream 端口；归一化请求、事件、结束语义和 #6 组装 | domain | 根包、store、tool 实现、供应商 SDK |
| tool | Registry/Executor 端口、#7 注册表和 Schema 校验、不变量错误哨兵 | domain | 根包、store、model 或供应商集成 |
| event | Event 和 Stream 契约、流错误哨兵；必要时 #8 私有缓冲实现 | domain | 根包、存储/模型/工具实现 |
| internal/execution（候选） | 有界循环、状态机、请求组装、Run 控制实现 | domain、store、model、tool、event | 根包、具体供应商或存储适配器 |
| axiom | 公共 Kernel API 与依赖组装、RunHandle 接口 | domain、store、model、tool、event、若创建则 internal/execution | 具体适配器 |
| 宿主/外部适配器 | 应用策略、依赖和具体集成 | 相关公共包 | internal 包 |

所有包均允许导入标准库。第三方依赖仍遵循已接受的工程决策；独立导入的适配器不自动意味着独立版本化的 Module。若未来适配器 SDK 导致 Module 依赖图膨胀，再评估独立 Module/仓库。不要承诺超出 Go 实际 Module/导入行为的依赖隔离。

```mermaid
graph TD
    Host[宿主应用] --> Root[axiom]
    Host --> Mem[store/memory]
    Host --> Ext[外部模型/工具适配器]
    Root --> Exec[internal/execution 若有必要]
    Root --> D[domain]
    Root --> S[store]
    Root --> M[model]
    Root --> T[tool]
    Root --> E[event]
    Exec --> D
    Exec --> S
    Exec --> M
    Exec --> T
    Exec --> E
    Mem --> S
    Mem --> D
    Ext --> M
    Ext --> T
    Ext --> D
    S --> D
    M --> D
    T --> D
    E --> D
```

箭头表示**导入/依赖**，而不是执行流。如果遵循上述边界，依赖图天然无环。不要使用别名或回调仅仅为了隐藏循环。如果独立的内部执行包只增加间接层而没有收益，根包可以先直接实现执行逻辑。如果委托 internal/execution，该内部包可以返回自己的具体 Handle，以结构化接口实现根包 RunHandle；不得导入根包。不要仅为跨包桥接而重复定义 RunHandle 接口。

`model` 和 `tool` 是有意设置的公共扩展点，即使当前仓库内只有 engine 导入它们。外部模型供应商和工具适配器应依赖这些窄契约及 `domain`，而不是导入根 Kernel 包并因此依赖面向组装的根 API。它们是普通 Go 接口包，不是插件加载器，也不承诺工具动态热加载。

### 共享规则与数据所有权

- domain 包含真实的共享执行词汇，包括 ToolDefinition/ToolCall/ToolResult 和 Usage，因为它们嵌入持久化 Run/Message 和模型输入。不得包含注册表、供应商流协议、存储锁、事件缓冲、编排策略或任意工具方法。domain 文件按职责组织。局部 Validate 方法保留在所属类型上；行为/协议校验保留在相应使用方。`JSONSchemaDraft202012` 与 `ToolDefinition` 一起保留在 domain，因为 `ToolDefinition.Validate` 会检查 `$schema` 方言；domain 不得导入 tool，而 tool 可以导入 domain 执行更严格的注册表/Schema 校验。
- 快照/配置/消息深拷贝行为属于值类型，而不是某一种存储实现。对外部实现确实需要的可变值类型，优先提供少量有文档的公共 Clone 方法（至少 RunSnapshot 和 SessionSnapshot；在对应边界评估 RunConfig、Message、ToolDefinition、Usage、RunResult）。嵌套辅助方法保持私有。不要复制拷贝逻辑，也不要公开所有私有函数。Clone 返回独立的可变数据；共享不可变内部数据属于实现细节。增加嵌套指针、Slice 和 Schema 字节的覆盖。
- store 拥有确定性的终态发布规则，包括 Retain 前缀完整性与同一 Run 的失败通知锚点，而不是内存特定的锁机制。内置及未来 Store 复用同一个实现。候选 API：`store.TerminalHistory(run domain.RunSnapshot) (messages []domain.Message, notice *domain.RunFailureNotice, err error)`。它对已校验终态快照执行纯计算，返回独立拥有的可发布数据，不修改输入，也不执行存储 I/O。Completed 发布已校验的完整 Transcript；Failed/Cancelled 的 isolate 不返回消息/通知；retain 返回合法前缀及通知。确切签名和校验边界需审查；不要引入第二套状态转换引擎，也不要仅为搬文件增加公共辅助方法。Store 实现仍负责原子提交与独占，而不是该辅助方法。
- Store 必须保护冻结配置和已记录用户输入不被跨提交修改，并保留原始执行证据。Session 是事务边界；只有 Run revision 用于 CAS。Session 索引锁仅用于查找/首次发布，独立 Session 锁用于准入/提交/Abort，已存储值不可变，不使用全局 Run 索引。内存适配器不是持久化存储；保留/淘汰、重启恢复和跨进程保障不在范围内。不要隐瞒这些运行限制。
- Kernel 拥有状态转换、调用及取消/错误优先级、组装后的 Transcript 校验和上下文组装。Store 对局部事务不变量的校验不能替代引擎职责。事件缓冲与供应商流归一化分离；不要合并两种不同的流协议。

## 4. 公共 API 与扩展示例（拟议）

优先使用小型根包门面，而不是重新导出每一个领域类型。所有跨包类型只有一个权威声明。在稳定发布之前，不仅为假设中的使用者增加兼容别名；应记录迁移。使用简短且与包名组合后仍有意义的名称。行为契约保持小而且可由模块外部实现。

目标签名示意（尚未实现或编译验证；最终构造函数/Options 形态属于 #9 的设计决策）：

```go
// axiom
func NewKernel(m model.Model, t tool.Registry, s store.Store) (*Kernel, error)
func (k *Kernel) Start(ctx context.Context, req domain.RunRequest) (RunHandle, error)
func (k *Kernel) GetRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error)

type RunHandle interface {
    Ref() domain.RunRef
    Events() event.Stream
    Wait(context.Context) (domain.RunResult, error)
    Cancel() bool
}

// domain
type RunRef struct {
    SessionID string
    RunID string
}

// store
type Store interface {
    BeginRun(context.Context, domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error)
    CommitRun(context.Context, Commit) (domain.RunSnapshot, error)
    LoadRun(context.Context, domain.RunRef) (domain.RunSnapshot, error)
    LoadSession(context.Context, string) (domain.SessionSnapshot, error)
    AbortRun(context.Context, domain.RunRef) error
}
type Commit struct {
    ExpectedRunRevision uint64
    Next domain.RunSnapshot
}

// model
type Model interface {
    Stream(context.Context, Request) (Stream, error)
}
type Stream interface {
    Next(context.Context) (Event, error)
    Close() error
}

// tool
type Registry interface {
    Resolve(string) (domain.ToolDefinition, Executor, bool)
}
type Executor interface {
    Execute(context.Context, domain.ToolCall) (string, error)
}

// event
type Stream interface {
    Next(context.Context) (Event, error)
    Close() error
}
```

完整 Run 身份是二元组（`SessionID`、`RunID`）；`SessionID` 标识 Store 内的聚合，`RunID` 只需在该 Session 内唯一。使用 `domain.RunRef` 表示权威的完整身份，并明确以下字段规则：

- `RunSnapshot.Ref` 和 `RunResult.Ref` 是必需的 `RunRef` 字段，替代分散的 `SessionID`/`RunID` 身份字段。`RunHandle.Ref()` 返回同一个完整引用。`Store.LoadRun`、`Store.AbortRun` 和 `Kernel.GetRun` 接收 `domain.RunRef`。
- `Event.Ref` 和 `RunFailureNotice.Ref` 是必需的 `RunRef` 字段。`RunFailureNotice.AfterMessageID` 必须指向 `Ref` 所标识的同一个 Run 中的消息，不能指向该 Session 中更早 Run 的消息。
- `model.Request.Ref` 是必需字段，标识当前 Run 及其所属 Session。其历史记录可以包含该 Session 中更早 Run 的消息。
- `RunError.Ref` 替代原有独立的 `RunID` 字段。一旦 Run 身份存在，就必须填充该字段；在 Run 分配之前产生的准入前错误可以使用零值。
- `Message` 有意保留现有的 `RunID` 字段，**不增加 `Ref`**。Message 是有作用域的值，而不是可独立寻址的资源：在 `SessionSnapshot.History` 中，`SessionSnapshot.ID` 加上每条消息的 `RunID` 可以确定其所属 Run；在 `model.Request.History` 中，`model.Request.Ref.SessionID` 加上每条消息的 `RunID` 也可以确定其所属 Run。在 `RunSnapshot.Transcript` 中，由外层 `RunSnapshot.Ref` 提供完整作用域，且每条消息的 `RunID` 必须等于 `Ref.RunID`。Message 作为 Event 的内容发出时，由 `Event.Ref` 提供完整身份。未来任何需要暴露脱离上下文的 Message 的 API，都必须同时携带明确的外层 `RunRef`，不能默认 `RunID` 全局唯一。
- `SessionSnapshot.ActiveRunID` 仍是由 `SessionSnapshot.ID` 限定作用域的 `RunID`。`Step` 由所属 Run 限定作用域；`ToolCall` 由其来源 Model Step 限定作用域。准入前错误可以没有完整 Ref。合成系统消息不得虚构持久化消息身份。

这样可以让独立消费的 Run 寻址值保持明确，同时避免在每条 Transcript 消息中重复存储 `SessionID`。每个作用域只保留一个身份来源；不要引入相互竞争的 ID、ID 编码/路由或全局 Run 分配。

宿主组装（示意；模型和注册表参数由应用提供，而不是内核里的具体供应商）：

```go
import (
    "context"

    "github.com/rynvaro/axiom"
    "github.com/rynvaro/axiom/domain"
    "github.com/rynvaro/axiom/model"
    "github.com/rynvaro/axiom/store/memory"
    "github.com/rynvaro/axiom/tool"
)

func build(m model.Model, tools tool.Registry) (*axiom.Kernel, error) {
    return axiom.NewKernel(m, tools, memory.New())
}

func start(ctx context.Context, k *axiom.Kernel, req domain.RunRequest) (axiom.RunHandle, error) {
    return k.Start(ctx, req)
}
```

自定义集成依靠 Go 结构化接口满足，而不是插件加载器。外部 Package 的编译期检查与代表性方法示例如下：

```go
// External adapter package; databaseStore, providerModel and providerStream
// are the application's own types. Their other methods are omitted here.
var _ store.Store = (*databaseStore)(nil)
var _ model.Model = (*providerModel)(nil)
var _ model.Stream = (*providerStream)(nil)
var _ tool.Executor = echo{}

func (s *databaseStore) LoadRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error) {
    return s.loadBySessionAndRun(ctx, ref.SessionID, ref.RunID)
}

func (m *providerModel) Stream(ctx context.Context, req model.Request) (model.Stream, error) {
    return m.openNormalizedStream(ctx, req)
}

type echo struct{}

func (echo) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
    if err := ctx.Err(); err != nil {
        return "", err
    }
    return call.Arguments, nil
}
```

这些代码片段用于说明签名，不是完整适配器或生产工具。外部 Store 实现上述五个方法并遵循原子性、拷贝语义和所有权检查；外部模型生成归一化事件，遵循完整调用、取消和 Close 语义；工具注册表提供声明的定义/执行器并校验 Schema。外部适配器不导入 `internal`，也不需要具体供应商实现。在 #10 之前不宣称示例可执行。

## 5. 迁移清单与顺序

下表映射 #4 的所有现有导出声明族；除明确列出的变更外，成员、常量与方法随所属类型迁移。实施前审查者应对照实际分支验证。

| 当前根包符号 | 拟议归属/名称 |
| --- | --- |
| AgentDefinition、RunRequest、RunLimits、RunConfig、FailureHistoryPolicy 及其常量 | domain，名称不变 |
| RunStatus、RunPhase、StepKind、StepStatus、MessageRole 及全部相关常量/方法 | domain，名称不变 |
| Step、ToolDefinition、ToolCall、ToolResult、Usage、TokenTally、UsageSummary、SessionSnapshot | domain，名称不变；删除 SessionSnapshot.Revision；SessionSnapshot.ActiveRunID 仍由 SessionSnapshot.ID 限定作用域 |
| Message | domain；保留 `RunID`，不增加 `Ref`，通过外层 Session 作用域解析；具体作用域规则见 §4 |
| RunSnapshot、RunResult、RunFailureNotice | domain；使用必需的 `Ref RunRef`；RunSnapshot 将分散的 SessionID/RunID 字段替换为 Ref，RunFailureNotice.AfterMessageID 由其 Ref 限定作用域 |
| ErrorCode、全部 Error* 错误码、RunError、Error/Clone/Valid 方法 | domain；RunError 将 `RunID` 替换为 `Ref RunRef`，仅准入前错误可以使用零值 |
| JSONSchemaDraft202012 | domain，与 ToolDefinition 放在一起；`ToolDefinition.Validate` 会检查 `$schema` 方言，因此将该常量移入 tool 会造成 domain↔tool 导入循环 |
| RunCommit、Store | store.Commit、store.Store |
| ModelRequest、ModelEvent、ModelEventKind、FinishReason、Model、ModelStream | model.Request（包含必需的 `Ref domain.RunRef`）、model.Event、model.EventKind、model.FinishReason、model.Model、model.Stream；对应常量和方法迁入该包 |
| ToolRegistry、ToolExecutor、ErrToolInvariant | tool.Registry、tool.Executor、tool.ErrToolInvariant |
| Event、EventType、EventStream、ErrEventOverflow、ErrEventStreamClosed | event.Event（包含必需的 `Ref domain.RunRef`）、event.Type、event.Stream、event.ErrEventOverflow、event.ErrEventStreamClosed；事件常量及方法迁入该包 |
| RunHandle | axiom.RunHandle，Ref 替换 ID |
| NewMemoryStore（#14，未合并） | memory.New() store.Store |
| Validate、Valid、IsTerminal、IsSuccessful、UsageSummary.Add | 保留在权威所属类型上；保持行为 |
| 私有 clone/validation/publication 辅助方法 | 按职责归属 domain 值方法/私有辅助方法、端口拥有的校验或共享 store 发布机制；不一概公开 |

已批准的迁移顺序（维护者决策记录于 Issue #15）：
1. 在 ADR 中记录选定架构与确切命名/身份签名，并协调更新中英文规范、架构图、AGENTS 和贡献指南。保持旧已接受提案的历史准确性并明确链接取代它的新决策。不要将计划功能标为已实现。变更前协调 #14。
2. 若迁移契约，从 main 创建聚焦的契约迁移 PR，在 #14 依赖新导入路径之前合并。与 #5 协调 RunRef 和 Session revision 调整，明确由单个 PR 拥有这些契约变更，避免两套冲突实现。该前置 PR 不扩展适配器或引擎。更新 Package GoDoc、契约测试、导入、README 和示例。每个已合并步骤都应通过测试。
3. 按约定的契约布局 Rebase/更新 #14。在选定 Package 中实现 MemoryStore；执行已要求的正确性回归、Session 独立锁测试、Race 测试及 Benchmark。保留已有工程原则变更，协调重叠文档。审查后再合并。
4. #6 使用 model 请求/流契约及 domain 值；#7 使用 tool 端口/domain 类型和既有 Schema 子集；#8 使用 event 契约和 domain RunRef；#9 从根包组装所有端口，仅在真实边界支持时使用私有执行包。#10 从宿主视角验证公共导入。不要并行启动不兼容的契约搬迁。

除非真实兼容性使用方证明必要，否则不提供永久根包别名。当前预发布项目可以进行有文档记录的破坏性契约变更；后续稳定 API 需要明确兼容策略。使用 `go list -deps ./...`、Package 构建、外部包编译检查、要求的 gofmt/vet/test/race/build 及现有 #5 Benchmark 验证导入图。本文档提案不宣称已执行源码检查。

## 6. 非目标与审查决策

本设计 PR 不进行迁移，不引入新 Module、供应商适配器、Redis/SQLite 后端、记忆压缩、分布式恢复、多 Agent 调度或新依赖。不保证已达到生产可用状态。不仅为目录树整齐而引入推测性接口。除非明确接受的契约调整改变既有语义，否则保留失败历史、取消、事件顺序、工具校验和执行边界等现有运行语义。

审查问题：
- D1：共享执行领域是否足够内聚、值得独立公共包，还是 A/B 实际所有权更简单？`domain` 命名是否合适？
- D2：store/model/tool/event 聚焦端口是否形成了有意义的扩展边界？特别是即使 engine 目前是 model/tool 在仓库内唯一的导入方，现在是否仍有理由将它们拆成独立公共包？根包门面是否精简易用？
- D3：拟议依赖图是否适用于真实导入、拷贝/校验/历史规则与外部适配器实现？必要时提出更小而内聚的辅助 API。
- D4：RunRef 字段迁移与删除 Session revision 是否完整，是否没有重复身份或歧义？实施前确认确切命名与 API 签名。
- D5：哪一个聚焦 PR 先合并共享契约，#14 如何 Rebase 且不丢失已确认的正确性要求？哪些变更确实推迟到 #6–#9？

开发者应以已采纳的架构为实施基线，但目录树仍是目标结构，不意味着必须创建没有实际职责的推测性包。维护者决策及实施授权已记录在 Issue #15；PR #16 合并的是中英文提案文档，本身并未单独授权源码迁移。本提案现作为后续实施的正式包架构基线。只有当具体代码或集成证据暴露问题时，才通过独立 Issue/PR 讨论有针对性的边界调整。
