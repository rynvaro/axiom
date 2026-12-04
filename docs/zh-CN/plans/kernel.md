# Kernel 专项开发规划

[English](../../plans/kernel.md) · [愿景](../vision.md) · [路线图](../roadmap.md) · [执行规范](../spec.md)

**状态：** 持续更新的讨论规划，提交审查。本文件不是新的行为规范、发布范围或实施授权。

## 1. 当前重点与基线

聚焦可靠、可独立嵌入的单 Run Kernel。只开发验证其契约所必需的具体适配器和示例。最终项目/模块组织方式、完整 Runtime 组装、记忆产品和编排留待各自的规划阶段。

当前基线：main 分支 `a7facc74a791515613424c0d2a7d0fd788606fb7`（PR #55 已合并）。A0（#26/#27、#28/#29）、A1（#30/#38、#36/#37、#39/#40）、Chat（#31/#42）与 Streaming（#32/#43）已完成。终态发布顺序（#44/#45）、公开工具错误（#47/#50/#53，提案 0004）、可选空闲 Session 删除（#48/#52/#54，提案 0005）和保留失败通知的适配支持（#46/#55）均已合并。下文的历史证据保留为历史记录。[跟踪 Issue #1](https://github.com/rynvaro/axiom/issues/1) 中 v0.0.1 范围内的实现任务全部完成；发布验收与正式发布仍是独立事项。下表反映已审查代码，不代表重新执行了合并后 Main 的完整测试套件。

| 领域 | 已实现 | 当前限制 |
| --- | --- | --- |
| 执行 | AgentDefinition、冻结的 RunConfig、有界模型/工具循环、合法状态转换及 Step 记录 | 无暂停、恢复、Checkpoint 恢复或自动重试。 |
| Session 与上下文 | Session 隔离、有序已提交历史、请求组装、失败历史策略 | 仅进程内 Store；无上下文转换契约、历史裁剪或摘要。 |
| 模型 | 统一 Model/Stream 接口、文本/工具参数增量、显式工具调用 Ordinal、结束原因、Usage、OpenAI-compatible 流式适配器 | 单 choice 文本/函数工具范围；支持带标签的 JSON 失败通知（编码后注释上限 64 KiB；不可表示的请求被拒绝）；DeepSeek 已冒烟验证，其他供应商未实测。 |
| 工具 | 注册表、严格 Schema 校验、关联工具结果、串行执行、显式 `tool.PublicError` | 无通用幂等、结果确认或工具并行。 |
| 状态 | Store 接口、内存适配器、原子 Session 占用及修订号校验提交、可选 `store.SessionDeleter` | 无持久化后端、跨进程执行所有权或恢复。 |
| 事件与控制 | Start、Events、Wait、Cancel、GetRun、有序有界实时流、截止时间和步数限制 | 单实时消费者；无持久事件回放；Usage 统计并非 Token 预算强制执行。 |
| 验证 | 离线 Calculator、Chat 与 Streaming、确定性 Kernel/适配器/示例测试、已报告的 DeepSeek 冒烟验证 | 合并后 Main 联合验证及独立应用集成仍待完成。 |

当前契约和[已接受的包设计](../proposals/0002-package-architecture.md)继续有效。不能仅因下文列出未来候选项就修改它们。

## 2. 优先级与依赖顺序

优先级表示当前判断，不承诺版本或日期。如果现有契约足够，候选项可以推迟或取消。一次处理一个边界明确的 Issue。

| 优先级 | 工作方向 | 边界 | 下一步决策/验证 |
| --- | --- | --- | --- |
| P0 / 1 | 私有执行引擎迁移 | 根包公共 API + internal/execution | 已完成：#26/#27 已合并；#28/#29 已重组测试。 |
| P0 / 2 | 真实模型适配器 | Kernel 外；必要的配套验证 | 已完成：#30/#38 已合并；已集成协议错误和 Ordinal 依赖 #36/#39。 |
| P0 / 3 | 真实执行验证 | Kernel 外的示例/消费者 | 已完成：#31/#42 Chat 与 #32/#43 Streaming；仍需独立应用验证。 |
| P0 / 4 | 上下文处理契约 | Kernel 机制，外部策略 | 判断现有 Model 包装是否足够；仅为无法满足的需求设计最小扩展。 |
| P0 / 5 | 持久化状态与恢复设计 | Kernel + Store 契约；后端在 Kernel 外 | 在选择实现步骤前，一起定义持久化、安全恢复点、所有权、中断与不确定副作用。 |
| P1 / 6 | 持久化 Store 实现 | Kernel 外的具体后端 | 相关契约确定后，用最小本地后端（如 SQLite）验证原子性与持久化状态。 |
| P1 / 7 | 安全执行恢复 | Kernel 原语 + 外部恢复协调 | Checkpoint/Resume、所有权与结果确认，明确恢复限制。 |
| P1 / 8 | 执行控制 | Kernel 原语，外部策略 | Pause/Resume 与审批边界；Attempt/Retry 语义和预算。与恢复设计协调。 |
| P2 / 候选 | 高级执行能力 | 仅有依据时进入 Kernel | Token 预算、工具并行、事件回放、观测扩展、结构化输入/输出。 |

真实模型验证暴露缺口后，Context 与持久化执行设计可独立讨论。持久化 Store、Checkpoint、所有权和 Resume 是相互关联的决策，而非彼此无关的功能清单。不将不完整的恢复机制作为持久化执行保证发布。

## 3. 阶段 A：真实接入与上下文

### A0. 提取私有执行引擎（首个任务，P0）

**维护者已选定方向：** 现在采用私有执行引擎布局，先于真实模型接入及新的执行机制。这启用[提案 0002](../proposals/0002-package-architecture.md) 已考虑的可选 `internal/execution` 边界；已接受的共享领域模型与聚焦接口包架构保持不变。

**实施记录：** [Issue #26](https://github.com/rynvaro/axiom/issues/26)、[PR #27](https://github.com/rynvaro/axiom/pull/27)，代码修订 `01ff60c`。单 Run 实现已从根包提取，使未来 Context、Checkpoint、Resume 和执行控制演进时不会使公共入口不断膨胀。本次重构保持行为不变，不引入 Runtime 门面或重新设计执行循环。

实际职责布局（除共享判断机制的测试外，省略测试文件）：

```text
axiom/
├── axiom.go
├── kernel.go              # Kernel 公共 API
├── run_handle.go          # 唯一公共 RunHandle
├── internal/
│   ├── execution/
│   │   ├── admission.go      # 准入与启动
│   │   ├── run.go            # 执行循环
│   │   ├── run_state.go      # 状态与提交机制
│   │   ├── run_handle.go     # 具体 Handle 实现
│   │   ├── run_model.go      # 模型交互与请求组装
│   │   ├── run_tool.go       # 工具执行
│   │   ├── run_events.go     # 事件生成
│   │   └── run_terminal.go   # 终态与异常结果
│   └── nilcheck/          # 共享 typed-nil 判断
│       ├── nilcheck.go
│       └── nilcheck_test.go
├── domain/
├── model/
├── tool/
├── event/
├── store/
└── examples/
```

两份 `run_handle.go` 有意采用相同的职责命名，但属于不同 Go Package：根包文件声明唯一的公共 `RunHandle` 接口，内部文件包含具体 Handle 实现。根包通过精简的内部入口取得具体 Handle，并以 `RunHandle` 接口返回；实现不导入根包接口。目录树展示实现职责。A0 把公共行为测试保留在根包 `package axiom_test`，未拆分测试辅助代码。后续 Issue #28 将该测试套件移至 `tests/integration/kernel/`（`package kernel_test`），并按 Model/Tool/Store/辅助函数职责拆分共享辅助代码；根包仅保留 `axiom_test.go` 导入冒烟测试。`start_error_mapping_test.go` 覆盖迁移后的宿主错误映射边界；Calculator 行为保持不变（其脚本工具调用事件随后在 #40 中迁移为 Ordinal）。

根包校验注入依赖，每个 Kernel 构造一次 `execution.Engine`。`Engine.Start` 拥有内聚的准入及启动流程，并返回具体 Handle；根包负责 Start 与 GetRun 面向宿主的错误映射。引擎持有依赖而非共享 Run 状态。仅依赖标准库的 `internal/nilcheck` 叶子包统一构造函数、准入时 Executor、Model Stream 及工具注册的 typed-nil 判断；各调用方保留自己的校验与错误语义。

范围与约束：
- 根包 `axiom` 保留 `Kernel`、`NewKernel`、`Start`、`GetRun` 与唯一的公共 `RunHandle` 接口。保持现有签名、导入路径、返回错误和行为契约。消费者不应需要导入 `internal/execution`。
- 将内聚的执行状态、模型/工具循环、请求组装、事件生成、提交/终止处理和具体 RunHandle 实现移入私有引擎。统一审视 Run 接纳、预准备工具绑定、Session 占用及依赖所有权；不要机械移动文件或仅为跨包协作暴露可变内部状态。
- 强制无环依赖：根包 → internal/execution → domain 与聚焦接口包；根包也可直接依赖接口包。根包、执行引擎与工具注册可导入仅依赖标准库的 `internal/nilcheck` 叶子包。私有引擎不得导入根包、具体适配器或未来上层模块。其具体 Handle 可以通过 Go 结构化接口满足根包接口；不重复定义公共契约，也不通过别名掩盖循环依赖。
- 保留针对公共 API 的外部包行为测试作为权威验证；A0 将其保留在根包 `package axiom_test`，后续 #28 将其移至 `tests/integration/kernel/`（`package kernel_test`），共享测试辅助代码已按 Model/Tool/Store/辅助函数职责拆分。只有确实需要验证私有不变量时才移动或新增内部测试。不引入公共测试 API，不删减覆盖。
- 不将供应商适配器、新生命周期状态、恢复实现、新依赖或无关清理混入迁移。不拆分 Module，不仅为外观整齐迁移包。

验收与文档：
- 实施前在专项 Issue/PR 中审查精确的迁移边界与依赖图，以现有提案 0002 决策为依据。如果详细设计需要新的公共契约或超出该提案的实质边界变更，先审查专项 Proposal。
- 使用 `go list -deps ./...` 验证导入图，在实际修订上使用受支持的 Go 版本执行规定的 gofmt/vet/build/test/race 检查。保留现有行为覆盖和回归用例，尤其是接纳原子性、状态转换、限制、工具关联、失败历史发布、取消、事件顺序/溢出及终态提交失败。正常运行现有 Calculator 示例，并在依赖缓存就绪后离线运行；报告实际结果与限制。
- 检查两份根 README，尤其是 **Quick Start（快速开始）**、核心 API、Usage/架构图以及开发/目录布局。兼容时保持 Quick Start 的公共集成流程与 import 不变；仅在重构实际影响时同步修改代码片段、说明或图。核对关联示例源码与运行说明，并同步更新涉及实现归属的中英文架构、执行规范和包文档。不能仅因实现文件移动就宣称公共 API 变化。
- 验证证据：PR #27 报告 `01ff60c` 在 Go 1.26.11 与 1.27.4 上通过 gofmt/vet/test/race/build（209 个顶层测试，含子测试共 391 个，零失败），正常及依赖缓存就绪后的 Calculator 离线运行通过。本次文档更新未独立重新执行这些检查。逻辑架构图、公共 API 示例及行为契约保持不变；仅同步实际包归属与规划、工程记录所影响的文档。
- 完成标准是经审查、已合并、可独立使用的 Kernel，保持原有可观察执行语义，并具备清晰的私有执行引擎边界。迁移后推进 A1 和 A2；不意味着发布版本或授权其他未来功能。

### A1. OpenAI-compatible Model Adapter（依赖 A0）

Kernel 已拥有 `model.Model`、`model.Stream` 和统一的请求/事件。供应商特定逻辑留在根包执行引擎外。优先实现一套兼容协议，而不是为每个模型名称开发适配器。验证实际兼容性，不能假设所有兼容供应商的行为完全一致。

**状态：已完成。** [Issue #30](https://github.com/rynvaro/axiom/issues/30) 与 [PR #38](https://github.com/rynvaro/axiom/pull/38) 已合并至 `ee13232`。适配器位于根 Go Module 的 `adapters/openai/`，使用固定版本的官方 OpenAI Go SDK Chat Completions 请求 API 和公共 SSE 解码器。Kernel 与接口包不导入适配器或 SDK。已接受的模型协议错误信号（Proposal 0003，#36/#37）及供应商中立的工具调用 Ordinal（#39/#40）均已实现；无需在适配器内重排缓冲。

已实现的协议范围：宿主显式提供 BaseURL/APIKey 与冻结的 Run ModelRef、单 choice 文本/函数工具、有序历史与关联结果、增量/交错片段、严格的结束原因加 `[DONE]`、真实/未知 Usage、Context 取消、响应限额、安全错误与无自动重试。初始实现会在 I/O 前拒绝已发布的 FailureNotices。#46/#55 现将其作为带标签的 JSON 运行时数据附加到派生请求的当前用户消息，保持原始历史不变。不可表示的通知（包括锚点缺失及注释超过 64 KiB）在 I/O 前拒绝；编码不提供提示注入防护保证。后续 Isolate Run 仍收到此前保留的通知。具体配置、限制及支持范围参见[适配器 README](../../../adapters/openai/README.zh-CN.md)。

验证记录：PR #38 报告在 Go 1.26.11 与 1.27.4 上通过本地 gofmt/vet/test/race/build（275 个顶层测试，含子测试共 552 个）、正常及依赖缓存就绪后的 Calculator 离线运行，以及确定性的本地适配器/Kernel fixture。报告的 2026-12-04 DeepSeek 冒烟验证覆盖文本流式输出和 Calculator 工具往返；此前有一次模型调用失败，原因未确认。OpenAI 官方接口未实测。PR 还披露一次未捕获输出的短暂测试失败计数、之后干净的重复验证，以及未执行全新检出验证。本次规划更新未独立重新运行测试或真实调用。这些历史结果不代表后续修订或所有兼容供应商已得到验证。

### A2. 真实多轮流式消费者

**状态：已完成。** [Chat #31/#42](https://github.com/rynvaro/axiom/pull/42) 提供同一 Session 的顺序多轮 Run、自动历史与工具调用。[Streaming #32/#43](https://github.com/rynvaro/axiom/pull/43) 提供增量实时 Events 与权威 Wait；带门控的本地端点验证完成前的输出。二者复用公共 API，不重复实现执行循环。其 PR 报告本地验证与 DeepSeek 冒烟测试；OpenAI 官方接口仍未实测。

**真实集成驱动的后续工作（已合并）：** #44/#45 统一活跃终态发布与 Cancel 接受边界；#50/#53 增加有界、显式授权的 `tool.PublicError`，保留默认脱敏；#52/#54 增加可选空闲 Session 删除，生命周期身份归宿主管理，不修改必选 Store 接口；#46/#55 完成失败通知渲染。实现 PR 报告 Go 1.26.11 与 1.27.4 的本地检查通过。#55 披露此前一次未能复现且原因未知的截止时间测试失败；评审修复后的重复验证报告通过。此基线尚未记录合并后 Main 的联合验证。发布门槛见跟踪 Issue #1。

如果能揭示真实消费者需求，可以随后提供最小 HTTP/SSE 示例；它不属于 Kernel。一条 KubeCause 只读诊断路径是有价值的补充验证消费者，不要求迁移整个应用，也不必等待所有后续能力实现。

### A3. 上下文处理与扩展契约

当前 `buildRequest` 组装系统指令、已发布的 Session 历史和当前执行记录。窗口裁剪、摘要与记忆检索可能需要上下文选择/转换机制。在增加 Kernel Hook 前，先研究 Model 包装或其他现有接口能否正确解决实际用例。

设计问题：
- Processor 应在哪个边界运行？输入/输出所有权、错误、取消、执行/Token 预算由谁负责？
- 如何将原始已提交历史与派生的模型上下文区分开？
- 如何保留工具调用/结果批次完整性、指令权限、Session 隔离和失败通知？
- 外部上下文提供者如何供应数据，而不静默修改 Run 冻结配置、授权或持久化执行记录？
- 未配置 Processor 时，如何用确定性的默认行为保持现有语义？

验收方向（#33）：优先评估现有 Model 包装；若已满足需求，记录无需新增 Kernel 契约的决定，否则提出最小缺失契约。采用一种代表性策略（如有界历史选择）。为 OpenAI 适配器派生上下文时，保留每条保留失败通知对应的 RunID/MessageID 锚点，否则拒绝不可表示的派生请求。通知大小限制不是通用上下文预算策略。摘要算法、Embedding、RAG 和长期记忆后端留在 Kernel 外；此处不授权实现完整记忆子系统。

### A4. 示例与集成验证

可运行示例留在 Kernel 外。下表是明确的示例待办清单，不承诺立即创建所有目录。

| 示例 | 状态/优先级 | 用途与验收方向 |
| --- | --- | --- |
| [`examples/calculator/`](../../../examples/calculator/) | 已实现 | 使用公共 API 与真实工具执行的离线、确定性模型 → 工具 → 模型 Run。保留为无需供应商凭据的回归示例。 |
| [`examples/chat/`](../../../examples/chat/) | 已实现（[#31](https://github.com/rynvaro/axiom/issues/31)） | 真实模型、同一 Session 中的多次 Run、自动组装已提交历史和工具调用。展示 Start、Wait、错误处理与取消，不再实现另一套 Agent Loop。 |
| [`examples/streaming/`](../../../examples/streaming/) | 已实现（[#32](https://github.com/rynvaro/axiom/issues/32)） | 聚焦真实模型的单 Run 示例，展示通过 Events 获取文本增量、模型/工具生命周期事件、临时文本与最终文本的区别，以及独立且权威的 Wait 结果。 |
| `examples/http-sse/` | 候选 / P1 | 最小宿主侧 HTTP/SSE 桥接，展示事件转发、断开/取消策略及最终结果处理。Kernel 不引入 HTTP 服务依赖。 |

```text
examples/
├── calculator/    # 已实现：离线工具执行
├── chat/          # 已实现：真实模型和多轮 Session
├── streaming/     # 已实现：实时文本和执行事件
└── http-sse/      # P1 候选：HTTP/SSE 集成
```

Chat 和 Streaming 验证 A2 的真实消费者目标；其 A1 依赖已经满足。示例宿主显式读取 `OPENAI_BASE_URL`、`OPENAI_API_KEY` 和 `OPENAI_MODEL`，向适配器与 Kernel 提供配置/ModelRef；适配器不读取 SDK 的环境变量默认值。Chat 使用顺序交互输入、明确的活跃 Run 取消/退出处理及默认 Isolate 失败历史策略。Streaming 区分 Run、事件观察与等待 Context；通过带门控的本地 HTTP SSE fixture 证明示例经真实适配器在完成前增量输出。停止观察不会自动取消 Run。每个示例聚焦不同使用方式；复用适配器，避免重复实现协议或执行逻辑。HTTP/SSE 候选项在基础流式示例之后、有消费者需求时推进。每个新示例应包含英文运行说明、配置与限制（示例文档仅用英文，依据维护者 2026-12-04 的决定）、适用的确定性验证，以及使用用户自行提供凭据（绝不提交凭据）的可选真实 API 验证。实际执行证据与规划行为分开记录；常规测试套件不要求真实凭据。

## 4. 阶段 B：持久化执行与控制

### B1. 持久化状态、Checkpoint 和所有权契约

现有 Store 事务与 Run 修订号是基础，不代表崩溃恢复。确定持久化后端如何记录完整状态、原子发布终态历史，以及如何管理跨进程故障时的执行所有权。决定可恢复边界、配置/工具绑定重建、时间与 Usage 预算、必要的所有权代次或 Fencing，并区分已提交、中断与结果不确定的操作。

在实现后端之前先设计行为。最小 SQLite 后端是验证原子性、重新打开数据库及失败路径的候选项；数据库依赖不进入 Kernel。仅将已完成历史持久化不能称为可恢复执行。

### B2. Resume、结果确认和恢复协调

恢复后的 Run 应仅在经过校验的可恢复状态及独占执行所有权下继续执行。外部工具产生副作用后、结果提交前发生崩溃，会造成结果不确定。定义 Kernel 如何暴露或处理这种不确定性、外部工具如何提供稳定操作标识或结果确认依据，以及何时必须停止而不能重放。不能假设外部副作用恰好一次或自动重试安全。

Kernel 拥有合法转换和 Resume 语义；可复用的外部协调器可以发现中断 Run、安排所有权并调用恢复 API。业务补偿仍由工具/应用负责。本规划不确定具体方法签名、租约存储或自动重放规则。

验收方向：关键提交与调用边界的确定性故障注入、重启/重新打开测试、拒绝过期写入者、保留历史与限制，以及显式处理未确认的外部副作用。在实现恢复前，先在具体 Proposal 中确定这些验收用例。

### B3. Pause/Resume 与有界重试

讨论在安全执行边界暂停，尤其是在执行有副作用的工具之前等待人工审批。外部策略决定审批，Kernel 保留执行状态并强制合法控制转换。一起确定 Session 占用、所有权、取消、截止时间语义及等待中 Run 的恢复。进程故障时丢失状态的阻塞回调并非持久化暂停。

重试设计必须区分模型与工具故障、尝试次数及计量、限制、取消和可能已经执行的副作用。不能仅因响应丢失就重试非幂等工具。可行时保持重试策略可替换，由 Kernel 强制执行不变量。与 B1/B2 统一设计，避免发明相互重叠的状态机。

## 5. 推迟的候选项与明确排除项

有明确需求后再评估 Token 预算强制执行（当前只有 Usage）、工具并行、事件回放/重新连接、观测扩展和结构化输入/输出。它们不是真实模型使用的前置条件。特别是实时 Event Stream 和持久事件回放具有不同的保证。

不在 Kernel 内实现 Manager、Planner、DAG、Scheduler、Worker Pool、多 Agent 协调、完整长期记忆、RAG、MCP Client、HTTP/SSE 服务或必经的 Runtime 门面。这些可以是独立扩展或未来模块；打包方式暂缓决定。如果真实用例暴露不可缺少的执行原语，则单独审查该原语。

## 6. 讨论与决策记录

| 主题 | 当前共识方向 | 仍待确定 |
| --- | --- | --- |
| 整体方向 | 以内核为基础的可组合 Runtime；Kernel 可独立使用。 | 最终 Go Module/仓库组织、可选门面。 |
| 近期范围 | 完善 Kernel 机制，使用必要的适配器/示例验证。 | 各新功能与版本的详细范围。 |
| 执行引擎布局 | PR #27 的 A0 实现：私有 `internal/execution`、根包公共 API、共享 `internal/nilcheck`；错误映射留在根包。 | A0 无未决问题；已审查合并。 |
| 模型适配器 | A1 #30/#38 已完成：根 Module 内的 OpenAI-compatible Chat Completions；供应商特定实现在 Kernel 外。 | 更多供应商验证与基于证据的上下文选择；#55 已支持失败通知。 |
| 记忆/上下文 | Kernel 拥有历史与必要通用扩展机制；策略外置。 | 现有包装是否足够、精确的安全处理契约。 |
| 恢复 | 正确 Resume/所有权/状态转换需要 Kernel/Store 原语；协调外置。 | 恢复契约、后端语义、不确定副作用。 |
| 编排 | 在单 Run Kernel 外。 | 后续独立规划。 |

**下次讨论：** 用独立消费者（尤其是 Loreframe 或 KubeCause）验证合并后的基线；根据证据评估 #33 上下文处理，再决定是否新增 Kernel 接口。持久化状态设计仍是独立工作方向。这是工作优先级，不是实施或发布授权。

## 7. 维护流程

开启新规划 Session 时，先阅读[愿景](../vision.md)、本规划、相关现行契约和 GitHub 最新状态。每次讨论一个工作方向，在此记录达成的共识和未决问题；只有阶段级方向变化时才更新总体路线图。

公共 API、状态/事务或架构变更使用经审查的 Proposal。在需求、边界、依赖与验收标准明确时建立范围清晰的 Issue。变更通过 PR 审查，中英文保持同步。保留证据、记录验证限制，将已完成版本的发布门槛与未来规划分开。本规划本身不授权实现或发布。
