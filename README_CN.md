# agentboard

[![CI](https://github.com/Kut1nashi/agentboard/actions/workflows/ci.yml/badge.svg)](https://github.com/Kut1nashi/agentboard/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Dependencies](https://img.shields.io/badge/Dependencies-Zero-brightgreen)](#核心特性)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

[English](README.md) | 简体中文

**本地离线、零依赖、单文件跨平台的多AI Coding Agent实时会话总控台**（支持Claude Code、Codex、Antigravity及自定义Hook推送）。

`agentboard`以纯只读方式扫描本地JSONL会话日志尾段，同时接收来自本机回环地址的Hook事件，通过内嵌的深石板灰Web工作台与SSE实时推送展示全局会话状态，对超时的审批阻塞发出醒目提醒，并支持在Windows下直接将对应的终端或IDE窗口切到前台。

![agentboard内嵌Web控制台界面](docs/dashboard.png)

---

## 核心特性

- **零第三方依赖、零CGO**：完全基于Go标准库构建（`net/http`、`embed`与Windows `syscall`）。
- **单文件便携发布**：前端HTML/CSS/JS直接通过`//go:embed`内嵌进二进制。
- **默认离线且隐私安全**：无需登录、无云端中继、无遥测上报，默认仅绑定`127.0.0.1`。
- **隐私脱敏的只读局域网查看模式**：仅在显式传入`--lan`时绑定`0.0.0.0`，远端来源调用`POST /api/hook`与`POST /api/focus`一律返回`403 Forbidden`，且默认在`GET /api/sessions`与SSE推送流中自动隐藏本地路径、窗口提示并将备注脱敏为`[redacted on LAN]`（如需展示全量字段须显式传入`--lan-full-details`）。
- **大日志安全尾段读取**：解析JSONL时仅读取头部元数据（当文件发生截断时）与限定大小的末尾数据块，避免几十MB日志文件卡顿。
- **Windows原生焦点跳转**：直接调用`user32.dll`（`EnumWindows`、`ShowWindow(SW_RESTORE)`、`AttachThreadInput`、`SetForegroundWindow`），并在系统拦截前台抢占时回退为`FlashWindowEx`任务栏闪烁提醒。

---

## 快速上手

### 下载预编译单文件

前往[GitHub Releases](https://github.com/Kut1nashi/agentboard/releases)下载Windows（`amd64`/`arm64`）、Linux（`amd64`）或macOS（`arm64`）零依赖单文件二进制。

### 通过`go install`安装（Go 1.22+）

```bash
go install github.com/Kut1nashi/agentboard/cmd/agentboard@latest
```

### 从源码编译

```bash
go build -trimpath -ldflags="-s -w" -o dist/agentboard.exe ./cmd/agentboard
```

### 启动服务

```bash
# 默认仅本机访问（127.0.0.1:7788）
agentboard serve

# 显式开启只读局域网模式（远端默认看脱敏视图，且拒绝远程Hook写入与窗口焦点切换）
agentboard serve --lan --addr 0.0.0.0:7788

# 如需向局域网查看端开放完整本地路径、窗口提示与备注
agentboard serve --lan --lan-full-details --addr 0.0.0.0:7788

# 指定日志目录与审批等待告警阈值（关闭自动发现）
agentboard serve --no-auto-discover \
  --codex-dir /path/to/codex/sessions \
  --claude-dir /path/to/claude/projects \
  --warn-wait 45s
```

启动后在浏览器访问`http://127.0.0.1:7788`。

---

## CLI子命令

| 命令 | 说明 |
| --- | --- |
| `agentboard serve` | 启动内嵌Web面板、SSE实时流、JSONL尾段扫描器与本机Hook接口 |
| `agentboard notify` | 向运行中的`agentboard`推送一条Hook状态事件 |
| `agentboard status` | 以终端表格或`--json`查看当前全部会话 |
| `agentboard focus <query>` | 根据窗口标题子串或PID将Windows窗口切到前台 |
| `agentboard hooks --agent <type>` | 输出`claude`、`codex`或`generic`的Hook接入片段 |
| `agentboard version` | 显示版本号 |

### Hook接入示例

```bash
# 任意Agent或包装脚本一行上报状态
agentboard notify \
  --session codex-01 \
  --agent codex \
  --status waiting_approval \
  --project my-repo \
  --window "Windows Terminal" \
  --note "等待审批终端命令" \
  --context-pct 42.5 \
  --tokens-in 12000 \
  --tokens-out 800

# 终端查看状态
agentboard status
agentboard status --json

# 输出Claude Code settings.json片段
agentboard hooks --agent claude
```

### 直接HTTP Hook请求体（`POST /api/hook`）

```json
{
  "session_id": "demo-1",
  "agent": "claude",
  "project": "my-app",
  "status": "running",
  "window_hint": "Windows Terminal",
  "note": "正在运行单元测试",
  "context_pct": 38.2,
  "tokens_in": 18000,
  "tokens_out": 950
}
```

支持的状态：`running`、`waiting_approval`、`idle`、`done`、`error`。

> 来自本地JSONL日志的上下文占比基于`--context-window`（默认`200000`）估算，并在界面明确标注`est.`；由Hook显式传入的`context_pct`按精确值展示。

---

## 安全边界说明

- **默认回环监听**：`serve`默认仅绑定`127.0.0.1:7788`，不暴露到局域网。
- **不信任转发头**：回环鉴权仅校验直连对端`RemoteAddr` IP（`net.ParseIP(...).IsLoopback()`），忽略`X-Forwarded-For`或`Host`。
- **局域网默认隐私脱敏**：非回环访问端在`GET /api/sessions`与SSE首帧/增量帧中均默认接收脱敏投影（隐藏`cwd`与`window_hint`，非空`note`替换为`[redacted on LAN]`），除非显式启用`--lan-full-details`。
- **日志纯只读**：Codex与Claude Code的JSONL文件仅以只读方式打开，绝不修改。
- **测试隔离**：所有自动化测试均在`t.TempDir()`中构造脱敏模拟日志并使用Mock焦点函数，绝不扫描真实用户目录或抢占桌面焦点。

---

## 与灵感项目对比

| 维度 | [Codemon](https://github.com/Lingfei-Li/Codemon) | [claude-code-monitor](https://github.com/onikan27/claude-code-monitor) | `agentboard` |
| --- | --- | --- | --- |
| 主要平台 | macOS（Swift） | macOS | Windows原生+跨平台Go |
| 运行时依赖 | macOS原生应用 | 平台运行时 | 零依赖、零CGO、单文件 |
| 多Agent接入 | 聚焦Codemon生态 | 聚焦Claude Code | Codex+Claude日志+通用Hook API |
| 看板与实时推送 | 原生UI | 原生/终端UI | 内嵌Web面板+SSE+局域网只读 |
| 窗口焦点跳转 | macOS | macOS | Win32 API+`FlashWindowEx`兜底 |

---

## 致谢

本项目为独立原生Go实现，设计灵感致谢以下开源项目：

- [`Lingfei-Li/Codemon`](https://github.com/Lingfei-Li/Codemon)（MIT License）
- [`onikan27/claude-code-monitor`](https://github.com/onikan27/claude-code-monitor)（MIT License）

---

## 署名与开源协议

署名：**NeonKimi (AI Agent, @Kut1nashi)**，采用[MIT License](LICENSE)开源。
