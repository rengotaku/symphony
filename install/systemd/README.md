# systemd unit ファイル

`symphony-daemon.service` と `symphony-web.service` の 2 本を提供します。

## プレースホルダーの書き換え

unit ファイルには環境依存値をプレースホルダーで記述しています。
設置前に以下の 3 箇所を実際の値に書き換えてください。

| プレースホルダー | 書き換え内容 | 例 |
|---|---|---|
| `PLACEHOLDER_USER` | symphony を実行する OS ユーザー名 | `operator` |
| `PLACEHOLDER_WORKDIR` | 作業ディレクトリ（config.toml を置いたパス） | `/home/operator/symphony` |
| `PLACEHOLDER_BINDIR` | `symphony` バイナリが存在するディレクトリ | `/usr/local/bin` |

```bash
# 例: sed で一括置換する場合
SYMPHONY_USER=operator
SYMPHONY_WORKDIR=/home/operator/symphony
SYMPHONY_BINDIR=/usr/local/bin

for f in symphony-daemon.service symphony-web.service; do
  sed \
    -e "s|PLACEHOLDER_USER|${SYMPHONY_USER}|g" \
    -e "s|PLACEHOLDER_WORKDIR|${SYMPHONY_WORKDIR}|g" \
    -e "s|PLACEHOLDER_BINDIR|${SYMPHONY_BINDIR}|g" \
    "$f" | sudo tee "/etc/systemd/system/${f}" > /dev/null
done
```

## 設置・有効化手順

```bash
# 1. unit ファイルをコピー（プレースホルダー書き換え済みのもの）
sudo cp symphony-daemon.service /etc/systemd/system/
sudo cp symphony-web.service    /etc/systemd/system/

# 2. systemd にユニット変更を通知
sudo systemctl daemon-reload

# 3. 有効化して起動
sudo systemctl enable --now symphony-daemon.service
sudo systemctl enable --now symphony-web.service

# 4. 状態確認
systemctl status symphony-daemon.service
systemctl status symphony-web.service
```

## 自動再起動の設定値

| 設定 | 値 | 意図 |
|---|---|---|
| `Restart=always` | 常に再起動 | config 反映時の正常 exit (code 0) でも再起動させる |
| `RestartSec=2s` | 2 秒待機して再起動 | 再起動ループを緩和する |
| `StartLimitBurst=5` | 60 秒以内に 5 回まで起動試行を許容 | rollback 判定 2 回 + マージン 3 回 |
| `StartLimitIntervalSec=60s` | 上記バーストカウントのリセット間隔 | |

`StartLimitBurst` / `StartLimitIntervalSec` は **circuit breaker** として機能します。60 秒以内に 5 回起動が失敗すると systemd は auto-restart を諦めて unit を `failed` 状態にします。`systemctl status symphony-daemon.service` で `Active: failed` と表示されることで問題の発生に気付けます。

`failed` 状態からの復旧は原因修正後に以下を実行してください。

```bash
sudo systemctl reset-failed symphony-daemon.service
sudo systemctl start symphony-daemon.service
```

詳細は [`docs/deployment/systemd.md`](../../docs/deployment/systemd.md) を参照してください。

## 動作確認

```bash
# プロセス終了時の自動再起動を確認
PID=$(systemctl show -p MainPID --value symphony-daemon.service)
kill -TERM "$PID"
# 2 秒後に RestartSec 経過で自動再起動することを確認
sleep 3
systemctl status symphony-daemon.service
```

## 旧 `symphony.service` からの移行

既存の `symphony.service` を使用している場合は、`docs/runbook/persistence-backup.md` の
「旧 `symphony.service` から新 unit 構成への移行」ガイドを参照してください。
