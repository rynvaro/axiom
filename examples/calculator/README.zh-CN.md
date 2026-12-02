# 计算器示例

[English](README.md) · [Axiom](../../README.zh-CN.md)

使用公共 Kernel API 完成一次最小离线 Run：脚本模型请求调用计算器，Axiom 校验并执行工具，随后模型消费关联的工具结果并流式返回答案。不需要真实模型供应商集成或 API Key。

## 运行

需要 Go 1.26 或更高版本。克隆仓库后在仓库根目录运行；首次下载 Go 工具链和模块依赖可能需要联网。

```sh
git clone https://github.com/rynvaro/axiom.git
cd axiom
go run ./examples/calculator
```

工具链和依赖就绪后，验证离线运行：

```sh
GOPROXY=off go run ./examples/calculator
```

## 输出

此前验证过的示例代表性输出（每次 Run ID 不同）：

```text
run 66a42751f4944637e44a45200e892196 started in session s1
[1] run.started
[2] model.started
[3] model.completed (scripted usage: 10 in, 5 out)
[4] message.completed "" (1 tool call)
[5] tool.started call-1
[6] tool.completed call-1
[7] model.started
[8] message.delta "12 + 30 = "
[9] message.delta "42."
[10] model.completed (scripted usage: 10 in, 5 out)
[11] message.completed "12 + 30 = 42."
[12] run.completed
final: 12 + 30 = 42.
scripted usage: 2 model invocations, 20 input tokens, 10 output tokens, 30 total tokens
```

Token 数量为脚本数据，并非真实模型计量。

## 源码

[main.go](main.go) 包含完整可运行程序及示例本地的模型和工具适配器。[main_test.go](main_test.go) 验证结果关联。公共 API 用法及详细契约见[快速开始](../../README.zh-CN.md#快速开始)和[执行规范](../../docs/zh-CN/spec.md)。
