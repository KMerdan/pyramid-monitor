# ![Pyramid Monitor](docs/readme/cover.zh-CN.svg)

[日本語](README.md) · **简体中文** · [English](README.en.md) · [![Go verification](https://github.com/KMerdan/pyramid-monitor/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/KMerdan/pyramid-monitor/actions/workflows/ci.yml) · Go 1.25+ · macOS / Linux · [Apache-2.0](LICENSE)

**Pyramid Monitor 在本机汇总开发进度、测试结果和 AI 用量。** 你可以按授权的 Git 工作树查看哪些任务卡住了，或者把一周的活动导出为 Markdown。

[安装](#安装) · [离线示例](#离线示例) · [系统架构](#系统架构) · [连接项目](#连接项目) · [读懂状态](#读懂状态)

| 想了解什么 | 需要哪些数据 |
| --- | --- |
| 哪些任务还在等验收？ | [Pyramid Task 5.3.0 或 5.4.0 的项目记录](adapter/pyramid/) |
| Token 花在了哪里？ | 经授权的 [Codex、Claude Code 或 OpenCode 历史](adapter/history/)。实测与估算分开显示。 |
| 上周有什么进展？ | 各工作树[已保存的历史](engine/weekly/) |
| CI 有多少项测试失败？ | [JUnit XML](adapter/junit/)。离线分析无需 Task 或后台服务。 |

## 安装

准备 Git 和 Go 1.25+，从源码构建命令行 `monitor` 和本地服务 `monitord`。

```sh
git clone https://github.com/KMerdan/pyramid-monitor.git
cd pyramid-monitor
go mod download
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/monitor ./cmd/monitor
CGO_ENABLED=0 go build -trimpath -o bin/monitord ./cmd/monitord
bin/monitord check
```

看到 `engine self-check passed` 就表示自检通过，此时尚未启动服务。也可以选择 [macOS 登录时自动启动](packaging/macos/)。

## 离线示例

先不注册任何项目。用[八条合成记录](testdata/day.json)重放纽约进入夏令时的那一天。

```sh
bin/monitor analyze -input testdata/day.json \
  -zone America/New_York -start 2026-03-08 -end 2026-03-09 \
  -as-of 2026-03-08T20:00:00Z
```

输出应有 `event_count` **4**、`duplicate_count` **1**。三条记录不在统计窗口内，同一个开始事件被上报两次，只计一次。[对照完整结果](testdata/day.expected.json)。

## 系统架构

![monitord 分析指定数据，通过本机套接字向命令行和 Orca 提供各工作树的结果。](docs/readme/architecture.zh-CN.svg)

1. **登记。** 将允许读取的工作目录与登记编号绑定。
2. **汇总。** `monitord` 读取选定的数据源，将活动历史保存在用户私有的 SQLite 数据库中。
3. **查询。** CLI 和 [Orca 侧栏](https://github.com/KMerdan/pyramid-monitor-orca)通过本机 Unix 套接字共享同一工作树的快照。项目测试与验收由 [Pyramid Task](https://github.com/KMerdan/pyramid-task) 负责。

## 连接项目

**终端一**，先确认 `monitord` 已停止。把下面四个路径换成实际的绝对路径。`root` 指向含 `.pyramid/` 的 Git 工作树。受信的 Task 运行时、Python 和私有检查点目录都要放在监控范围之外。

```sh
root="/absolute/path/to/worktree"
PYRAMID_RUNTIME="/absolute/path/to/plugins/pyramid-task"
PYTHON="/absolute/path/to/python3"
PYRAMID_CHECKPOINT_DIR="/absolute/path/to/private/checkpoints"

id="$(bin/monitord register -root "$root" -metadata .pyramid)"
printf '%s\n' "$id"
bin/monitord serve -grant "$id=$root" \
  -runtime "$PYRAMID_RUNTIME" -python "$PYTHON" \
  -checkpoints "$PYRAMID_CHECKPOINT_DIR"
```

记下打印的编号，保持这个终端运行。**终端二**，进入同一个 `pyramid-monitor` 目录，把 `YOUR_REGISTRATION_ID` 替换成刚才的编号。

```sh
id="YOUR_REGISTRATION_ID"
bin/monitor snapshot -worktree "$id"
bin/monitor report -worktree "$id" -as-of "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -zone Asia/Tokyo -format markdown
bin/monitor watch -worktree "$id"
```

三条命令依次查看当前快照、东京时区的周报和后续更新。按 Ctrl+C 结束 `watch`。停服时也在终端一按 Ctrl+C，下次仍可用原登记编号启动。

## 读懂状态

| 状态 | 含义与操作 |
| --- | --- |
| `current` | 本次读取成功。缺少依据的单项指标仍然是未知。 |
| `stale` | 显示上一次读数和原时间。等写入完成后再确认。 |
| `unavailable` | 暂时没有可展示的读数。核对权限和 Task 状态。目录被替换后需要重新登记。 |

**写入一直等待时**，检查服务是否在持锁时被暂停。若收到过 `SIGSTOP`，先用 `SIGCONT` 恢复进程，再正常停服。不要删锁文件。

[服务配置与恢复](internal/service/) · [质量](engine/quality/) · [用量](engine/usage/) · [协议](protocol/) · [分析规范与开发说明](REFERENCE.md) · [性能测量](qualification/)
