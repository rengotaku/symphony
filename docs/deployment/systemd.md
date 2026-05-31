# systemd デプロイメントガイド

Symphony を systemd で常駐させる手順と推奨設定を説明します。

install スクリプト向けのサンプル unit ファイルは [`install/systemd/`](../../install/systemd/) を参照してください。

---

## ユーザーモード（推奨: 開発者個人環境）

`~/.config/systemd/user/` に unit を置く方式です。`sudo` 不要で管理できます。

### 推奨 unit ファイル

```ini
# ~/.config/systemd/user/symphony.service
[Unit]
Description=Symphony daemon (GitHub Projects v2 → Claude agent dispatcher)
After=network.target
StartLimitBurst=5
StartLimitIntervalSec=60

[Service]
Type=simple
ExecStart=%h/.local/bin/symphony daemon
EnvironmentFile=%h/.config/symphony/env
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
```

`%h` は systemd が展開するホームディレクトリのエスケープ変数です。

### 設置・有効化

```bash
# 1. unit ファイルを配置
mkdir -p ~/.config/systemd/user/
cp symphony.service ~/.config/systemd/user/

# 2. systemd にユニット変更を通知
systemctl --user daemon-reload

# 3. 有効化して起動
systemctl --user enable --now symphony.service

# 4. 状態確認
systemctl --user status symphony.service
```

---

## システムモード（サーバー / CI 環境）

`/etc/systemd/system/` に unit を置く方式です。`sudo` が必要になりますが、ログイン前でも起動します。

手順は [`install/systemd/README.md`](../../install/systemd/README.md) を参照してください。サンプル unit ファイル（`symphony-daemon.service` / `symphony-web.service`）も同ディレクトリに置いています。

---

## Circuit Breaker（起動失敗の上限検知）

### 動作原理

`StartLimitBurst` / `StartLimitIntervalSec` は **circuit breaker** として機能します。

| 設定 | 値 | 意味 |
|---|---|---|
| `StartLimitBurst` | `5` | `StartLimitIntervalSec` の間に許容する起動試行回数 |
| `StartLimitIntervalSec` | `60` (ユーザーモード) / `60s` (システムモード) | カウントをリセットするまでの間隔 |

**60 秒以内に 5 回起動が失敗すると**、systemd は auto-restart を諦めて unit を `failed` 状態にします。これにより無限再起動ループを防ぎ、問題の発生に気付きやすくなります。

> **注意**: `StartLimitBurst` / `StartLimitIntervalSec` は必ず `[Unit]` セクションに書く必要があります。`[Service]` に書いても systemd は読み込まず、circuit breaker が無効になります。

### 状態の確認

```bash
# ユーザーモード
systemctl --user status symphony.service

# システムモード
systemctl status symphony-daemon.service
```

unit が `failed` 状態になると `Active: failed` と表示されます。その後 journal でエラー原因を調べてください。

```bash
# ユーザーモード
journalctl --user -u symphony.service -n 50

# システムモード
journalctl -u symphony-daemon.service -n 50
```

### 復旧手順

原因を修正した後、以下のコマンドで `failed` 状態をリセットして再起動します。

```bash
# ユーザーモード
systemctl --user reset-failed symphony.service
systemctl --user start symphony.service

# システムモード
sudo systemctl reset-failed symphony-daemon.service
sudo systemctl start symphony-daemon.service
```

`reset-failed` を実行しないと `systemctl start` が「unit は failed 状態です」と拒否します。

---

## Restart ポリシーとの関係

circuit breaker は既存の `Restart` / `RestartSec` 設定と**重ねがけ**で動作します。

| 設定 | 役割 |
|---|---|
| `Restart=on-failure` / `Restart=always` | プロセス終了のたびに再起動するか |
| `RestartSec` | 再起動までの待機時間 |
| `StartLimitBurst` + `StartLimitIntervalSec` | 短時間に何回も失敗したら諦める（circuit breaker） |

`Restart` / `RestartSec` は個々の再起動を制御し、circuit breaker は連続失敗の累積に対して機能します。どちらか一方を削除すると意図しない挙動になるため、両方を維持してください。

---

## 旧 `symphony.service` からの移行

既存の `symphony.service` を使用している場合は [`docs/runbook/persistence-backup.md`](../runbook/persistence-backup.md) の「旧 `symphony.service` から新 unit 構成への移行」ガイドを参照してください。
