# ![Pyramid Monitor](docs/readme/cover.svg)

**日本語** · [简体中文](README.zh-CN.md) · [English](README.en.md) · [![Go verification](https://github.com/KMerdan/pyramid-monitor/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/KMerdan/pyramid-monitor/actions/workflows/ci.yml) · Go 1.25+ · macOS / Linux · [Apache-2.0](LICENSE)

**Pyramid Monitorは、開発の進捗やテスト結果、AIの利用量をローカルで集計するツールです。** 登録したGitワークツリーごとに、作業が止まっている箇所を調べたり、1週間の活動をMarkdownで出力したりできます。

[インストール](#インストール) · [サンプル](#サンプルを試す) · [システム構成](#システム構成) · [プロジェクトを接続](#プロジェクトを接続する) · [状態の見方](#状態の見方)

| 知りたいこと | 必要なデータ |
| --- | --- |
| どのタスクが検証待ちか | [Pyramid Task 5.3.0 / 5.4.0の記録](adapter/pyramid/) |
| トークンをどこで使ったか | 許可した [Codex・Claude Code・OpenCodeの履歴](adapter/history/)。実測値と推計値を分けて表示します。 |
| 先週、何が進んだか | ワークツリーごとに[保存された履歴](engine/weekly/) |
| CIで何件のテストが失敗したか | [JUnit XML](adapter/junit/)。Taskや常駐サービスなしでも集計できます。 |

## インストール

GitとGo 1.25以上を用意し、CLIの `monitor` とローカルサービスの `monitord` をビルドします。

```sh
git clone https://github.com/KMerdan/pyramid-monitor.git
cd pyramid-monitor
go mod download
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/monitor ./cmd/monitor
CGO_ENABLED=0 go build -trimpath -o bin/monitord ./cmd/monitord
bin/monitord check
```

`engine self-check passed` が表示されれば準備完了です。ここではサービスは起動しません。[macOSでログイン時に起動する手順](packaging/macos/)もあります。

<a name="run-the-example"></a>
## サンプルを試す

プロジェクトを登録する前に、[サンプルデータ](testdata/day.json)を集計してみましょう。ニューヨークで夏時間が始まる日の8件の記録を使います。

```sh
bin/monitor analyze -input testdata/day.json \
  -zone America/New_York -start 2026-03-08 -end 2026-03-09 \
  -as-of 2026-03-08T20:00:00Z
```

出力の `event_count` は **4**、`duplicate_count` は **1** です。期間外の3件を除き、同一の開始イベントが2回届いた分を1件にまとめています。[出力例](testdata/day.expected.json)と比較できます。

## システム構成

![monitord が指定された情報を集計し、ワークツリーごとの結果を CLI と Orca に提供します。](docs/readme/architecture.svg)

1. **登録する。** 読み取りを許可した作業ディレクトリと登録IDを対応付けます。
2. **集計する。** `monitord` が指定された情報を読み、履歴をユーザー専用のSQLiteデータベースに保存します。
3. **確認する。** CLIと [Orcaサイドバー](https://github.com/KMerdan/pyramid-monitor-orca)は、同じワークツリーのスナップショットをローカルのUnixソケット経由で受け取ります。テストの実行や受け入れ判定は [Pyramid Task](https://github.com/KMerdan/pyramid-task) 側で行います。

<a name="local-integrations"></a>
## プロジェクトを接続する

**ターミナル1** で `monitord` が停止していることを確認します。下の4つのパスを実際の絶対パスに置き換えてください。`root` には `.pyramid/` のあるGitワークツリーを指定します。Taskの実行環境、Python、非公開のチェックポイント保存先は、監視対象の外に置きます。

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

表示されたIDを控え、このターミナルは開いたままにしてください。**ターミナル2** で同じ `pyramid-monitor` ディレクトリに移動し、`YOUR_REGISTRATION_ID` を置き換えます。

```sh
id="YOUR_REGISTRATION_ID"
bin/monitor snapshot -worktree "$id"
bin/monitor report -worktree "$id" -as-of "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -zone Asia/Tokyo -format markdown
bin/monitor watch -worktree "$id"
```

現在の状態、東京時間の週報、変更通知の順に確認できます。`watch` はCtrl+Cで終了します。サービスを止めるときは、ターミナル1でもCtrl+Cを押します。登録IDは次回も使えます。

## 状態の見方

| 状態 | 読み方と対応 |
| --- | --- |
| `current` | 最新の読み取り結果です。個別の指標にデータがない場合は不明のままです。 |
| `stale` | 前回の値と取得時刻です。書き込みが終わってから再確認してください。 |
| `unavailable` | 表示できる値がありません。アクセス権とTaskの状態を確認してください。ディレクトリを差し替えた場合は再登録が必要です。 |

**書き込みが進まない場合** は、ロックを保持したサービスが一時停止していないか確認します。停止シグナル `SIGSTOP` を受けていれば、`SIGCONT` で再開してから通常の手順で終了してください。ロックファイルは削除しないでください。

[サービス設定と復旧](internal/service/) · [品質](engine/quality/) · [利用量](engine/usage/) · [プロトコル](protocol/) · [集計仕様と開発手順](REFERENCE.md) · [性能測定](qualification/)
