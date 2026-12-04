# OpenAI 适配器

将 OpenAI 兼容的 Chat Completions API 适配到 Axiom 模型接口
（`model.Model` / `model.Stream`）的适配器。它是内核的第一个
真实模型集成。内核保持提供方中立：内核不导入本包，也不导入
OpenAI SDK。

适配器仅通过官方 SDK（`github.com/openai/openai-go/v3`，版本钉
在 `go.mod` 中）的公开请求入口（`Client.Post`，以原始
`*http.Response` 为目标）和公开 SSE 解码器
（`packages/ssestream.NewDecoder`）使用 SDK。SDK 的类型化流会
隐藏终结标记，因此适配器直接读取解码器，让标记保持可见。

## 配置

```go
import (
    "net/http"

    openai "github.com/rynvaro/axiom/adapters/openai"
)

model, err := openai.New(openai.Config{
    BaseURL:      "https://api.openai.com/v1", // 为空时使用默认值
    APIKey:       "sk-...",                    // 为空时不发送 Authorization 头
    HTTPClient:   &http.Client{},              // 为 nil 时使用 SDK 默认值
    DisableUsage: false,                      // 为 true 时不请求流式 Usage
})
```

- **BaseURL。**Chat Completions 端点的基础 URL。路径前缀会保
  留：`https://example.invalid/v1` 会访问
  `https://example.invalid/v1/chat/completions`。为空时使用
  `https://api.openai.com/v1`。该值必须是带 host 的 `http` 或
  `https` URL；带 user info、query 或 fragment 的 URL 有歧义，
  会被拒绝。`New` 会拒绝其他值，且校验错误绝不回显 URL。
- **APIKey。**作为 `Authorization` 头发送的 bearer token。为
  空时不发送该头，适用于无需认证的本地端点。密钥绝不记日志。
- **HTTPClient。**提供方请求的传输层。必须可并发使用，并遵
  守请求上下文的取消。测试通过它注入确定性的本地传输。
- **DisableUsage。**默认适配器请求流式 Usage
  （`stream_options.include_usage`），并在完成事件上报告提供
  方返回的数字；提供方未报告时为 `nil`。仅当提供方拒绝该选项
  时才禁用。未知的 Usage 会保留，绝不伪造成零。

返回的 `Model` 可复用、可并发使用。每次 `Stream` 调用拥有自
己独立的协议与生命周期状态。适配器不启动后台 goroutine，不做
自动重试、回退或重放：SDK 的重试已显式关闭
（`WithMaxRetries(0)`），提供方失败只报告一次。

客户端完全按约定的配置构建：SDK 的环境默认值
（`OPENAI_API_KEY`、`OPENAI_ADMIN_KEY`、`OPENAI_ORG_ID`、
`OPENAI_PROJECT_ID`、`OPENAI_WEBHOOK_SECRET`、
`OPENAI_BASE_URL`、`OPENAI_CUSTOM_HEADERS`）永远不会被读取，
因此配置之外的任何东西都不会给请求贡献认证或请求头。SDK 没
有公开的环境默认值退出开关，因此适配器从不调用 SDK 的
`NewClient`。

## 支持的协议

- **API：**Chat Completions（`POST chat/completions`，
  `stream: true`）。不使用 Responses API。
- **范围：**单选文本与函数工具。请求从不设置 `n`，提供方只
  返回一个 choice；一个 chunk 中有多个 choice，或 choice 的
  index 不是 0，都是协议错误。
- **消息：**按顺序保留 system、user、assistant 与 tool 消息。
  assistant 文本与工具调用一起传递；工具结果保持调用关联。
  失败的工具结果在其 tool 消息中渲染为明确失败的内容
  （`Tool call failed: <code>: <message>`），绝不伪造成成功。
- **失败通知：**保留的失败通知以带标注、经 JSON 转义的附注
  形式，附在当前用户消息（当前 Run 的第一条 user 消息）之后，
  中间空一行：固定标注行、一个单行紧凑 JSON 数组（每条通知一
  条记录，按发布顺序，字段为 `session_id`、`run_id`、
  `status`、`code`、`message`、`after_message_id`、
  `incomplete_tool_batch`），以及当某条通知报告不完整工具批次
  时的一行固定警告。原始话语逐字保留，不产生新消息。通知在编
  码前先校验（有效 UTF-8、完整且属于同一会话的先前 RunRef、
  `failed`/`cancelled` 状态、可识别的错误码、失败身份一致、
  锚点能在请求历史中解析）；任何无法表示的情况都会在任何提供
  方请求前以 `ErrFailureNotices` 拒绝。编码后的附注限定为
  64 KiB。user 角色本身可以包含指令，因此标注与编码只是表述层
  面的区分，不是安全保证：编码不能防止提示注入，也不能验证
  机密安全性。
- **工具：**仅函数工具。工具名、描述与 JSON Schema 参数原样
  传递；空 schema 会省略。Schema 中的数字精确保留：像
  `9007199254740993` 这样的值会以同一字面量到达提供方，不会
  经过 `float64` 舍入，也不会被引成字符串。调用身份限定在单
  次模型响应内：wire 调用 ID 即该响应内的 `CallID`。
- **流式：**增量文本以 `text_delta` 事件到达。工具调用参数
  按 wire index 分片到达，交错的多个调用各自保持参数独立。
  每个调用在参数到达前恰好发出一次 `tool_call_start`。wire
  工具调用 index 会映射为该事件上的调用内 `Ordinal`：到达顺
  序保持不变（无重排缓冲，不要求按升序到达），内核在完成时
  按 `Ordinal` 决定执行顺序，因此 index 中的缺口会被转发，
  并在完成时作为协议错误失败。拒绝（refusal）增量会作为文
  本输出，不会让响应被悄悄清空。
- **Wire 校验：**适配器消费的字段在使用前会按原始 JSON 文
  本严格校验。必需的 index 必须是已出现的 JSON 整数；出现
  的 content、refusal、调用 ID、名称与参数分片必须是字符串；
  Usage 计数必须是非负 JSON 整数。音频与 `function_call` 增
  量会被拒绝。SDK 解码后的值会把畸形的 wire 数据强制转换，
  因此已出现但畸形的字段是协议错误，不会被悄悄丢弃。
- **完成原因：**`stop`、`tool_calls`、`length` 与
  `content_filter` 映射到模型契约。`length` 与
  `content_filter` 是失败的完成，会使 Run 失败。其他原因都
  是协议错误。
- **Usage：**仅在完成事件上报告一次。字段存在性会被跟踪：
  缺失或 `null` 的计数视为未报告（未知），与明确报告的零
  不同；而已出现但类型错误的计数是协议错误。尾部 Usage 帧
  （空 choices、带 Usage）在完成前收集；从未报告 Usage 时
  完成事件携带 `nil`。总数仅在提供方报告时使用，绝不由输入
  与输出推导。多个 Usage 帧到达时，后到的帧可以重复相同的
  值或补充尚未报告的字段；对已报告字段给出不同值是协议错
  误，因此先前的帧绝不会被冲突或部分报告悄悄替换。完成事件
  拥有它的 Usage：流不保留对返回的 Usage 的任何别名。
- **取消：**每次调用拥有可取消的上下文。`Next` 调用遵守与调
  用上下文不同的上下文：取消一次 `Next` 读取会中止提供方请
  求，且取消的读取是终结性的——之后不再返回已排队的事件，
  流也不会重放。`Next` 可能返回数据或开始读取的每个边界——
  取已排队事件、阻塞前、读取返回后——都会检查两个上下文，
  因此取消优先于已排队事件、传输错误、协议错误与干净的解码
  器结束。任何终结性失败都会取消本次调用并释放提供方请求。
  `Close` 会取消并释放请求；它是幂等的，会解除阻塞的
  `Next`。

## 完成规则

恰好发出一次 `completed` 事件，且仅在**同时**观察到有效的
完成原因**和**实际的终结 `[DONE]` 标记之后发出，尾部 Usage
帧先收集。标记按完整事件识别（`[DONE]`，不是子串或前缀匹
配）；形似标记的文本不是标记，未终结的帧不算数。

流在没有标记的情况下干净结束即为提前终止，即使已经观察到
完成原因：流以 `io.EOF` 结束，引擎将其归类为协议错误。传输
错误仍是错误，取消优先。

## 错误

| 情况 | 适配器信号 | 引擎归类 |
| --- | --- | --- |
| 传输失败、提供方 HTTP 拒绝、带内提供方流错误 | 普通错误（不转发提供方消息） | `model_error` |
| 畸形 chunk、已出现但畸形的消费字段、工具调用身份或 index 不一致、未知完成原因、无效终结帧、负 Usage、冲突的 Usage 报告 | 匹配 `model.ErrProtocol` 的错误 | `protocol_error` |
| 无 `[DONE]` 的干净结束 | `io.EOF` | `protocol_error` |
| 响应体超过 16 MiB（错误体或 SSE 体）、单次调用工具超过 64 个 | 适配器本地限额错误（普通错误，与 `model.ErrProtocol` 不同） | `model_error` |
| 无法表示的 `FailureNotices`（没有当前用户消息、校验失败、编码后附注超过 64 KiB） | 在任何提供方请求前拒绝（`ErrFailureNotices`） | `model_error` |
| 空 `ModelRef` | 在任何提供方请求前拒绝 | `model_error` |
| 上下文取消或调用超时 | 上下文错误 | 上下文结果优先 |

适配器自身的错误文本仅作诊断：引擎将 Stream 与 Next 的错误
映射为固定的安全消息并丢弃适配器的文本。直接调用者可以自
行检查适配器错误。传输错误绝不暴露请求 URL 或传输诊断信息，
任何错误都不携带凭据或原始提供方载荷。

## 限制

- **失败通知是标注，不是丢弃。**保留的失败通知以带标注、经
  JSON 转义的附注形式出现在当前用户消息上（见上），不是新消
  息，也不是用户输入。通知无法表示的请求会在任何提供方请求
  前被拒绝，返回 `ErrFailureNotices`。这不是悄悄丢弃策略。注
  意默认失败历史策略（`Isolate`）根本不发布通知，因此失败的
  Run 不会阻塞下一个 Run，除非 agent 选择了 `Retain`。
- **仅单选、仅函数工具。**多 choice、非函数工具类型、音频
  增量与已废弃的 `function_call` 增量都会作为协议错误被拒绝。
- **无重试。**失败的调用只报告一次；是否在 Run 层面重试由
  宿主决定。
- **资源边界。**单次调用的响应体总量限定为 16 MiB，由 SDK
  响应中间件在 SDK 读取响应体之前强制执行，因此同一个预算
  既覆盖错误体、也覆盖 SSE 体：SDK 解码器限定单个 SSE 行
  （约 32 MiB），但单个 SSE 事件可以跨任意多行、一个流可以
  有任意多事件，因此仅靠行上限无法限定单次调用。超出预算会
  以明确的限额错误使调用失败，而不是伪造干净的 EOF。单个工
  具调用累积的参数限定为 1 MiB，与引擎的参数上限一致；仅保
  留累积的字节数（文本由引擎组装），超出会使调用作为普通错
  误失败。单次调用最多接受 64 个工具调用。累计限额与单次调
  用限额是相互独立的：64 个调用各 1 MiB 参数合计 64 MiB，
  因此达到每个单次上限的响应会先被累计预算拒绝。这些是适配
  器本地限额，不是内核的工具拒绝或 Run 限额语义。
- **不对未测试的提供方声称兼容。**适配器是针对确定性本地
  fixture 验证的，不是针对每个 OpenAI 兼容端点。偏离 Chat
  Completions 流式契约的提供方（缺失 `[DONE]`、非标准完成原
  因、意外的 choice）会使调用失败，而不会被悄悄接受。

## 测试

默认测试套件不需要凭据与网络：

```sh
go test ./adapters/openai/ ./tests/integration/openai/
```

`adapters/openai/` 是单元与 fixture 测试（请求映射、精确的
Schema 数字、流式归一化、严格的 wire 校验、Usage 存在性与合
并、完成事件的 Usage 所有权、失败通知、独立的 `Next` 取消、
已排队与解码器结束边界的取消、关闭、资源限额（含错误体预
算）、环境隔离、错误归类）。`tests/integration/openai/` 通过公共 Kernel API
（`NewKernel` / `Start` / `Wait`）对本地测试服务器驱动真
实适配器：一次文本 Run、一次工具往返、一次反序工具调用声明
（证明声明的执行顺序与后续请求历史）、一次 ordinal 缺口使
Run 失败且不执行任何工具、一次畸形流导致 Run 失败，以及一
次保留的失败通知以标注形式出现在下一个 Run 的用户消息上。

## 真实验证

真实验证是可选的，绝不是默认测试套件的一部分。要对真实端
点检查，请用自己的 API 密钥与 base URL 构建 `Model`，通过
公共 Kernel 启动一次 Run，观察完成的 Run。凭据由操作者提
供，绝不提交。真实验证结果与确定性测试套件分开报告；未运
行的真实检查应报告为未运行，而不是通过。
