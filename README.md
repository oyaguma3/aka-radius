# aka-radius

[![Go](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

このリポジトリは、VPS に分けて置いて顧客を収容する **MVP セット**（[aka-mvpset](https://github.com/oyaguma3/aka-mvpset)）の RADIUS サーバーのノードです。PoC セット（[eapaka-pocset](https://github.com/oyaguma3/eapaka-pocset) の `pocset-v1.0.1`）の [eapaka-radius-server-poc](https://github.com/oyaguma3/eapaka-radius-server-poc) の履歴を引き継いで作りました（もとのコミット `main` の `1f8aad1`、`develop` の `86e05a9`）。

MVP のための改修は、[設計概要](docs/design-overview.md)（決定事項と段階の記録）のとおりに MVP セットの段階 2 で行いました（2-1〜2-6）。その後、仮名と高速再認証を足しました（2026-12。設計概要 §8.5・§8.6。既定では使いません）。続けて、Chargeable-User-Identity（CUI）を足しました（2026-12。設計概要 §8.7）。運用は[運用ガイド](docs/operation-guide.md)、細かい仕様は D-文書（[ドキュメント一覧](docs/aka-radius_ドキュメント一覧_r77.md)）、管理API は [OpenAPI](docs/openapi/admin-api.yaml) にあります。

## 概要

EAP-AKA/AKA' の RADIUS サーバーです。
Wi-Fi 認証 (WPA2/WPA3-Enterprise) 向けの RADIUS 認証・課金機能と、管理API を提供します。

- フル認証（認証ベクターを取得先から取る）に加えて、設定すれば、**仮名**（無線の区間に IMSI が流れる回数を減らす。RFC 4187 §4.1）と**高速再認証**（認証ベクターを取らずに、前のフル認証の鍵で認証し直す。RFC 4187 §5、RFC 9048）を使えます。既定では使いません（下の「仮名と高速再認証」）。
- Access-Accept に **Chargeable-User-Identity**（CUI。RFC 4372）を返せます。NAS が求めたときに、加入者ごとの設定で、期間ごとに変わる値（鍵から作る）か、決めた固定の値を返します（下の「Chargeable-User-Identity（CUI）」）。ローミングの連合の受け口や属性は対象外です。
- EAP-SIM、公開鍵で暗号化された永続 ID（受けたら拒否します）、EAP-Nak による方式の切り替え、CoA / Disconnect などは対象外です（設計概要 §2）。

## アーキテクチャ

1 つのイメージ `aka-radius` を、サブコマンドを変えて別々のコンテナで動かします（設計概要 §4）。

| サービス（サブコマンド） | 役割 | ポート |
|---|---|---|
| **auth** | RADIUS 認証 + EAP-AKA/AKA' ステートマシン制御。IMSI ごとの取得先から、認証ベクターを mTLS で 1 つずつ取る（取得先ごとに接続と遮断器を持つ）。設定すれば、仮名と再認証 ID を端末に渡し、仮名でのフル認証と高速再認証を受ける。Access-Accept に CUI を返す | UDP 1812 |
| **acct** | RADIUS 課金 (Accounting)。累計からの増分で、IMSI・テナント・日（日本時間）ごとの利用の集計を作る。User-Name が仮名のときは鍵で IMSI に戻す。Accounting の CUI からも IMSI を決める。セッションの索引の掃除 | UDP 1813 |
| **admin** | 管理API 2.2.0（`/admin/v2`。加入者（状態・取得先・認可ポリシーのルール・CUI の返し方、高速再認証の文脈を消す口）、CUI の値から加入者を引く口、セッション、利用の集計、RADIUS クライアントと取得先の読み出し、ノードの状態、監査ログ）。aka-provisioner から mTLS で操作する。運用のコマンド（`client` など）もこのコンテナで使う | HTTPS 9444（既定 127.0.0.1 のみ） |
| **valkey** | データストア (加入者情報・セッション・高速再認証の文脈等。仮名の対応表は持たない) | 6379（127.0.0.1 のみ） |
| **fluent-bit** | ログ収集・転送 | 24224（127.0.0.1 のみ） |
| **取得先**（外部） | 認証ベクターを払い出すサーバー（[認証ベクターAPI の契約](https://github.com/oyaguma3/aka-mvpset/blob/main/docs/av-api-contract.md)。3GPP TS 29.503 Nudm_UEAU GenerateAv ベース。MVP では [aka-vecgen](https://github.com/oyaguma3/aka-vecgen)）。auth から mTLS で接続。取得先の登録簿（ファイル）に並べる | HTTPS（aka-vecgen は 8443） |

## 技術スタック

- **言語:** Go 1.27.5
- **データストア:** Valkey 9.1
- **コンテナ:** Docker Compose
- **ログ収集:** Fluent Bit 4.2
- **ロギング:** log/slog (構造化ログ)
- **RADIUS:** [layeh.com/radius](https://pkg.go.dev/layeh.com/radius)
- **EAP-AKA:** [go-eapaka](https://github.com/oyaguma3/go-eapaka)
- **Circuit Breaker:** sony/gobreaker

## リポジトリ構成

```
aka-radius/
├── cmd/aka-radius/         # コマンド（サーバー auth・acct・admin の振り分けと、運用のコマンド client・sources・pseudonym-key・reauth・cui-key・cui・admin-cert・fingerprint・healthcheck）
├── internal/
│   ├── auth/               # RADIUS 認証サーバー（サブコマンド auth。auth/source が取得先の登録簿とクライアント）
│   ├── acct/               # RADIUS 課金サーバー（サブコマンド acct）
│   ├── admin/              # 管理API（サブコマンド admin）
│   ├── radiussrv/          # auth と acct に共通の RADIUS の受け口（待ち受け、共有シークレット、Message-Authenticator、Proxy-State、Status-Server、重複応答のキャッシュ・要求の期限・同時処理の上限）
│   ├── subscriber/         # 加入者（状態・取得先・ルール）の Valkey 上のデータとルールの評価（auth と admin で共通）
│   ├── sessions/           # セッションと、IMSI・テナントごとの索引（auth・acct・admin で共通）
│   ├── usage/              # 利用の集計（IMSI・テナント・日ごと）のキー、認証の成功（フル認証と高速再認証を別に）の足し込み、取り出し
│   ├── pseudonym/          # 仮名（IMSI を鍵で暗号化した ID）を作る・戻す、鍵のファイルの読み込み、高速再認証の文脈の鍵を包む（auth と acct で共通）
│   ├── reauth/             # 高速再認証の文脈（再認証 ID から引く鍵とカウンター）の Valkey 上のデータ（auth と admin で共通）
│   ├── cui/                # Chargeable-User-Identity の回転の値を作る・戻す、鍵のファイルの読み込み（auth・acct・admin で共通）
│   ├── clients/            # RADIUS クライアント（共有シークレットと刻印を信頼する印）の Valkey 上のデータ
│   ├── audit/              # 監査ログ（Valkey の Stream と日ごとのファイル。admin とコマンドで共通）
│   ├── health/             # ループバックの healthcheck の口（auth・acct・admin で共通）
│   ├── envconf/            # 環境変数の読み込み（Valkey・ログ・healthcheck・監査ログの共通の設定）
│   ├── logging/            # ログ設定
│   └── valkey/             # Valkey クライアント
├── configs/
│   └── fluent-bit/         # Fluent Bit 設定 (YAML)
├── deployments/
│   ├── docker-compose.yml  # Docker Compose 定義
│   ├── docker-compose.aka-av.yml  # aka-vecgen との共有ネットワーク用オーバーレイ
│   ├── .env.example        # 環境変数テンプレート
│   ├── sources/            # 取得先の登録簿と証明書の配置先（例の sources.example.json のほかは .gitignore 対象）
│   ├── pseudonym/          # 仮名の鍵のファイル keys の配置先（使う設定にするときに作る。中身は .gitignore 対象）
│   ├── cui/                # CUI の鍵のファイル keys の配置先（回転の値を返すときに作る。中身は .gitignore 対象）
│   ├── certs/              # 管理API のサーバー証明書の配置先（certs/admin/。中身は .gitignore 対象）
│   ├── secrets/            # 管理クライアントのピンのファイル（作業で作る。.gitignore 対象）
│   ├── audit/              # 監査ログの日ごとのファイル（admin が書く。.gitignore 対象）
│   └── lnav_formats/       # lnav ログフォーマット定義
├── scripts/                # Valkey のバックアップと戻し（運用ガイドの 10 章）
├── docs/                   # 運用ガイド、MVP の設計概要、D-文書、OpenAPI
├── Dockerfile              # イメージ aka-radius
└── go.mod
```

## セットアップ

### 前提条件

- Docker & Docker Compose
- Go 1.27.5 (ローカル開発時)

### 起動手順

```bash
# リポジトリをクローン
git clone https://github.com/oyaguma3/aka-radius.git
cd aka-radius

# 環境変数を設定
cd deployments
cp .env.example .env
# .env を編集して各値を設定

# 取得先の登録簿を用意（下の「取得先の登録簿」を参照）
cp sources/sources.example.json sources/sources.json

# 管理クライアントのピン、管理API のサーバー証明書、監査ログのディレクトリ（下の「管理API」を参照）。
# ピンのファイルは admin のコンテナを一度でも動かす前に作る（ないと Docker が同じ名前のディレクトリを作ってしまう）
mkdir -p certs/admin secrets audit
echo "provisioner=<aka-provisioner のクライアント証明書のフィンガープリント>" > secrets/admin-clients
docker compose build
docker compose run --rm --no-deps -v ./certs/admin:/out admin admin-cert create -hosts aka-radius-admin,localhost,127.0.0.1 -out /out

# コンテナは UID 65532 で動くので、マウントするファイルとディレクトリをこの UID で読み書きできるようにする
sudo chown -R 65532:65532 sources certs/admin secrets/admin-clients audit

# Docker Compose を起動
docker compose up -d
```

`admin-cert create` で書き出すディレクトリ（`certs/admin`）は、先に UID 65532 で書けるようにしておくか、`openssl` で作ったサーバー証明書を置きます。

RADIUS（1812/1813/udp）と管理API（9444/tcp）は既定でループバックだけに公開します。本番の公開範囲は[運用ガイド](docs/operation-guide.md)の 8 章を参照してください。`RADIUS_FALLBACK_SECRET` は空のままにします。

### 主要な環境変数

compose の `.env` に書く変数です。アプリが読む環境変数（`RADIUS_VALKEY_HOST` など）は、compose がこれらから組み立てて渡します。

| 変数名 | 必須 | 説明 |
|---|---|---|
| `VALKEY_PASSWORD` | Yes | Valkey 接続パスワード（アプリには `RADIUS_VALKEY_PASSWORD` として渡す） |
| `RADIUS_FALLBACK_SECRET` | No | 予備の RADIUS 共有シークレット。設定すると、クライアント登録（送信元IP）のない送信元からのパケットもこの値で受け付ける。インターネットに公開する場合は空のままにする |
| `RADIUS_EAP_AKA_PRIME_NETWORK_NAME` | No | EAP-AKA' のネットワーク名 (デフォルト: `WLAN`) |
| `RADIUS_STAMP_VENDOR_ID`・`RADIUS_STAMP_VENDOR_TYPE` | No | テナントの刻印の Vendor-Specific の Vendor-Id と Vendor-Type (デフォルト: `32473` と `1`。エッジの設定と同じ値にする。auth・acct・admin) |
| `RADIUS_IDENTITY_ISSUE` | No | フル認証のときに端末に渡す次の ID。`none`（渡さない）・`pseudonym`（仮名だけ）・`reauth`（再認証 ID だけ。高速再認証）・`both` (デフォルト: `none`。auth。`none` 以外では鍵のファイル `deployments/pseudonym/keys` が要る) |
| `RADIUS_PSEUDONYM_MAX_AGE` | No | 仮名の期限 (デフォルト: `0` = 期限なし。鍵で戻せる仮名は、発行からの時間によらず受ける。時間（〜`87600h`）を決めると、過ぎた仮名を受けたときに永続 ID を求める。auth) |
| `RADIUS_REAUTH_MAX_COUNT`・`RADIUS_REAUTH_MAX_AGE` | No | 1 回のフル認証の後に続けて行える高速再認証の回数と、フル認証からの期限 (デフォルト: `32` と `24h`。どちらかを超えたらフル認証になる。auth) |
| `RADIUS_CUI` | No | Access-Accept に Chargeable-User-Identity（CUI）を返す条件。`off`（返さない）・`requested`（Access-Request に CUI が付いていたときだけ）・`always`（求められていなくても返す） (デフォルト: `requested`。auth。回転か固定かは加入者ごとの設定。回転の値を返すには鍵のファイル `deployments/cui/keys` が要る。なくても起動する) |
| `RADIUS_CUI_PERIOD` | No | 回転の CUI の値が変わる間隔 (デフォルト: `24h`。`2h`〜`744h` で 1 時間の倍数。区切りは日本時間にそろえる。auth と admin に同じ値を渡す) |
| `RADIUS_REQUEST_TIMEOUT` | No | 要求 1 つの処理の期限 (デフォルト: `4s`。auth・acct) |
| `RADIUS_MAX_INFLIGHT` | No | 同時に処理する要求の上限 (デフォルト: `256`。超えた要求は応えずに捨てる。auth・acct) |
| `RADIUS_LOG_LEVEL` | No | ログレベル (`DEBUG` / `INFO` / `WARN` / `ERROR`、デフォルト: `INFO`) |
| `RADIUS_LOG_MASK_IMSI` | No | ログの IMSI をマスクするか (デフォルト: `false`。MVP の決定事項 26) |
| `RADIUS_UDP_BIND` | No | RADIUS の 1812/udp・1813/udp を公開するアドレス (デフォルト: `127.0.0.1`。本番はサービス用の WireGuard のアドレス) |
| `RADIUS_ADMIN_BIND` | No | 管理API の 9444/tcp を公開するアドレス (デフォルト: `127.0.0.1`) |
| `RADIUS_ADMIN_NODE_NAME` | No | 管理API の `/status` が返すノード名 |
| `RADIUS_AUDIT_MAX_LEN` | No | 監査ログを Valkey の Stream に保持する件数の上限（おおよそ。デフォルト: `10000`。`GET /audit-logs` で参照する） |
| `RADIUS_AUDIT_RETENTION_DAYS` | No | 監査ログの日ごとのファイル（`deployments/audit/`）を持つ日数（デフォルト: `14`） |
| `RADIUS_ADMIN_SHARED_NETWORK` | No | 同じホストの呼び出し側と共有する Docker ネットワークの名前 (デフォルト: `aka-radius-admin`) |
| `RADIUS_VERSION` | No | イメージのタグと、起動ログの `build` に出すビルドの版 (デフォルト: `dev`) |
| `AKA_SHARED_NETWORK` | No | aka-vecgen の compose が作る共有ネットワークの名前（`docker-compose.aka-av.yml` 用。デフォルト: `aka-av`） |

詳細は `deployments/.env.example` を参照してください。仮名と高速再認証の 4 つの既定（`none`・`0`・`32`・`24h`）は、2026-12-06 に実機での確かめの後に決めた値です（設計概要 §17.1）。

コンテナの中のアプリが読む環境変数は次のとおりです（compose を使わずに動かす場合）。

| サブコマンド | 環境変数 |
|---|---|
| 共通（auth・acct・admin） | `RADIUS_VALKEY_HOST`（既定 `valkey`）、`RADIUS_VALKEY_PORT`（既定 `6379`）、`RADIUS_VALKEY_PASSWORD`（必須）、`RADIUS_LOG_LEVEL`、`RADIUS_LOG_MASK_IMSI`、`RADIUS_HEALTH_ADDR`（healthcheck の口。既定 `127.0.0.1:9090`） |
| auth | `RADIUS_AUTH_LISTEN_ADDR`（既定 `:1812`）、`RADIUS_FALLBACK_SECRET`、`RADIUS_EAP_AKA_PRIME_NETWORK_NAME`（既定 `WLAN`。EAP-AKA' の `anId` と AT_KDF_INPUT）、`RADIUS_SOURCES_FILE`（既定 `/etc/aka-radius/sources/sources.json`）、`RADIUS_STAMP_VENDOR_ID`・`RADIUS_STAMP_VENDOR_TYPE`、`RADIUS_REQUEST_TIMEOUT`、`RADIUS_MAX_INFLIGHT`、`RADIUS_IDENTITY_ISSUE`（既定 `none`）、`RADIUS_PSEUDONYM_KEYS_FILE`（仮名の鍵のファイル。既定 `/etc/aka-radius/pseudonym/keys`）、`RADIUS_PSEUDONYM_MAX_AGE`（既定 `0` = 期限なし）、`RADIUS_REAUTH_MAX_COUNT`（既定 `32`）、`RADIUS_REAUTH_MAX_AGE`（既定 `24h`）、`RADIUS_CUI`（既定 `requested`）、`RADIUS_CUI_PERIOD`（既定 `24h`）、`RADIUS_CUI_KEYS_FILE`（CUI の鍵のファイル。既定 `/etc/aka-radius/cui/keys`。なくても起動する） |
| acct | `RADIUS_ACCT_LISTEN_ADDR`（既定 `:1813`）、`RADIUS_FALLBACK_SECRET`、`RADIUS_REQUEST_TIMEOUT`、`RADIUS_MAX_INFLIGHT`、`RADIUS_STAMP_VENDOR_ID`・`RADIUS_STAMP_VENDOR_TYPE`、`RADIUS_PSEUDONYM_KEYS_FILE`（auth と同じ鍵のファイル。User-Name が仮名の Accounting の IMSI を決める。なくても起動する）、`RADIUS_CUI_KEYS_FILE`（auth と同じ CUI の鍵のファイル。回転の CUI から Accounting の IMSI を決める。なくても起動する） |
| admin | `RADIUS_ADMIN_LISTEN_ADDR`（既定 `:9444`）、`RADIUS_ADMIN_TLS_CERT`・`RADIUS_ADMIN_TLS_KEY`（既定 `/certs/server.pem`・`/certs/server.key`）、`RADIUS_ADMIN_CLIENTS_FILE`（既定 `/run/secrets/admin-clients`）、`RADIUS_ADMIN_NODE_NAME`、`RADIUS_AUDIT_DIR`（既定 `/var/lib/aka-radius/audit`）・`RADIUS_AUDIT_RETENTION_DAYS`・`RADIUS_AUDIT_MAX_LEN`、`RADIUS_SOURCES_FILE`（auth と同じ登録簿を読み取り専用で読む）、`RADIUS_STAMP_VENDOR_ID`・`RADIUS_STAMP_VENDOR_TYPE`（`/status` に出す）、`RADIUS_CUI_KEYS_FILE`・`RADIUS_CUI_PERIOD`（auth と同じ鍵のファイルと期間。加入者の今の回転の値を出し、値から加入者を引く。鍵のファイルはなくても起動する） |
| コマンド（client・admin-cert・reauth clear・cui decode） | 共通の Valkey の変数と、監査ログの `RADIUS_AUDIT_*`（admin のコンテナで動かせば compose の値を使う）。`cui decode` は `RADIUS_CUI_KEYS_FILE` も読む |
| コマンド（pseudonym-key check） | `RADIUS_PSEUDONYM_KEYS_FILE`（auth のコンテナで動かせば compose の値を使う。`-file` でも渡せる） |
| コマンド（cui-key check） | `RADIUS_CUI_KEYS_FILE`（auth のコンテナで動かせば compose の値を使う。`-file` でも渡せる） |

### 取得先の登録簿

auth は、加入者の `sub:{IMSI}` の `source_id` が指す取得先から、認証ベクターを 1 つずつ取ります（再同期のときはもう 1 つ）。取得先は `deployments/sources/sources.json` に並べます（設計概要 §7.1）。

| 項目 | 内容 |
|---|---|
| `id` | 取得先の ID（英小文字・数字・`-`、32 文字まで）。加入者の `source_id` が指す |
| `name` | 表示名（省略時は `id`） |
| `baseUrl` | `https://<ホスト>:<ポート>/nudm-ueau/v1`（平文の HTTP は使えない） |
| `clientCertFile`、`clientKeyFile` | aka-radius のクライアント証明書と秘密鍵（相対パスは登録簿のファイルのディレクトリから） |
| `serverCaFile` | 取得先のサーバー証明書を確かめる CA。aka-vecgen では、自己署名のサーバー証明書そのもの（`aka-vecgen av-cert` で表示）。ホスト名（SAN）も確かめる |
| `timeout` | 要求 1 回のタイムアウト（既定 `3s`。100ms〜30s）。再試行はしない |

- 知らない項目や形の誤りがあると、auth は起動しません。直したら `docker compose kill -s HUP auth admin` で読み直します。読み直す前に `docker compose run --rm --no-deps auth sources check` で確かめられます。取得先の鍵は UID 65532 で読めるようにします（`chmod 600` と `chown 65532`）。
- 遮断器、使用中の取得先の扱い、証明書の入れ替えは[運用ガイド](docs/operation-guide.md)の 3 章・7 章にあります。

aka-vecgen を取得先にする手順（同じホストの場合）:

```bash
cd deployments/sources

# 1. aka-radius のクライアント証明書と秘密鍵を、このノードで作る（鍵はノードの外に出さない）
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 825 \
  -subj /CN=aka-radius -addext extendedKeyUsage=clientAuth \
  -keyout vecgen-client.key -out vecgen-client.pem

# 2. 証明書（鍵ではない）を aka-vecgen に登録し、aka-vecgen の AV 用サーバー証明書をもらう（aka-vecgen の作業ディレクトリで）
#    docker compose exec -T aka-vecgen /aka-vecgen client add -name aka-radius -cert - < vecgen-client.pem
#    docker compose exec -T aka-vecgen /aka-vecgen av-cert > vecgen-av-server.pem

# 3. sources.json の baseUrl を https://aka-vecgen:8443/nudm-ueau/v1 にし、共有ネットワークに参加して起動する
cd ..
docker compose -f docker-compose.yml -f docker-compose.aka-av.yml up -d
```

### 加入者と認可

加入者は管理API（`/admin/v2/subscribers`）で登録します（MVP では aka-ossbss の画面から aka-provisioner を通して）。加入者は、状態（`active` / `inactive` / `terminated`）、認証ベクターの取得先（`sourceId`）、認可ポリシーのルール（`rules`）、Chargeable-User-Identity の返し方（`cui`。登録の後に `PATCH` で決める。下の「Chargeable-User-Identity（CUI）」）を持ちます。

```json
{"imsi":"440100123456789","state":"active","sourceId":"vecgen",
 "rules":[{"tenantId":42,"nasId":"*","ssids":["*"],"vlanId":100,"sessionTimeout":3600}]}
```

auth は、認証ベクターを取る前に、加入者の有無 → 状態 → テナントの刻印 → ルールの順に確かめ、どれかに当たれば取得先を呼ばずに拒否します。ルールの評価とログは[運用ガイド](docs/operation-guide.md)の 6 章にあります。

acct は Accounting の累計からの増分で、IMSI・テナント・日（日本時間）ごとの利用の集計を作ります（`GET /admin/v2/usage?date=YYYY-MM-DD`）。認証の成功は、フル認証（`authOk`）と高速再認証（`reauthOk`）を別に数えます。セッションは `GET /admin/v2/sessions?tenantId=…`（または `?imsi=…`）で取り出せます。

### 仮名と高速再認証

既定では使いません（`RADIUS_IDENTITY_ISSUE=none`）。使う設定にすると、auth はフル認証のたびに、次の仮名（IMSI を鍵で暗号化した ID）と再認証 ID を端末に渡し、次の認証で受けます（設計概要 §8.5・§8.6）。

- 仮名で始まった認証は、鍵で IMSI に戻してフル認証にします。「仮名 → IMSI」の対応表は持ちません（Valkey を戻しても、発行済みの仮名は読めます）。
- 仮名は、既定では時間の期限で断りません（`RADIUS_PSEUDONYM_MAX_AGE=0`）。鍵で戻せる仮名は、発行からの時間によらず受けます。仮名が読めなくなるのは、鍵の行を消したとき（と鍵を失ったとき）だけです。鍵は定期には入れ替えません（運用ガイド 13.3）。
- 再認証 ID で始まった認証は、Valkey に置いた文脈（前のフル認証から導いた鍵。IMSI ごとに 1 つ、1 回で使い切り）で高速再認証にします。取得先は呼びません。加入者の状態・刻印・ルールは毎回確かめ、加入者の状態・ルール・取得先を変えると文脈は消えます。
- 鍵のファイル `deployments/pseudonym/keys`（1 行に `<鍵の印 0〜15>=<64 桁の 16 進>`）を auth と acct が読みます。最後の行の鍵で発行し、ほかの行の鍵は読むだけに使います。鍵そのものなので git に入れず、Valkey のバックアップとは別に保管します。失うと、発行済みの仮名はすべて読めなくなります。

| コマンド | 内容 |
|---|---|
| `aka-radius pseudonym-key gen -indicator <0〜15>` | 鍵のファイルに足す 1 行（新しい鍵）を標準出力に書く。画面に出さず、ファイルに直接足す |
| `aka-radius pseudonym-key check [-file <パス>]` | 鍵のファイルを読み、鍵の数と発行に使う鍵の印を書く（鍵の値は書かない）。`SIGHUP` の前に確かめる |
| `aka-radius reauth clear -imsi <IMSI> [-operator <名前>]` | その加入者の高速再認証の文脈を消す（次の認証はフル認証になる）。admin のコンテナで動かす。管理API の `DELETE /subscribers/{imsi}/reauth` と同じ働きで、監査ログ（`subscriber.reauth.clear`）に残る |

```bash
cd deployments
# 鍵のファイルを作る（先に空のファイルを 600 で作り、鍵を画面に出さずに足す）
( umask 077; touch pseudonym/keys )
docker compose run --rm --no-deps -T auth pseudonym-key gen -indicator 1 >> pseudonym/keys
sudo chown 65532:65532 pseudonym/keys          # コンテナ（UID 65532）が読めるようにする
docker compose run --rm --no-deps -T auth pseudonym-key check

# .env に RADIUS_IDENTITY_ISSUE=both（または pseudonym・reauth）を書いて、auth と acct を作り直す
docker compose up -d --force-recreate auth acct
```

- 次の ID を渡す設定（`none` 以外）で鍵のファイルがないと、auth は起動しません（`PSEUDONYM_KEYS_LOAD_ERR`）。acct は、鍵のファイルがなくても起動します。
- 鍵を足した・消したときは `docker compose kill -s HUP auth acct` で両方に読み直させます（読めない・形が違うときは前の鍵のまま続けます）。
- 加入者 1 人だけ次の認証をフル認証にしたいときは、`docker compose exec admin aka-radius reauth clear -imsi <IMSI> -operator <操作した人>` で文脈を消します（状態は変わりません。文脈がなくても成功で終わります）。
- 鍵の入れ替え、保管、止め方、加入者を止めたときの効き方、読めない仮名を受けたときの端末の動き、ログの見方は[運用ガイド](docs/operation-guide.md)の 13 章にあります。

### Chargeable-User-Identity（CUI）

auth は、Access-Accept に Chargeable-User-Identity（RFC 4372）を返します（設計概要 §8.7）。返す条件は `RADIUS_CUI`（既定 `requested` = Access-Request に CUI が付いていたときだけ）、値は加入者ごとの設定 `cui` で決まります。

- `rotate`（既定。設定をしていない加入者もこれ）: 期間（`RADIUS_CUI_PERIOD`、既定 24 時間）ごとに変わる 23 文字の値（先頭が `~`）を、CUI の鍵から作ります。テナントと Operator-Name（RFC 5580）の組ごとに別の値になります。「値 → IMSI」の対応表は持たず、鍵で戻します。
- `fixed`: 決めた値（1〜64 文字。英数字と `.` `_` `-` `@`）をそのまま返します。鍵は要りません。値は AP と Accounting に流れるので、秘密を入れません。設定は `PATCH /admin/v2/subscribers/{imsi}` の `{"cui":{"mode":"fixed","value":"alice@example.com"}}`（回転に戻すのは `{"cui":{"mode":"rotate"}}`）。
- 鍵のファイル `deployments/cui/keys`（形は仮名の鍵のファイルと同じ。別のファイル）を auth・acct・admin が読みます。**なくても起動します**（回転の加入者には CUI を返さず、固定の加入者には返します）。鍵そのものなので git に入れず、Valkey のバックアップとは別に保管します。失うと、それまでの回転の値から加入者を調べられなくなります。
- 値から加入者を調べるのは、管理API の `GET /admin/v2/cui/lookup?cui=…[&operatorName=…]` か、下のコマンド `cui decode` です。

| コマンド | 内容 |
|---|---|
| `aka-radius cui-key gen -indicator <0〜15>` | CUI の鍵のファイルに足す 1 行（新しい鍵）を標準出力に書く。画面に出さず、ファイルに直接足す |
| `aka-radius cui-key check [-file <パス>]` | CUI の鍵のファイルを読み、鍵の数と値を作るのに使う鍵の印を書く（鍵の値は書かない）。`SIGHUP` の前に確かめる |
| `aka-radius cui decode -cui <値> -operator <名前> -reason <理由> [-operator-name <Operator-Name>]` | CUI の値から加入者を引く（回転の値は IMSI・期間・範囲、固定の値は今その値を持つ加入者）。admin のコンテナで動かす。操作者と理由が必須で、監査ログ（`cui.decode`）に残る |

```bash
cd deployments
# CUI の鍵のファイルを作る（先に空のファイルを 600 で作り、鍵を画面に出さずに足す）
mkdir -p cui
( umask 077; touch cui/keys )
docker compose run --rm --no-deps -T auth cui-key gen -indicator 1 >> cui/keys
sudo chown 65532:65532 cui/keys                # コンテナ（UID 65532）が読めるようにする
docker compose run --rm --no-deps -T auth cui-key check

# auth・acct・admin に読ませる（SIGHUP。後の up -d は「手で止めた」の印を消すため）
docker compose kill -s HUP auth acct admin
docker compose up -d auth acct admin
```

- 鍵を足すと、その時から回転の値が全部変わります。前の鍵の行は、前の値を戻すために残します（13 か月は消しません）。
- 設定、加入者ごとの設定、値から加入者を調べる手順、鍵の保管、Accounting、ログの見方は[運用ガイド](docs/operation-guide.md)の 14 章にあります。

### RADIUS クライアント

RADIUS クライアント（エッジのトンネルの IP、名前、共有シークレット、「刻印を信頼する」の印）は、admin のコンテナのコマンドで管理します（設計概要 §12）。エッジを足すときに、WireGuard のピアの設定と一緒に行います。auth・acct はパケットのたびに Valkey を引くので、変更はすぐに効きます（読み直しは要りません）。

```bash
# 共有シークレットをランダムに作って登録する（表示されたシークレットをエッジに設定する。もう一度は表示しない）
docker compose exec admin aka-radius client add -ip 10.10.0.11 -name edge-01 -trust-stamp true -generate
# 決めてあるシークレットを使うときは、標準入力の 1 行で渡す（引数に書かない）
docker compose exec -T admin aka-radius client add -ip 10.10.0.12 -name edge-02 -trust-stamp true < secret.txt

docker compose exec admin aka-radius client list
docker compose exec admin aka-radius client update -ip 10.10.0.11 -generate        # シークレットの作り直し
docker compose exec admin aka-radius client update -ip 10.10.0.11 -trust-stamp false
docker compose exec admin aka-radius client remove -ip 10.10.0.11
```

- `-trust-stamp` は必須です。エッジは `true` にします（`false` のクライアントの刻印は使いません）。
- 共有シークレットは、空白と制御文字を除く ASCII で 16〜128 文字です。
- 操作は監査ログ（管理クライアント `cli`、操作者は `-operator`。既定 `cli`）に残します。共有シークレットは残しません。
- 管理API は読み出しだけです（`GET /admin/v2/clients`。共有シークレットは返しません）。

### 管理API

aka-provisioner から加入者を操作する API です（設計概要 §11）。admin は次の 2 つのファイルがないと起動しません。

- サーバー証明書 `deployments/certs/admin/server.pem`・`server.key`。`admin-cert create` で自己署名のものを作れます（上の「起動手順」）。今の証明書は `docker compose exec admin aka-radius admin-cert` で表示します（フィンガープリントを含む）。
- 管理クライアントのピン `deployments/secrets/admin-clients`。1 行に `識別名=クライアント証明書の SHA-256 のフィンガープリント` を書きます（`#` で始まる行は注釈。コロン区切り・大文字のままでよい）。証明書を入れ替える間は、同じ識別名に新旧の 2 行を書けます。フィンガープリントは `aka-radius fingerprint < client.pem` か `openssl x509 -in client.pem -noout -fingerprint -sha256` で確かめます。

どちらも、直したら `docker compose kill -s HUP admin` で読み直します（読めない・形が違うときは前のまま続け、ログに `ADMIN_CLIENTS_RELOAD_ERR`・`SERVER_CERT_RELOAD_ERR` を出します）。ピンのファイルはファイルごとマウントしているので、その場で書き換えます（`mv` で置き換えると、コンテナは古いファイルを見続けます。置き換えたときは `docker compose up -d --force-recreate admin`）。

同じホストで動かす呼び出し側は、共有の Docker ネットワーク（既定名 `aka-radius-admin`）に参加して `https://aka-radius-admin:9444` で接続します（サーバー証明書の SAN に `DNS:aka-radius-admin` を入れます）。

監査ログは、Valkey の Stream（`GET /admin/v2/audit-logs`）と、日ごとのファイル `deployments/audit/audit-YYYYMMDD.jsonl`（日付は日本時間。前の日までのファイルは gzip で圧縮し、14 日で消す）に書きます。ファイルは監視用の PC が取りに行きます。

各コンテナの healthcheck は、ループバックの口（`127.0.0.1:9090`。Valkey に届くか）を `aka-radius healthcheck` で確かめます。

API 仕様は [docs/openapi/admin-api.yaml](docs/openapi/admin-api.yaml)（2.2.0、`/admin/v2`）を参照してください。2.1.0 は、2.0.0 に高速再認証のための口と項目（`DELETE /subscribers/{imsi}/reauth`、`/status` の `reauthContextCount`、`/usage` の `reauthOk`）を足した版、2.2.0 は、CUI のための口と項目（加入者の `cui`、`GET /cui/lookup`、セッションの `cui`・`operatorName`、`/status` の `cuiKeyCount`）を足した版で、どちらも前の版の呼び出し側はそのまま動きます。本PoC の Provisioning API（`/admin/v1`）は段階 2-3 でなくしました（OpenAPI は段階 2-6 で廃止しました。管理API の方針は D-13 管理API 詳細設計書）。

## テスト実行

```bash
# 全パッケージのテストを実行
make test

# データ競合の検出付きで実行（CI と同じ。CGO_ENABLED=1 が必要）
make test-race

# カバレッジ付きで実行
make test-cover

# 特定のパッケージのみ
go test ./internal/auth/...
```

## ドキュメント

| 文書 | 内容 |
|---|---|
| [運用ガイド](docs/operation-guide.md) | 導入、aka-vecgen とつなぐ、エッジ、管理API、加入者と認可、証明書、公開範囲、ログと監査ログ、バックアップ、障害時の確かめ、仮名と高速再認証（鍵のファイル、入れ替え、止め方）、Chargeable-User-Identity（設定、鍵のファイル、値から加入者を調べる） |
| [設計概要](docs/design-overview.md) | MVP の決定事項と、段階 2 の各手順・仮名と高速再認証・Chargeable-User-Identity で決めたことの記録 |
| [ドキュメント一覧](docs/aka-radius_ドキュメント一覧_r77.md) | D-文書（設計・ログ・エラー処理・インフラ・各サーバーの詳細設計など）と、廃止した文書 |
| [管理API（OpenAPI）](docs/openapi/admin-api.yaml) | 管理API 2.2.0 |

## ライセンス

[MIT License](LICENSE)
