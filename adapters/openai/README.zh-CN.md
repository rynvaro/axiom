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
  `https` URL；`New` 会拒绝其他值。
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
- **工具：**仅函数工具。工具名、描述与 JSON Schema 参数原样
  传递；空 schema 会省略。调用身份限定在单次模型响应内：
  wire 调用 ID 即该响应内的 `CallID`。
- **流式：**增量文本以 `text_delta` 事件到达。工具调用参数
  按 wire index 分片到达，交错的多个调用各自保持参数独立。
  每个调用在参数到达前恰好发出一次 `tool_call_start`。拒绝
  （refusal）增量会作为文本输出，不会让响应被悄悄清空。
- **完成原因：**`stop`、`tool_calls`、`length` 与
  `content_filter` 映射到模型契约。`length` 与
  `content_filter` 是失败的完成，会使 Run 失败。其他原因都
  是协议错误。
- **Usage：**仅在完成事件上报告一次。字段存在性会被跟踪：
  缺失、`null` 或类型错误的计数视为未报告，与明确报告的零
  不同。尾部 Usage 帧（空 choices、带 Usage）在完成前收集；
  从未报告 Usage 时完成事件携带 `nil`。总数仅在提供方报告
  时使用，绝不由输入与输出推导。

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
| 畸形 chunk、工具调用身份或 index 不一致、未知完成原因、无效终结帧、负 Usage | 匹配 `model.ErrProtocol` 的错误 | `protocol_error` |
| 无 `[DONE]` 的干净结束 | `io.EOF` | `protocol_error` |
| 非空 `FailureNotices`、空 `ModelRef` | 在任何提供方请求前拒绝 | `model_error` |
| 上下文取消或调用超时 | 上下文错误 | 上下文结果优先 |

适配器自身的错误文本仅作诊断：引擎将 Stream 与 Next 的错误
映射为固定的安全消息并丢弃适配器的文本。直接调用者可以自
行检查适配器错误。

## 限制

- **失败通知是 fail-closed。**Chat Completions 没有合规的表
  示方式来承载内核来源的失败通知，因此携带任何失败通知的请
  求会在任何提供方请求前被拒绝，返回 `ErrFailureNotices`。
  在商定合规表示方式之前，带有已发布失败通知的会话无法通过
  本适配器继续。这不是悄悄丢弃策略。注意默认失败历史策略
  （`Isolate`）根本不发布通知，因此失败的 Run 不会阻塞下一
  个 Run，除非 agent 选择了 `Retain`。
- **仅单选、仅函数工具。**多 choice、非函数工具类型、音频
  增量与已废弃的 `function_call` 增量都会作为协议错误被拒绝。
- **无重试。**失败的调用只报告一次；是否在 Run 层面重试由
  宿主决定。
- **资源边界。**SDK 解码器限定单个 SSE 行（约 32 MiB）。单个
  工具调用累积的参数限定为 1 MiB，与引擎的参数上限一致；超
  出的参数会使调用作为普通错误失败。
- **不对未测试的提供方声称兼容。**适配器是针对确定性本地
  fixture 验证的，不是针对每个 OpenAI 兼容端点。偏离 Chat
  Completions 流式契约的提供方（缺失 `[DONE]`、非标准完成原
  因、意外的 choice）会使调用失败，而不会被悄悄接受。

## 测试

默认测试套件不需要凭据与网络：

```sh
go test ./adapters/openai/ ./tests/integration/openai/
```

`adapters/openai/` 是单元与 fixture 测试（请求映射、流式归
一化、Usage 存在性、失败通知、取消、关闭、错误归类）。
`tests/integration/openai/` 通过公共 Kernel API
（`NewKernel` / `Start` / `Wait`）对本地测试服务器驱动真
实适配器：一次文本 Run、一次工具往返、一次畸形流导致 Run
失败，以及一次保留的失败通知阻塞下一个 Run。

## 真实验证

真实验证是可选的，绝不是默认测试套件的一部分。要对真实端
点检查，请用自己的 API 密钥与 base URL 构建 `Model`，通过
公共 Kernel 启动一次 Run，观察完成的 Run。凭据由操作者提
供，绝不提交。真实验证结果与确定性测试套件分开报告；未运
行的真实检查应报告为未运行，而不是通过。
