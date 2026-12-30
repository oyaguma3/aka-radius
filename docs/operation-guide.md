# 運用ガイド

- 対象: aka-radius を MVP セットのデータ面の VPS で動かす人。
- 関連: [README](../README.md)（起動と基本操作、コマンドと設定の一覧）、[設計概要](design-overview.md)（決定事項と段階の記録）、[管理API](openapi/admin-api.yaml)、[認証ベクターAPI の契約](https://github.com/oyaguma3/aka-mvpset/blob/main/docs/av-api-contract.md)（aka-mvpset）、aka-vecgen の[運用ガイド](https://github.com/oyaguma3/aka-vecgen/blob/main/docs/operation-guide.md)。細かい仕様は D-文書（[ドキュメント一覧](aka-radius_ドキュメント一覧_r77.md)）にある。

## 1. 構成と置き場所

`deployments/` で `docker compose` を使い、5 つのコンテナを動かす。auth・acct・admin は同じイメージ `aka-radius` をサブコマンドを変えて動かす（distroless、UID 65532）。

| コンテナ | 内容 |
|---|---|
| `auth` | RADIUS 認証（EAP-AKA / EAP-AKA'）。認証ベクターを取得先（aka-vecgen）から mTLS で取る。設定すれば、仮名と高速再認証を使う（13 章）。Access-Accept に Chargeable-User-Identity を返す（14 章） |
| `acct` | RADIUS Accounting。利用の集計、セッションの索引の掃除 |
| `admin` | 管理API（aka-provisioner から）と、運用のコマンド（`docker compose exec admin aka-radius …`） |
| `valkey` | データの保存先（加入者、RADIUS クライアント、EAP の会話、セッション、利用の集計、高速再認証の文脈、監査ログの Stream）。AOF は 1 秒ごとに同期する |
| `fluent-bit` | ログをアプリごとのファイル（`logs_on_host/`）に書く。aka-vecgen のログも受ける |

| 口 | ポート | つなぐ相手 | 認証 |
|---|---|---|---|
| 認証 | 1812/udp | エッジ（サービス用の WireGuard のトンネルの IP） | RADIUS クライアントごとの共有シークレット、Message-Authenticator 必須 |
| Accounting | 1813/udp | 同上 | 共有シークレット |
| 管理API | 9444/tcp | aka-provisioner（管理面。サービス用の WireGuard を通す） | mTLS。管理クライアントのピン（ファイル） |
| healthcheck | `127.0.0.1:9090`（各コンテナの中） | コンテナの中だけ | なし（Valkey に届くか） |
| 取得先 | auth から aka-vecgen の 8443 | 同じ VPS の共有の Docker ネットワーク `aka-av` | mTLS（取得先ごとのクライアント証明書） |

```
[エッジ（radsecproxy）] ──RADIUS（WireGuard）──> 1812/1813 ┐
                                                           ├ auth・acct ── Valkey
[aka-provisioner] ──mTLS（WireGuard）──────────> 9444 ── admin ┘
auth ──mTLS（aka-av）──> aka-vecgen 8443
[運用者] ──SSH（運用用の WireGuard と踏み台）──> コマンド（RADIUS クライアント、証明書、登録簿の確かめ）
```

ノードの上に置くもの（`deployments/` の下）:

| ファイル | 内容 | 持ち主と権限 |
|---|---|---|
| `.env` | Valkey のパスワードと設定 | 運用者、600 |
| `sources/` | 取得先の登録簿 `sources.json` と、取得先ごとのクライアント証明書・鍵・サーバーの CA（3 章） | UID 65532。鍵は 600 |
| `pseudonym/keys` | 仮名の鍵のファイル（13 章）。仮名か高速再認証を使う設定にするときだけ作る | UID 65532、600 |
| `cui/keys` | Chargeable-User-Identity（CUI）の鍵のファイル（14 章）。回転の値を返すときに作る（なくても起動する） | UID 65532、600 |
| `certs/admin/` | 管理API のサーバー証明書 `server.pem`・`server.key`（7 章） | UID 65532。鍵は 600 |
| `secrets/admin-clients` | 管理クライアントのピン（5 章）。Docker の secrets で渡す | UID 65532、600 |
| `audit/` | 監査ログの日ごとのファイル（9.2） | UID 65532 |
| `logs_on_host/` | アプリごとのログのファイル（9.1） | root（Fluent Bit が書く） |
| ボリューム `<プロジェクト名>_valkey_data` | Valkey のデータ（AOF とスナップショット） | — |

## 2. 導入

ホストに要るのは Docker Engine と compose プラグインだけである（Debian 13 を主に想定する）。手順は README の「起動手順」と同じで、ここでは注意する点を書く。

1. `.env` を作り、`VALKEY_PASSWORD` を長い乱数にする（`openssl rand -hex 24` など）。`RADIUS_FALLBACK_SECRET` は空のままにする（8 章）。
2. 取得先の登録簿を用意する（3 章）。
3. 管理クライアントのピンのファイルを作る（5 章）。**admin のコンテナを一度でも動かす前に作る**（ないと Docker が同じ名前のディレクトリを作る。できてしまったら、そのディレクトリを消してからファイルを作る）。
4. 管理API のサーバー証明書を作る（7.1）。SAN には、aka-provisioner がつなぐ名前か WireGuard のアドレスを入れる。
5. `sources/`・`certs/admin/`・`secrets/admin-clients`・`audit/` を UID 65532 で読み書きできるようにする（`sudo chown -R 65532:65532 …`。鍵とピンは 600）。
6. 公開先を決める（8 章。`.env` の `RADIUS_UDP_BIND`・`RADIUS_ADMIN_BIND`）。
7. `docker compose up -d` で起動し、`docker compose ps` で auth・acct・admin が healthy になることを確かめる。
8. RADIUS クライアント（エッジ）を登録する（4 章）。

仮名と高速再認証は既定で使わない（`RADIUS_IDENTITY_ISSUE` の既定は `none`）。使わないあいだは、鍵のファイル `pseudonym/keys` を作らなくてよい。使い始める手順は 13 章。

Chargeable-User-Identity（CUI）は、既定で「NAS が求めたら返す」設定（`RADIUS_CUI` の既定は `requested`）だが、鍵のファイル `cui/keys` を作るまでは、加入者ごとに固定の値を決めた加入者にしか返さない。鍵のファイルはなくても起動する。使い始める手順は 14 章。

次のどれかに当たると起動しない（ログの `event_id`。終了して、compose の `restart` で起動し直す）。

| `event_id` | コンテナ | 原因 | 直し方 |
|---|---|---|---|
| `SOURCES_LOAD_ERR` | auth・admin | 登録簿が読めない、形が違う、証明書と鍵の組が合わない（auth） | `docker compose run --rm --no-deps auth sources check` で確かめる（3 章） |
| `PSEUDONYM_KEYS_LOAD_ERR` | auth | 仮名か再認証 ID を渡す設定（`RADIUS_IDENTITY_ISSUE` が `none` 以外）なのに鍵のファイルがない。または、鍵のファイルはあるが読めない（持ち主と権限）・形が違う（`none` でも） | 13.2。`docker compose run --rm --no-deps -T auth pseudonym-key check` で確かめる |
| `CUI_KEYS_LOAD_ERR` | auth・admin | CUI の鍵のファイルはあるが読めない（持ち主と権限）・形が違う（行の形、同じ鍵の印が 2 行）。ファイルがない・鍵が 1 行もない（空、注釈だけ）ときは、鍵なしで起動する（`CUI_KEYS_NONE`） | 14.2。`docker compose run --rm --no-deps -T auth cui-key check` で確かめる |
| `ADMIN_CLIENTS_LOAD_ERR` | admin | ピンのファイルがない・読めない・形が違う・1 つもない | 5 章 |
| `SERVER_CERT_LOAD_ERR` | admin | 管理API のサーバー証明書か鍵が読めない、組が合わない | 7.1 |
| `AUDIT_DIR_ERR` | admin | `audit/` に UID 65532 で書けない | 持ち主と権限を直す |
| `VALKEY_CONN_ERR` など | すべて | Valkey に届かない、パスワードが違う | `docker compose logs valkey` を見る |
| `SYS_LISTEN_ERR` | すべて | ポートが使われている | 同じポートを使うほかのものを止める |
| 設定の誤り（`error` だけ） | すべて | 環境変数の値の形が違う | ログの `error` を見る |

## 3. aka-vecgen とつなぐ

auth は、加入者の `sourceId` が指す取得先から認証ベクターを 1 つずつ取る。取得先は登録簿 `sources/sources.json` に並べる（項目は README の「取得先の登録簿」）。同じ VPS の aka-vecgen には、共有の Docker ネットワーク `aka-av` で `https://aka-vecgen:8443/nudm-ueau/v1` につなぐ。

1. aka-radius のクライアント証明書と鍵を、このノードで作る（鍵はノードの外に出さない）。手順は README の「取得先の登録簿」。
2. 証明書（鍵ではない）を aka-vecgen に AV クライアントとして登録する（aka-vecgen の `client add`）。aka-vecgen の AV 用サーバー証明書（`av-cert`）をもらい、`sources/` に `serverCaFile` として置く。
3. `sources.json` を書く。
4. `docker compose run --rm --no-deps auth sources check` で確かめる。形、証明書と鍵の組、期限（30 日より近ければ警告）、各取得先へ TLS でつながり HTTP の応答が返るか、を見る。`connection: FAIL` なら、aka-vecgen に登録していない証明書か、サーバーの CA の取り違え、名前（SAN）の不一致、共有ネットワークに入っていない、のどれかである。
5. aka-radius を共有ネットワークに入れて起動する（`docker-compose.aka-av.yml` を重ねる。`.env` の `COMPOSE_FILE=docker-compose.yml:docker-compose.aka-av.yml` にすると素の `docker compose` でも重なる）。共有ネットワークは aka-vecgen の compose が作るので、aka-vecgen を先に起動する。

- `GET /admin/v2/sources` の `clientCertificate.fingerprint` を、aka-vecgen の AV クライアントのフィンガープリントと突き合わせられる。
- 登録簿を直したら `docker compose kill -s HUP auth admin` で読み直す（ログの `SOURCES_RELOADED`）。読めない・形が違うときは前の登録簿のまま続ける（`SOURCES_RELOAD_ERR`）。
- `docker compose kill -s HUP` を送ったコンテナには Docker が「手で止めた」の印を付けるので、ホストを再起動すると `unless-stopped` でも起き上がらない（aka-mvpset の段階 5 の T5-15）。送った後に `docker compose up -d auth admin`（送ったサービス）を一度流して印を消す（動いているコンテナは作り直されない）。aka-mvpset の配置では、起動のときに `aka-compose-up.service` が起こし直す。この後の章の `SIGHUP` も同じ。
- 加入者が指している取得先（`/status` の `sources[].subscriberCount` が 0 でない）を消す読み直しは断る（`SOURCES_RELOAD_ERR`）。先に加入者の `sourceId` を変えるか、加入者を消す。
- 取得先ごとに遮断器を持つ。一時的な誤り（タイムアウト、5xx、契約に合わない応答）が 5 回続くと開き、30 秒で半開きにして 3 回通し、成功すれば閉じる。加入者がいない・止めてあるなどの拒否（403）は数えない。状態は `/status`・`/sources` の `circuitBreaker` に出る（auth が状態の変わったときと 30 秒ごとに報告する。`reportedAt` が 1 分より古ければ auth が止まっているか、Valkey に書けていない）。
- 要求 1 回のタイムアウトは取得先ごとに `timeout`（既定 3 秒）で、再試行はしない。EAP の会話全体の期限は `RADIUS_REQUEST_TIMEOUT`（既定 4 秒）。

## 4. エッジ（RADIUS クライアント）

RADIUS クライアントは、エッジのトンネルの IP ごとに、admin のコンテナのコマンドで登録する。エッジを足すときに、WireGuard のピアの設定と一緒に行う。auth・acct はパケットのたびに Valkey を引くので、変更はすぐに効く。

```bash
docker compose exec admin aka-radius client add -ip 10.10.0.11 -name edge-01 -trust-stamp true -generate
```

- `-trust-stamp` は必須で、エッジは `true` にする。`true` のクライアントが付けたテナントの刻印（Vendor-Specific 32473/1）だけを使う。`false` のクライアントの刻印は付いていないものとして扱うので、認証は通らない（MVP の加入者のルールはテナントが必須のため）。
- 共有シークレットは、`-generate` で作って 1 回だけ表示するか、標準入力の 1 行で渡す（引数に書かない）。16〜128 文字（空白と制御文字を除く ASCII）。エッジの radsecproxy の `server` のブロックに同じ値を書く。
- 作り直しは `client update -ip … -generate`。エッジの側と同時に変える（変える間、そのエッジからの要求は通らない）。
- 一覧は `client list`（共有シークレットは出さない）か `GET /admin/v2/clients`。消すのは `client remove -ip …`。
- 操作は監査ログに残る（管理クライアント `cli`、操作者は `-operator`、既定 `cli`）。
- 刻印の Vendor-Id・Vendor-Type（`RADIUS_STAMP_VENDOR_ID`・`RADIUS_STAMP_VENDOR_TYPE`）は、エッジの設定と同じにする。起動のログと `/status` で確かめられる。

## 5. 管理API と aka-provisioner

管理API は aka-provisioner だけが使う（加入者の登録・変更・状態、加入者の CUI の返し方と、CUI の値から加入者を引くこと（14 章）、セッションと利用の集計の取り出し、RADIUS クライアントと取得先の読み出し、監査ログ）。

### 5.1 管理クライアントを登録する

ピンのファイル `secrets/admin-clients` に、1 行に 1 つ、`識別名=クライアント証明書の SHA-256 のフィンガープリント` を書く。

```
# aka-provisioner（管理面の VPS）
provisioner=0123…cdef
```

- フィンガープリントは `docker compose exec -T admin aka-radius fingerprint < client.pem` か `openssl x509 -in client.pem -noout -fingerprint -sha256`（コロン区切り・大文字のままでよい）。
- 識別名は監査ログの `mgmtClient` に残る。
- 1 つもないファイルでは admin は起動しない（読み直しでは前のまま続ける）。
- 直したら `docker compose kill -s HUP admin` で読み直す（ログの `ADMIN_CLIENTS_RELOADED`、`/status` の `adminClients`・`adminClientsLoadedAt`）。ファイルはファイルごとマウントしているので、その場で書き換える。`mv` で置き換えたときは `docker compose up -d --force-recreate admin`。
- 登録していない証明書の接続は TLS のハンドシェイクで断り、ログに `ADMIN_CLIENT_REJECTED`（`fingerprint`・`src_ip`）を出す。登録の誤りは、この `fingerprint` と比べて確かめる。

### 5.2 管理クライアントの証明書を入れ替える

同じ識別名に新旧 2 行を書いて読み直し、aka-provisioner を新しい証明書に替えてから、古い行を消して読み直す。

### 5.3 同じホストで試すとき

本番の aka-provisioner は別の VPS から WireGuard でつなぐ。同じホストで試すときは、aka-provisioner を共有の Docker ネットワーク `aka-radius-admin`（`RADIUS_ADMIN_SHARED_NETWORK`）に入れ、`https://aka-radius-admin:9444/admin/v2` でつなぐ（サーバー証明書の SAN に `DNS:aka-radius-admin`）。

## 6. 加入者と認可

加入者は aka-ossbss の画面から aka-provisioner を通して管理API で登録する。加入者は、状態、認証ベクターの取得先（`sourceId`）、認可ポリシーのルール（`rules`、1〜32 件）、Chargeable-User-Identity の返し方（`cui`。14.3）を持つ。鍵は持たない（取得先が持つ）。

### 6.1 状態

| 状態 | 認証 | 変更 | 物理削除 |
|---|---|---|---|
| `active` | 通す | できる | できない（先に `inactive` にする） |
| `inactive` | 断る（`AUTH_SUBSCRIBER_INACTIVE`） | できる | できる |
| `terminated` | 断る（`AUTH_SUBSCRIBER_TERMINATED`） | できない（`POST …/reinstate` で `inactive` に戻す。理由が必須） | できる |

規則は aka-vecgen と同じ。aka-vecgen 側の状態とは別に持つ（どちらかで止めればフル認証は通らない）。

- 高速再認証を使う設定（13 章）では、高速再認証は取得先を呼ばないので、**aka-vecgen の側だけで止めても、高速再認証の文脈が残っているあいだ（既定で、フル認証から最長 24 時間・32 回）は高速再認証で通る**。すぐに止めたいときは aka-radius の側の状態も変える（状態を変えると、その加入者の文脈は消える。13.6）。

### 6.2 ルールの評価

auth は最初の要求（IMSI が分かった時点）で、認証ベクターを取る前に次の順に確かめ、どれかに当たれば取得先を呼ばずに拒否する。Access-Accept の前に状態だけもう一度確かめる。仮名で始まった認証は、仮名を IMSI に戻してから同じ順に確かめる。高速再認証（再認証 ID で始まった認証）でも、文脈の IMSI で同じ順に確かめる（13 章）。

1. 加入者がいる（`AUTH_SUBSCRIBER_NOT_FOUND`）
2. 状態が `active`（`AUTH_SUBSCRIBER_INACTIVE`・`AUTH_SUBSCRIBER_TERMINATED`）
3. テナントの刻印が 1 つだけあり、10 進の 1 以上の数（`AUTH_STAMP_MISSING`・`AUTH_STAMP_MULTIPLE`・`AUTH_STAMP_INVALID`）
4. テナント・NAS-Identifier・SSID がすべて一致するルールがある（`AUTH_POLICY_DENIED`）。上から順に見て、最初に一致したルールを使う。一致しなければ拒否する

| ルールの項目 | 内容 |
|---|---|
| `tenantId` | テナント（刻印の値）。必須 |
| `nasId` | NAS-Identifier（253 バイトまで）。`*` はどれでも |
| `ssids` | SSID（Called-Station-Id の `:` の後。32 バイト・32 個まで）。`["*"]` はどれでも（ほかの SSID と混ぜられない） |
| `vlanId` | 一致したときに Access-Accept で返す VLAN（1〜4094。Tunnel-Type・Tunnel-Medium-Type・Tunnel-Private-Group-Id）。省くと返さない |
| `sessionTimeout` | Access-Accept の Session-Timeout（1〜86400 秒）。省くと返さない |

例（テナント 42 の SSID `corp` では VLAN 100、それ以外の SSID では VLAN 200）:

```json
[{"tenantId":42,"nasId":"*","ssids":["corp"],"vlanId":100},
 {"tenantId":42,"nasId":"*","ssids":["*"],"vlanId":200}]
```

- IMSI と鍵の導出には、RADIUS の User-Name ではなく EAP の Identity（EAP-Response/Identity と AT_IDENTITY）を使う（違えば `EAP_IDENTITY_MISMATCH`）。
- 方式と ID の種類は Identity の先頭の文字で決まる（EAP-AKA は永続 ID `0`・仮名 `2`・再認証 ID `4`、EAP-AKA' は永続 ID `6`・仮名 `7`・再認証 ID `8`）。仮名と再認証 ID は、13 章の設定にしたときに auth が端末に渡す。EAP-AKA' のネットワーク名は全体で 1 つ（`RADIUS_EAP_AKA_PRIME_NETWORK_NAME`、既定 `WLAN`）。
- 再同期は 1 回の EAP の会話で 1 回まで（`EAP_RESYNC_CHALLENGE`）。

### 6.3 Accounting と利用の集計

acct は Accounting-Request（Start・Interim・Stop）ごとに、重複の判定・前回の累計からの増分・利用の集計への足し込み・セッションの更新を 1 つの Lua で行う（Gigawords と Event-Timestamp を扱う。詳しくは D-10）。テナントは信頼する送信元の刻印から決め、分からなければ `0` で集計する（`ACCT_TENANT_UNKNOWN`）。IMSI は、セッション（Class）→ 前の Accounting の記録 → Chargeable-User-Identity（その Accounting の刻印のテナントの中でだけ使う。14.6）→ User-Name の順に決める。User-Name が仮名のときは、仮名の鍵のファイルで IMSI に戻す（acct も auth と同じ鍵のファイルを読む。13 章）。再認証 ID の User-Name からは決められない。AP は User-Name に、端末が最初に出した ID（EAP-Response/Identity の値）をそのまま入れる（認証の途中で別の ID に落ちても変わらない。auth が読めない古い再認証 ID のこともある）ので、ふだんは Class のセッションで決まる。IMSI が分からなければ集計しない（`ACCT_IMSI_UNKNOWN`）。Valkey に書けないときは Accounting-Response を返さない（NAS に送り直させて、集計の取りこぼしを防ぐ）。Class のセッションがない Start・Interim（端末が PMKSA のキャッシュでつなぎ直したときなど、Access-Accept を経ないとき）は、IMSI が分かればセッションを作り直す（`ACCT_SESSION_RESUMED`、INFO。作り直せなければ `ACCT_SESSION_NOT_FOUND`、WARN。どちらも集計には入る）。集計は日本時間の日ごとに 8 日持ち、aka-ossbss が `GET /admin/v2/usage?date=YYYY-MM-DD` で毎日取り出す。認証の成功は、フル認証（`authOk`）と高速再認証（`reauthOk`）を別に数える（課金レコードの認証の成功は `authOk` だけ）。

## 7. 証明書

| 証明書 | 置き場所 | 期限の確かめ | 入れ替え |
|---|---|---|---|
| 管理API のサーバー証明書 | `certs/admin/` | `docker compose exec admin aka-radius admin-cert` | 7.1 |
| 取得先へのクライアント証明書 | `sources/` | `sources check`、`/sources` | 7.2 |
| 取得先のサーバーの CA | `sources/` | 同上 | aka-vecgen が作り直したら差し替えて読み直す |
| 管理クライアントの証明書 | aka-provisioner | aka-provisioner の側 | 5.2 |

### 7.1 管理API のサーバー証明書を作り直す

```bash
docker compose run --rm --no-deps -v ./certs/admin:/out admin admin-cert create -hosts aka-radius-admin,10.10.0.2 -out /out -force
docker compose kill -s HUP admin
```

- 自己署名（ECDSA P-256、10 年）。aka-provisioner はこの証明書そのものを信頼の起点にするので、作り直したら aka-provisioner の側の証明書も替える。
- 読み直すと、次の接続から新しい証明書を出す（`SERVER_CERT_RELOADED`）。読めない・組が合わないときは前の証明書のまま（`SERVER_CERT_RELOAD_ERR`）。
- 作ったことは監査ログに残る（`admin-server-certificate.create`。Valkey に届かないときは日ごとのファイルにだけ）。

### 7.2 取得先へのクライアント証明書を入れ替える

1. 新しい証明書と鍵を、別の名前で `sources/` に作る。
2. aka-vecgen に新しい証明書を登録する（aka-vecgen の `client replace-cert` か、新しいクライアントとして登録）。
3. `sources.json` の `clientCertFile`・`clientKeyFile` を新しい名前にし、`sources check` で確かめてから `docker compose kill -s HUP auth admin`。
4. 古い証明書を aka-vecgen から外し、古いファイルを消す。

読み直すと取得先のクライアントを作り直す（遮断器は閉じた状態から。古い接続は閉じる）。

## 8. 公開範囲

| ポート | 既定の公開先 | 本番 |
|---|---|---|
| 1812・1813/udp | `127.0.0.1`（`RADIUS_UDP_BIND`） | サービス用の WireGuard のアドレス。nftables の `DOCKER-USER` で送信元をエッジのトンネルの IP に絞る |
| 9444/tcp | `127.0.0.1`（`RADIUS_ADMIN_BIND`） | サービス用の WireGuard のアドレス。送信元を aka-provisioner に絞る |
| Valkey 6379 | `127.0.0.1` | そのまま（ホストの外に出さない） |
| Fluent Bit 24224 | `127.0.0.1` | そのまま（Docker のログドライバーだけが使う） |

- nftables の規則は段階 5 の配置の文書で決める。
- 予備の共有シークレット `RADIUS_FALLBACK_SECRET` は空のままにする。設定すると、登録していない送信元のパケットもその値で受ける（起動のログに WARN）。

## 9. ログと監査ログ

| 記録 | 内容 | 置き場所 | 持つ期間 |
|---|---|---|---|
| ログ | 認証・Accounting・管理API の要求、起動と読み直し、誤り | `logs_on_host/` の `auth.log`・`acct.log`・`admin.log`・`valkey.log`・`vecgen.log`・`vecgen-valkey.log` | ノードで 2 週間（9.1） |
| 監査ログ | 管理API とコマンドの変更の操作 | Valkey の Stream `audit` と `audit/` の日ごとのファイル | Stream は `RADIUS_AUDIT_MAX_LEN` 件（既定 10000）、ファイルは `RADIUS_AUDIT_RETENTION_DAYS` 日（既定 14） |

共有シークレット、認証ベクター（RAND・AUTN・XRES・CK・IK）、鍵（仮名の鍵、高速再認証の文脈の鍵、CUI の鍵を含む）はログにも監査ログにも出さない。発行した仮名と再認証 ID は、auth のログに IMSI と並べて出る（13.8）。返した CUI の値も、auth のログに IMSI と並べて出る（14.7）。加入者に決めた固定の CUI の値は、監査ログにも残る（14.4）。

> **IMSI はマスクしない。** 運用上、調査・解析のトレーサビリティを優先するため、IMSI のマスクの既定はオフである（`RADIUS_LOG_MASK_IMSI=false`。aka-vecgen も同じ）。ログを取りに行く監視用の PC の保管とアクセスできる人も、ノードと同じく限る。

### 9.1 ログ

JSON（1 行に 1 つ）で、Docker の `fluentd` のログドライバーから Fluent Bit に送り、アプリごとのファイルに書く。`docker compose logs` でも見られる。aka-vecgen は `compose.fluent-bit.yaml` を重ねて、同じ Fluent Bit に送る。ファイルはホストの logrotate で日ごとに圧縮し、2 週間持つ。監視用の PC が取りに行く。

`/etc/logrotate.d/aka-radius`（パスは置き場所に合わせる）:

```
/opt/aka-radius/deployments/logs_on_host/*.log {
    su root root
    daily
    rotate 14
    compress
    delaycompress
    missingok
    notifempty
    create 0644 root root
    dateext
    dateformat -%Y%m%d
}
```

- `su root root` は外さない。`logs_on_host` は、リポジトリを置いたときのまま作業ユーザーの持ち物でグループが書ける権限なので、この行がないと logrotate は「安全でない権限」（`parent directory has insecure permissions`）として全部のファイルを飛ばし、失敗で終わる。ログは切り替わらずに 1 本のまま増え、圧縮した前の日までのログもできない（監視用の PC に届かない）。
- 置いた後に確かめる。`sudo logrotate -d /etc/logrotate.d/aka-radius` の出力に `skipping` の行がないこと。次の日に、`systemctl is-failed logrotate.service` が `failed` でなく、`logs_on_host/` に日付つきのファイルができていること。

lnav で読むときの書式は `deployments/lnav_formats/eap_aka_log.json`。`event_id` の一覧は D-04、調べ方は O-05 にある。よく見るもの:

| `event_id` | 内容 |
|---|---|
| `AUTH_SUCCESS` | フル認証の Access-Accept（IMSI、テナント、ルール、NAS-Identifier。返した CUI の種類 `cui_kind` と、あれば `cui`・`operator_name`。14.7） |
| `REAUTH_SUCCESS`・`REAUTH_FALLBACK`・`REAUTH_FAILED` | 高速再認証の Access-Accept・高速再認証をせずにフル認証にした（`reason`）・応答の検証の失敗（13.8） |
| `PSEUDONYM_ISSUED`・`PSEUDONYM_ACCEPTED`・`PSEUDONYM_UNREADABLE` | 次の仮名を渡した・仮名を IMSI に戻した・仮名を読めず永続 ID を求めた（`reason`。13.8） |
| `PSEUDONYM_KEYS_LOADED`・`PSEUDONYM_KEYS_RELOADED`・`PSEUDONYM_KEYS_NONE`・`PSEUDONYM_KEYS_LOAD_ERR` | 仮名の鍵のファイルの読み込み（auth・acct。起動のときと `SIGHUP`。13.3） |
| `CUI_KEYS_LOADED`・`CUI_KEYS_RELOADED`・`CUI_KEYS_NONE`・`CUI_KEYS_LOAD_ERR` | CUI の鍵のファイルの読み込み（auth・acct・admin。起動のときと `SIGHUP`。14.2・14.5） |
| `CUI_ISSUE_ERR`・`ACCT_CUI_SCOPE_MISMATCH`・`ACCT_CUI_LOOKUP_ERR` | 回転の CUI を作れなかった（Accept は返す）・Accounting の CUI がほかの範囲に向けた値だった（使わない。セッションで IMSI が決まらなかったときだけ WARN、ほかは DEBUG）・固定の CUI から加入者を引けなかった（14.6・14.7） |
| `AUTH_SUBSCRIBER_*`・`AUTH_STAMP_*`・`AUTH_POLICY_DENIED` | ベクターを取る前の拒否（6.2） |
| `VECTOR_REJECTED`・`VECTOR_TEMPORARY_ERR`・`VECTOR_CIRCUIT_OPEN` | 取得先が断った・一時的な誤り・遮断器が開いている |
| `CB_OPEN`・`CB_HALF_OPEN`・`CB_CLOSE` | 遮断器の状態の変化 |
| `RADIUS_NO_SECRET` | 登録していない送信元のパケットを捨てた（4 章） |
| `RADIUS_OVERLOAD` | 同時に処理する上限（`RADIUS_MAX_INFLIGHT`）を超えて捨てた |
| `ACCT_*`・`USAGE_*`・`SESSION_SWEPT` | Accounting と利用の集計、セッションの掃除 |
| `ADMIN_REQUEST`・`ADMIN_ERROR`・`ADMIN_CLIENT_REJECTED` | 管理API の要求・中の誤り・断った証明書 |
| `*_RELOADED`・`*_RELOAD_ERR` | `SIGHUP` の読み直し（登録簿、ピン、サーバー証明書、仮名の鍵のファイル、CUI の鍵のファイル。鍵のファイルの読み直しの失敗は `PSEUDONYM_KEYS_LOAD_ERR`・`CUI_KEYS_LOAD_ERR`） |
| `AUDIT`・`AUDIT_WRITE_ERR`・`AUDIT_MAINTAIN_ERR` | 監査ログを書いた・書けなかった（操作は成功のまま）・ファイルの圧縮か削除に失敗した |

### 9.2 監査ログ

- 日ごとのファイル `audit/audit-YYYYMMDD.jsonl`（日付は日本時間）。項目は `time`・`operator`・`mgmtClient`・`action`・`target`・`detail`・`traceId`・`streamId`（aka-vecgen と同じ）。前の日までのファイルは admin が gzip で圧縮し、持つ日数を過ぎたら消す。監視用の PC が取りに行く。
- 管理API の `GET /admin/v2/audit-logs` は Stream を新しい順に返す。
- 管理API の操作は `mgmtClient` が管理クライアントの識別名、`operator` が `X-Operator-Id`。コマンドの操作は `mgmtClient` が `cli`。
- 加入者の CUI の返し方の変更は `subscriber.update` の `detail.cui` に前後の設定（固定の値を含む）が残り、コマンドで CUI の値から加入者を調べたことは `cui.decode` として残る（14.4）。ノードのファイルは 14 日で消えるので、前に付けていた固定の値を長くさかのぼるのは、aka-ossbss の側の監査ログで行う。

### 9.3 トレースID で記録をたどる

auth は EAP の会話ごとにトレースID を決め、ログの `trace_id` に出し、取得先への要求の `X-Trace-ID` で送る（aka-vecgen のログの `trace_id` と同じ値）。管理API は `X-Trace-ID` で受けた値をログ（`ADMIN_REQUEST`）と監査ログの `traceId` に残す。

## 10. バックアップと戻し

| 守るもの | 取り方 |
|---|---|
| Valkey（加入者、RADIUS クライアントと共有シークレット、利用の集計、セッション、監査ログの Stream） | `scripts/backup-valkey.sh`（止めずにスナップショットを取る） |
| `sources/`（取得先の鍵を含む）、`certs/admin/`、`secrets/admin-clients`、`.env` | ファイルの写し（運用者だけが読める場所に） |
| `pseudonym/keys`（仮名の鍵のファイル。使っているとき） | ファイルの写し。**Valkey の写しとは別の場所に置く**（13.4）。鍵を足したら取り直す |
| `cui/keys`（CUI の鍵のファイル。作ってあるとき） | ファイルの写し。仮名の鍵のファイルと同じ扱いで、Valkey の写しとは別の場所に置く（14.5）。鍵を足したら取り直す。失うと、それまでの回転の CUI の値から加入者を調べられなくなる |
| `audit/` | 監視用の PC が取りに行く |

```bash
cd deployments
../scripts/backup-valkey.sh backups/valkey-$(date +%Y%m%d).rdb
```

戻し方（今のデータは消える）:

```bash
../scripts/restore-valkey.sh backups/valkey-20261029.rdb
docker compose up -d
```

- スクリプトは素の `docker compose` を使う。プロジェクト名や重ね合わせを変えて起動しているときは、`COMPOSE_PROJECT_NAME`・`COMPOSE_FILE` を付けて動かす。動いている valkey が見つからなければ何もしない（別のボリュームを触らないため）。
- AOF が有効な Valkey は、AOF がないとスナップショットを読まずに空で始まる。戻しのスクリプトは、AOF を切った一時の Valkey で読み込んでから AOF を作り直す（aka-vecgen と同じ）。
- Valkey のバックアップに、仮名の鍵のファイルは入らない。Valkey を戻しても、鍵のファイルがそのままなら、発行済みの仮名は読める（仮名は対応表を持たず、鍵で読むため）。高速再認証の文脈は写しの時点のものに戻るので、端末が今持っている再認証 ID（写しの後に受け取ったもの）の文脈はなく、次の認証がフル認証になるだけである（通らなくなることはない）。戻った文脈には、写しの後に使い終えた再認証 ID のものも含まれる（「再認証 ID は 1 回で使い切り」は、戻しをまたぐと成り立たない。13.4 の表の下）。鍵のファイルを失ったときは 13.4。
- Valkey のバックアップに、CUI の鍵のファイルも入らない。Valkey を戻しても、回転の CUI の値は変わらない（Valkey に依らず、鍵と時刻から作る）。加入者ごとの CUI の返し方（回転か固定か、固定の値）は写しの時点に戻るので、写しの後に変えた分は、戻した後に確かめて設定し直す（aka-ossbss の突き合わせは CUI の設定を見ない。14.8）。
- 戻すと、写しの後の加入者の変更・利用の集計・セッションは消える。aka-ossbss の毎日の突き合わせで加入者は台帳に合わせ直される。利用の集計は、写しの後の分が消えたままになる（Accounting は送り直されない）。

## 11. 更新

1. 新しいイメージを手元（または CI）でビルドして送る（VPS の上ではビルドしない）。
2. `docker compose up -d` で作り直す（auth・acct・admin は数秒止まる。エッジは再送する）。
3. `docker compose ps` で healthy、`/status` の `build` を確かめる。

Valkey のデータの形を変える版では、その版の README と設計概要の記録に従う。

仮名と高速再認証を足した版（管理API 2.1.0）に上げるとき:

- compose のファイルも新しい版に置き換える（auth と acct にディレクトリ `pseudonym/` のマウントと環境変数が足されている。`pseudonym/` はリポジトリにあり、中は空でよい）。
- 設定を変えなければ、今までどおり動く（`RADIUS_IDENTITY_ISSUE` の既定は `none` で、鍵のファイルは要らない）。Valkey の今までのキーの形は変わらない（高速再認証の文脈のキーと、利用の集計の `reauth_ok` が足されるだけ）。
- 使い始めるのは、上げた後に 13.2 の手順で。
- 仮名か再認証 ID を渡した後に前の版へ戻すと、前の版は仮名と再認証 ID を読まずに永続 ID を求める。永続 ID を返さない設定の端末は、端末の側でその設定を変えるまでつながらない（13.7）。

Chargeable-User-Identity（CUI）を足した版（管理API 2.2.0）に上げるとき:

- compose のファイルも新しい版に置き換える（auth・acct・admin にディレクトリ `cui/` のマウントと環境変数が足されている。`cui/` はリポジトリにあり、中は空でよい）。
- **鍵を作る段が要る**（14.2）。作らなくても今までどおり動くが、回転の加入者（設定をしていない加入者は全員）には CUI を返さない。`RADIUS_CUI` の既定は `requested` なので、鍵がないあいだ、auth は起動のたびに WARN `CUI_KEYS_NONE` を出す（CUI を使わないなら、`.env` に `RADIUS_CUI=off` と書くと INFO になる）。
- 上げて鍵を作ると、Access-Request に CUI を付けてくる NAS（AP の側の設定による）への Access-Accept に、CUI が付くようになる。付けてこない NAS への応答は変わらない。
- Valkey の今までのキーの形は変わらない（固定にした加入者の `sub:` に 2 項目、固定の値の索引 `cui:fixed:{値}`、セッションに `cui`・`operator_name` が足されるだけ）。
- 固定の値を付けた後に前の版へ戻すと、前の版は CUI を返さず、固定の値の索引も保たない。戻している間に加入者を消しても、上げ直した後の逆引き（14.4）にその加入者は出ない（引くときに、加入者の今の設定を確かめるため）。
- 管理API の `/status` の `version` が `2.2.0` になる。加入者の CUI の設定と、値から加入者を引く画面は、aka-provisioner と aka-ossbss も対応する版にそろえてから使える。

## 12. 障害時の確かめ

| 症状 | 確かめること |
|---|---|
| どの認証も通らない | `docker compose ps`（healthy か）、auth のログの `RADIUS_NO_SECRET`（エッジの IP が RADIUS クライアントにない、共有シークレットが違う）、`AUTH_STAMP_*`（エッジの刻印、`trust_stamp`、Vendor-Id・Vendor-Type） |
| ある加入者だけ通らない | auth のログの IMSI で `AUTH_SUBSCRIBER_*`・`AUTH_POLICY_DENIED`（状態とルール）、`VECTOR_REJECTED`（aka-vecgen の側の状態・許可のクライアント）。aka-vecgen のログを同じ `trace_id` で見る |
| 断続的に通らない、遅い | `VECTOR_TEMPORARY_ERR`・`CB_OPEN`（`/status` の `circuitBreaker`）、`sources check`、aka-vecgen の負荷。`RADIUS_OVERLOAD`（同時処理の上限） |
| 再同期が続く | UE の SQN と aka-vecgen の SQN の方式（aka-vecgen の運用ガイド） |
| 利用の集計が増えない | acct のログの `ACCT_IMSI_UNKNOWN`・`ACCT_TENANT_UNKNOWN`、エッジが Accounting を送っているか、`VALKEY_CONN_ERR`（応答を返していない）。仮名を渡す設定で `ACCT_IMSI_UNKNOWN` の `user_name` が `2`・`7` で始まる仮名なら、acct が鍵を読んでいない（acct の起動か読み直しのログが `PSEUDONYM_KEYS_NONE`・`PSEUDONYM_KEYS_LOAD_ERR`。13.3） |
| 仮名を渡してから、つながらない端末がある | auth のログの `PSEUDONYM_UNREADABLE`（`reason`）と、その後の `EAP_CLIENT_ERROR`（`requested` が `permanent_id`）・`EAP_IDENTITY_INVALID`（永続 ID を求めたが返らなかった）。鍵のファイル（古い行を消していないか）と、端末の側の「永続 ID を返さない」設定（13.7） |
| 高速再認証にならない（いつもフル認証） | auth の起動のログの `identity_issue`（`reauth` か `both` か）、`REAUTH_ISSUED` が出ているか（出ていなければ `REAUTH_ISSUE_ERR`・`REAUTH_STORE_ERR`）、`REAUTH_FALLBACK` の `reason`（13.8）。端末と AP が高速再認証を使う作りかどうかにもよる |
| 止めた加入者がまだ通信できる | つながっている端末は切らない。次の再認証か Session-Timeout の後に拒否される（13.6） |
| CUI が返らない | 14.7 の順に見る: auth の起動のログの `cui`（`off` でないか）、`requested` なら NAS が Access-Request に CUI を付けているか（`AUTH_SUCCESS` の `cui_kind` が `none`）、回転の加入者なら鍵（auth の `CUI_KEYS_NONE`・`CUI_KEYS_LOAD_ERR`、ログレベルが DEBUG なら `CUI_SKIPPED`） |
| Accounting で `ACCT_CUI_SCOPE_MISMATCH`（WARN）が出る | セッションで IMSI が決まらなかった Accounting に、その範囲（刻印のテナントと Operator-Name）に向けていない回転の CUI が付いていた。ほかのテナントの値の持ち込み、刻印のない送信元、NAS の Operator-Name の付け方を見る（14.6。セッションで決まっているときは DEBUG で、対応は要らない） |
| CUI の値から加入者を引けない | `/status` の `cuiKeyCount`（0 なら admin が鍵を読んでいない）、その値の鍵の行を消していないか、固定の値なら前に付けていた値・削除した加入者ではないか（監査ログで調べる。14.4） |
| 管理API につながらない | admin のログの `ADMIN_CLIENT_REJECTED`（ピン）、サーバー証明書の SAN と期限（`admin-cert`）、`RADIUS_ADMIN_BIND` と nftables |
| 読み直しが効かない | ログの `*_RELOAD_ERR`・`PSEUDONYM_KEYS_LOAD_ERR`、ピンのファイルを `mv` で置き換えていないか（5.1）。仮名の鍵のファイルは auth と acct の両方に、CUI の鍵のファイルは auth・acct・admin の 3 つに `SIGHUP` を送ったか（ログの `CUI_KEYS_LOAD_ERR`） |
| コンテナが unhealthy | `docker compose exec <サービス> aka-radius healthcheck`（Valkey に届くか）、`docker compose logs valkey` |
| 監査ログのファイルが増えない | admin のログの `AUDIT_WRITE_ERR`・`AUDIT_MAINTAIN_ERR`、`audit/` の持ち主 |

## 13. 仮名と高速再認証

無線の区間に IMSI（永続 ID）が流れる回数を減らす「仮名」と、認証ベクターを取らずに前のフル認証の鍵で認証し直す「高速再認証」を、設定で使えるようにしてある（設計概要 §8.5・§8.6。RFC 4187 §4.1・§5、EAP-AKA' は RFC 9048）。既定では使わない。

| 用語 | 内容 |
|---|---|
| 永続 ID | IMSI を含む ID（先頭が `0`・`6`） |
| 仮名 | auth が IMSI を鍵で暗号化して作る 23 文字の ID（先頭が `2`・`7`）。フル認証のたびに次の仮名を端末に渡し、端末は次の認証でそれを使う。「仮名 → IMSI」の対応表は持たず、鍵のファイルの鍵で読む |
| 再認証 ID | 高速再認証のために渡す、1 回で使い切りの ID（先頭が `4`・`8`）。Valkey に、IMSI ごとに 1 つの「文脈」（前のフル認証から導いた鍵とカウンター）を持つ |
| 鍵のファイル | `deployments/pseudonym/keys`。仮名を作る・読む鍵と、文脈の鍵を包む鍵のもとになる。auth と acct が読む |

- 高速再認証は取得先（aka-vecgen）を呼ばない（SQN は進まない）。加入者の有無・状態・刻印・ルールはフル認証と同じように毎回確かめ、Access-Accept では新しいセッション（Class）と新しい鍵（MSK）を渡す。
- どの端末が仮名と高速再認証を使うかは、端末と AP の作りによる。使わない端末は、今までどおり永続 ID のフル認証で通る。
- 文脈は aka-radius（Valkey）にあり、エッジには依らない。AP が別のエッジへ切り替わっても、切り替わった先で高速再認証がそのまま続く（実機で確かめた。切り替わるまでの時間は AP の側のもので、aka-radius では変えられない）。

### 13.1 設定

`.env` に書き、変えたら auth を作り直す（`SIGHUP` で読み直すのは鍵のファイルだけ）。既定の値は、2026-12-06 に実機での確かめの後に決めた（設計概要 §17.1 の PR13・PR16・PR17）。

| 変数 | 既定 | 内容 |
|---|---|---|
| `RADIUS_IDENTITY_ISSUE` | `none` | フル認証のときに端末に渡す次の ID。`none`（渡さない）・`pseudonym`（仮名だけ）・`reauth`（再認証 ID だけ）・`both`（両方）。ノード全体の設定で、テナントや加入者ごとには変えられない。既定が `none` なのは、前の版から入れ替えて `.env` を変えなければ今までどおり動き、鍵のファイルも要らないようにするため。使うときは、鍵を置いて `both` にする（13.2）。切り替えが効くのは各端末の次のフル認証からで、`none` に戻しても発行済みの仮名は読める（13.5） |
| `RADIUS_PSEUDONYM_MAX_AGE` | `0` | 仮名の期限（発行からの時間。0〜87600h）。既定の `0` は期限なしで、鍵で戻せる仮名は発行からの時間によらず受ける（仮名が読めなくなるのは、鍵の行を消したときと鍵を失ったときだけ）。時間を決めると、過ぎた仮名を受けたときに永続 ID を求める（`expired`）。永続 ID を返さない設定の端末はつながらなくなるので（13.7）、ふつうは `0` のままにする |
| `RADIUS_REAUTH_MAX_COUNT` | `32` | 1 回のフル認証の後に続けて行える高速再認証の回数（1〜65535）。超えたらフル認証になる |
| `RADIUS_REAUTH_MAX_AGE` | `24h` | フル認証から高速再認証を受ける期限（1 分〜720h）。過ぎたらフル認証になる。文脈もこの時間で消える |
| `RADIUS_PSEUDONYM_KEYS_FILE` | `/etc/aka-radius/pseudonym/keys` | 鍵のファイル（コンテナの中のパス）。compose が auth と acct に固定で渡すので、`.env` には書かない |

`RADIUS_IDENTITY_ISSUE` ごとの動き:

| 設定 | 端末に渡すもの | 仮名で始まった認証 | 再認証 ID で始まった認証 | 鍵のファイル |
|---|---|---|---|---|
| `none` | なし | 鍵のファイルがあれば、読んでフル認証（発行済みの仮名は使える）。なければ永続 ID を求める | 仮名か永続 ID を求めてフル認証 | なくてよい |
| `pseudonym` | 仮名 | 読んでフル認証 | 仮名か永続 ID を求めてフル認証 | 要る（なければ auth は起動しない） |
| `reauth` | 再認証 ID | 読んでフル認証 | 高速再認証 | 要る（同上。文脈の鍵を包むのに使う） |
| `both` | 仮名と再認証 ID | 読んでフル認証 | 高速再認証 | 要る（同上） |

### 13.2 使い始める

仮名を渡す設定（`pseudonym`・`both`）にする前に、13.7 を読む（仮名を渡した後は、鍵のファイルを失ったり、その鍵の仮名を持つ端末が残っているうちに鍵の行を消したりすると、端末の設定によってはつながらなくなる）。

1. 鍵のファイルを作る。鍵そのものなので、画面に出さずにファイルに直接足す。鍵の印（`-indicator`）は 0〜15 のどれか。

   ```bash
   cd deployments
   ( umask 077; touch pseudonym/keys )
   docker compose run --rm --no-deps -T auth pseudonym-key gen -indicator 1 >> pseudonym/keys
   ```

   動いている auth があるなら、`docker compose exec -T auth aka-radius pseudonym-key gen -indicator 1 >> pseudonym/keys` でもよい。

2. コンテナ（UID 65532）が読めるようにする（取得先の鍵と同じ扱い）。

   ```bash
   sudo chown 65532:65532 pseudonym/keys
   sudo chmod 600 pseudonym/keys
   ```

3. 確かめる。鍵の数と、発行に使う鍵の印（最後の行）だけが出る（鍵の値は出ない）。

   ```bash
   docker compose run --rm --no-deps -T auth pseudonym-key check
   # keys: 1
   # issuing indicator: 1
   # result: OK
   ```

   `permission denied` なら、持ち主と権限が 2 のとおりになっていない。

4. 鍵のファイルの写しを、Valkey のバックアップとは別の場所に保管する（13.4）。
5. `.env` に `RADIUS_IDENTITY_ISSUE` を書く（`pseudonym`・`reauth`・`both` のどれか）。再認証 ID を渡す設定（`reauth`・`both`）にする前に、Valkey のメモリーの余裕を見ておく（文脈は加入者ごとに 1 つで、1 件あたり約 0.9 KB。加入者 20 万件の全員が持つと、`used_memory` が約 170 MiB 増える。手元の検証環境での実測。D-08 の 5.1）。

   ```bash
   docker compose exec valkey valkey-cli info memory | grep -E '^(used_memory_human|maxmemory_human)'
   ```

6. auth と acct を作り直す。

   ```bash
   docker compose up -d --force-recreate auth acct
   ```

   `--force-recreate` を付けるのは acct のため（acct の設定は変わらないので、付けないと作り直されず、後から作った鍵のファイルを読まない）。auth と acct は数秒止まり、エッジが送り直す。

7. 起動のログを確かめる。

   ```bash
   docker compose logs --since 5m auth acct | grep -E 'auth起動開始|PSEUDONYM_KEYS'
   ```

   - auth の `auth起動開始` の `identity_issue` が、設定した値になっている。
   - auth と acct の両方に `PSEUDONYM_KEYS_LOADED`（`count` が鍵の数、`issuing_indicator` が発行に使う鍵の印）が出ている。`PSEUDONYM_KEYS_NONE`（ファイルがない）・`PSEUDONYM_KEYS_LOAD_ERR`（読めない・形が違う）なら、1〜3 を見直す。auth は、次の ID を渡す設定で鍵を読めないと起動しない（2 章の表）。

8. 端末の認証の後、auth のログに `PSEUDONYM_ISSUED`・`REAUTH_ISSUED`（渡した）、その端末の次の認証で `PSEUDONYM_ACCEPTED`・`REAUTH_SUCCESS` が出る（13.8）。`/status` の `reauthContextCount` が、文脈のある加入者の数になる。

### 13.3 鍵を入れ替える

**鍵は定期には入れ替えない。** 新しい鍵を足すのは、漏えいの疑いなどのときだけにする（仮名には時間の期限がなく、鍵の行を消すと、その鍵の仮名を持つ端末が 13.7 の「読めない仮名」になるため）。

鍵は世代で持つ。最後の行の鍵で発行し、ほかの行の鍵は読むだけに使うので、新しい鍵を足してから、古い鍵の仮名が届かなくなったのを確かめて古い行を消す。

1. 新しい鍵を**最後の行**に足す。鍵の印は、今のファイルにない値にする。

   ```bash
   docker compose exec -T auth aka-radius pseudonym-key gen -indicator 2 | sudo tee -a pseudonym/keys > /dev/null
   docker compose exec -T auth aka-radius pseudonym-key check
   # keys: 2
   # issuing indicator: 2
   # result: OK
   ```

2. auth と acct の両方に読み直させ、ログの `PSEUDONYM_KEYS_RELOADED`（`count`・`issuing_indicator`）を両方で確かめる。

   ```bash
   docker compose kill -s HUP auth acct
   docker compose logs --since 1m auth acct | grep PSEUDONYM_KEYS
   docker compose up -d auth acct
   ```

   最後の `up -d` は、`SIGHUP` を送ったコンテナに Docker が付ける「手で止めた」の印を消すため（3 章の注記がこの手順にも当たる。送ったままだと、ホストを再起動したときに Docker だけでは起き上がらない。動いているコンテナは作り直されない）。

3. 鍵のファイルの写しを取り直す（13.4）。
4. 古い鍵の仮名が届かなくなるのを待つ。この間、古い鍵で発行した仮名と、古い鍵で包んだ文脈は、古い行の鍵で読める。端末は、次のフル認証で新しい鍵の仮名を受け取ると、それを使うようになる。確かめ方は、auth のログ `PSEUDONYM_ACCEPTED` の `key_indicator`（受けた仮名の鍵の印）。古い印の行が、端末がつながない期間より十分に長いあいだ出ていないことを見る（MVP セットの監視では、鍵の印ごとの受理の数として見る。aka-mvpset の側の KPI）。ノードのログは 2 週間で消える（9.1）ので、それより長く見るときは、取り出してあるログか監視の数で確かめる。

   ```bash
   # 古い鍵の印（例では 1）の仮名を、最後に受けた行（圧縮したファイルも含めて探す。jq の使い方は O-05）
   zcat -f logs_on_host/auth.log* | jq -c 'select(.event_id == "PSEUDONYM_ACCEPTED" and .key_indicator == 1) | {time, key_indicator, issued_at}' | sort | tail -n 1
   ```

5. 古い行を消し、`pseudonym-key check` で確かめてから、2 と同じように読み直させる。急がなければ、古い行は残したままでよい（鍵の印は 16 個まで持てる）。

- 読み直しで読めない・形が違うときは、前の鍵のまま続ける（`PSEUDONYM_KEYS_LOAD_ERR`、ERROR。`*_RELOAD_ERR` という名前ではない）。同じ鍵の印が 2 行あるのも誤りになる。`SIGHUP` の前に `pseudonym-key check` で確かめる。
- 鍵の印は 0〜15 の 16 個で、仮名の中に書いてある。**使い回すのは、その印の古い行を消した後**（1 つのファイルに同じ印は書けない）。その鍵の仮名を持つ端末が残っているうちに消すと、その端末は 13.7 の「読めない仮名」になる（`reason` は `unknown_key`）。
- 仮名には時間の期限がない（`RADIUS_PSEUDONYM_MAX_AGE` の既定は `0`）ので、古い行を消してよい時は、時間ではなく、4 の「届かなくなった」で決める。しばらくつながなかった端末が古い鍵の仮名を持って戻ってくることがある。既定の設定の端末は、永続 ID を求めれば返すので、そのままフル認証で通る。**永続 ID を返さない設定の端末は、古い行を消すと戻れなくなる**（13.7。端末の側で設定を変えるまでつながらない）。
- 時間で読めなくしたいとき（決まった期間の後は必ず永続 ID から始めさせたいなど）は、`RADIUS_PSEUDONYM_MAX_AGE` に時間を決める。過ぎた仮名は `expired` で読めない扱いになり、上と同じことが、その時間ごとに起きる。
- 鍵のファイルはディレクトリごとマウントしているので、その場で書き換えても、置き換えても、読み直しで新しい中身を読む（ピンのファイルと違い、置き換えの後にコンテナを作り直さなくてよい）。
- auth だけに読み直させると、acct は新しい鍵の仮名を読めない（User-Name が仮名の Accounting で、IMSI を決められないことがある。6.3）。必ず両方に送る。
- 鍵が漏れた疑いがあって急ぐときは、新しい鍵を足して古い行をすぐに消す。発行済みの仮名はすべて読めなくなり（13.7）、古い鍵で包んだ文脈は開けずにフル認証になる。既定の設定の端末は永続 ID を返してフル認証で通るが、永続 ID を返さない設定の端末は戻れなくなる（端末の側で設定を変えてもらう案内が要る。13.7 のログで見つける）。

### 13.4 鍵を保管する

- 鍵のファイルの写しを取り、**Valkey のバックアップとは別の場所**に、運用者だけが読める形で保管する。高速再認証の文脈の鍵は、鍵のファイルの鍵で包んで Valkey に置いてあるので、2 つがそろわなければ取り出せない。同じ場所に置くと、この守りがなくなる。
- 鍵を足したら、写しを取り直す。
- この鍵は加入者の鍵（Ki・OPc）ではない（aka-radius は Ki・OPc を持たない）。漏れたときの害は、仮名から IMSI を読めることと、Valkey のデータと合わせて文脈の鍵（1 回のフル認証から導いた、期限つきの鍵）を取り出せること。

失ったとき・戻したとき:

| 場面 | どうなるか |
|---|---|
| Valkey を写しから戻した（鍵のファイルはそのまま） | 発行済みの仮名は読める。文脈は写しの時点のものに戻り、端末が今持っている再認証 ID はフル認証になる。通らなくなることはない（10 章） |
| 鍵のファイルを写しから戻した | 写しにある鍵で発行した仮名と、包んだ文脈は使える。写しの後に足した鍵のものは、下の行と同じ |
| 鍵のファイルを失った（写しもない） | 発行済みの仮名はすべて読めなくなり、auth は永続 ID を求める（13.7）。文脈はすべて開けなくなり、フル認証になる。acct は User-Name の仮名から IMSI を決められない |

- Valkey を戻すと、写しの時点の文脈が、その後に使い終えた再認証 ID のまま戻る。その再認証 ID と、端末の側の鍵を持つ端末がもう一度使えば、高速再認証が通る（同じカウンターの値がもう一度使われる。応答の検証に使う乱数は毎回新しい）。通れるのは鍵を持つその端末だけで、加入者の状態・刻印・ルールは今の値で確かめる（写しの後に止めた加入者は、突き合わせで止め直されるまで、写しの時点の状態に戻っている。10 章）。
- 実物の端末は使い終えた再認証 ID を持たないので、戻った文脈は、その端末の次のフル認証で置き換わるか、期限（フル認証から `RADIUS_REAUTH_MAX_AGE`）で消える。戻した時にもう期限を過ぎている文脈は戻らない（期限つきのキーなので、読み込みのときに捨てられる。古い写しから戻したときは、文脈は残らない）。
- 製品の動きは変えていない（戻した後に文脈をまとめて消す口はない）。加入者 1 人の文脈を消すのは 13.5 のコマンド。

鍵のファイルを失ったら、13.2 の 1〜3 で新しい鍵を作り、auth と acct に読ませる。鍵の印を前と違う値にしておくと、前の鍵の仮名をログで見分けられる（`PSEUDONYM_UNREADABLE` の `reason` が `unknown_key`）。

### 13.5 止める

`.env` の `RADIUS_IDENTITY_ISSUE` を変えて、auth を作り直す（`docker compose up -d auth`）。

| 変える先 | 動き |
|---|---|
| `none` | 仮名も再認証 ID も渡さなくなる。再認証 ID で始まった認証は、文脈が残っていてもフル認証になる（`REAUTH_FALLBACK`、`reason` は `disabled`）。発行済みの仮名は、鍵のファイルがあるあいだ読み続ける |
| `pseudonym` | 再認証 ID を渡さなくなり、再認証 ID で始まった認証はフル認証になる（同上）。仮名は渡し続ける |
| `reauth` | 仮名を渡さなくなる。発行済みの仮名は読み続ける |

- **鍵のファイルは消さない。** 発行済みの仮名を読むのに要る（端末は、新しい仮名をもらわなくても、持っている仮名を使い続けることがある）。消すと、その端末は 13.7 の「読めない仮名」になる。acct も、User-Name の仮名を読むのに使う。
- 置いてある文脈は、使われないまま期限（フル認証から `RADIUS_REAUTH_MAX_AGE`）で消える。`/status` の `reauthContextCount` は、それまで 0 にならない。
- 加入者 1 人だけ、次の認証をフル認証にしたいとき（端末の紛失の疑いなど）は、その加入者の文脈を消す。方法は 2 つある。
  - aka-ossbss の画面で、その加入者の状態を `inactive` にしてから `active` に戻す（状態の変更で文脈が消える。13.6。`inactive` のあいだの認証は拒否される）。
  - ノードの上のコマンドで消す（状態を変えずに文脈だけを消す。監査ログ `subscriber.reauth.clear`、管理クライアントは `cli`）。

    ```bash
    docker compose exec admin aka-radius reauth clear -imsi <IMSI> -operator <操作した人>
    ```

    管理API の `DELETE /admin/v2/subscribers/{imsi}/reauth` も同じ働きをする。今の版では aka-provisioner がこの口を中継しないので、運用ではコマンドを使う。

  どちらも 1 回きりで、その加入者が次にフル認証で通れば、新しい文脈が置かれる。仮名は消えない（消す対応表がない）。

### 13.6 加入者を止めたときの効き方

- 状態を `inactive`・`terminated` にすると、その加入者の文脈も同時に消える（管理API が、加入者を書き換えるのと同じ処理の中で消す）。**次の認証で拒否される**（`AUTH_SUBSCRIBER_INACTIVE`・`AUTH_SUBSCRIBER_TERMINATED`）。永続 ID・仮名・再認証 ID のどれで始めても同じである。高速再認証でも状態・刻印・ルールを毎回確かめるので、手元の鍵だけで通ることはない。
- **つながっている端末は切らない**（逆向きの切断（CoA / Disconnect）は持たない）。その端末が通信できなくなるのは、次の再認証か、Session-Timeout（ルールの `sessionTimeout`）の後の認証のとき。早く効かせたいルールには、`sessionTimeout` を付けておく。
- ルール・取得先の変更と、加入者の削除でも文脈は消える。次の認証はフル認証になり、新しいルール（VLAN・Session-Timeout）が効く。ルールを変えていなくても、刻印のテナントか採るルールがフル認証のときと違えば（別のテナントのエッジを通ったなど）、フル認証になる。
- aka-vecgen の側だけで止めた場合（鍵の側の状態や、許可のクライアント）、高速再認証は取得先を呼ばないので、文脈が残っているあいだは通る（6.1）。止めるときは aka-radius の側の状態も変える。

### 13.7 読めない仮名と、永続 ID を返さない端末

auth は、読めない仮名を受けると、永続 ID を求める（AT_PERMANENT_ID_REQ。ログは `PSEUDONYM_UNREADABLE` と `EAP_PERMANENT_ID_REQUESTED`）。端末が永続 ID を返せば、フル認証で通り、新しい仮名を渡す。実機 2 種での確かめ（2026-12-06。hostapd を相手にした端末の素の動き）では、既定の設定の端末は 2 種とも永続 ID を返した。aka-radius を相手にした確かめ（2026-12-07〜09。同じ 2 種）では、aka-radius の仮名（大文字と `-`・`_` を含む 23 文字）を 2 種とも realm を付けてそのまま返し、realm つきで渡した再認証 ID もそのまま返した（この節の終わりの「実機で確かめた端末の動き」）。

| 読めない理由（`reason`） | 起きる時 |
|---|---|
| `unknown_key` | 仮名の鍵の印に当たる行が鍵のファイルにない（古い行を消した、鍵のファイルを作り直した） |
| `no_keys` | auth が鍵を読み込んでいない（`none` で鍵のファイルがない） |
| `invalid`・`format` | 戻した中身が IMSI の形でない・仮名の形でない（ほかの鍵の仮名、ほかの EAP サーバーが渡した仮名、でたらめな値） |
| `expired` | `RADIUS_PSEUDONYM_MAX_AGE` に 0 以外を設定したときだけ。発行からその時間を過ぎた（既定の `0` では出ない）。鍵では戻せているので、ログに `imsi`・`key_indicator`・`issued_at` も出る |

- 仮名は時間では読めなくならない（既定）。読めなくなるのは、鍵の行を消したときと、鍵のファイルを失ったときだけ。
- ほかの EAP サーバーが渡した仮名を持ったままの端末が来ることがある（前に別のサーバーで同じ SIM を使っていた端末など。形が違うので `format`）。これは発行の設定（`none` を含む）に関わらず起きる。

**永続 ID を返さない端末**: 規格は、仮名を持つ端末が永続 ID を出すのを断ることを認めている（RFC 4187 §4.1.6）。端末の OS によっては、「仮の ID を使えるときは実際の ID をサーバーに返さない」に当たる設定がある（確かめた OS では既定はオフ）。実機で確かめた動きは次のとおり。

- その設定をオンにした端末は、仮名を読めないと、AT_PERMANENT_ID_REQ に AKA-Client-Error（誤りの番号 0）を返す。auth は拒否する。
- 端末の自動のつなぎ直しは 2 回で止まる。手でつなぎ直しても、**Wi-Fi のネットワークの設定を削除して登録し直しても、同じ仮名を出して同じ結果になる**（確かめた OS は、仮名をネットワークの設定ではなく SIM の側に持つ。再起動の後も再認証 ID を保っていたので、仮名も残ると見ている）。
- 利用者に見えるのは「ネットワークに接続できませんでした」だけで、理由は分からない。
- **その設定をオフに戻すと、永続 ID を返してつながる**（新しい仮名を受け取る）。

サーバーの側では救えない（読めない仮名から加入者を知る方法がなく、端末が持っている仮名を捨てさせる方法もない）。運用者がログで見つけて、利用者に案内する。

- 見つけ方: auth のログの `EAP_CLIENT_ERROR`（WARN）で、`requested` が `permanent_id` のもの。永続 ID を返さない設定の端末が、読めない仮名のまま断った、と読める。同じ `trace_id` の直前に `PSEUDONYM_UNREADABLE`（`reason`）と `EAP_PERMANENT_ID_REQUESTED` がある。

  ```bash
  zcat -f logs_on_host/auth.log* | jq -c 'select(.event_id == "EAP_CLIENT_ERROR" and .requested == "permanent_id")'
  ```

- 誰の端末か: `EAP_CLIENT_ERROR` の `identity` が、端末が出していた仮名。auth が渡した仮名なら、`PSEUDONYM_ISSUED` の `next_pseudonym` をその値（`@` より前）で探すと IMSI が分かる（13.8。ノードのログは 2 週間なので、古いものは取り出してあるログで探す）。`nas_identifier` で、どの AP かが分かる。`imsi` は、期限（0 以外を設定したとき）を過ぎた仮名のときだけ入る。ほかの EAP サーバーの仮名や、鍵を失った後の仮名からは、IMSI は分からない（AP の場所と時刻から利用者を当たる）。
- 直し方（端末の側）: その設定をオフにする。確かめたのは、これで直ること。ネットワークの設定の削除と登録し直しは、確かめた OS では効かなかった（仮名が消えない。削除で直る端末があるかは確かめていない）。
- 端末が、求めた後にまた仮名を返したときは `EAP_IDENTITY_INVALID`（`identity_type` が `pseudonym`）で拒否になる。応答がなければ何も出ない。扱いは同じ。

ほかの EAP サーバーから移ってきた端末:

- 前のサーバーの仮名と再認証 ID を持ったまま来ることがある。再認証 ID は、前のサーバーが realm を付けずに渡していると、端末も realm なし（`@` のない ID）で出す。auth はどちらも受けて、仮名か永続 ID を求め直す（`REAUTH_FALLBACK` の `no_context`、`PSEUDONYM_UNREADABLE` の `format` か `unknown_key`、`EAP_FULLAUTH_ID_REQUESTED`・`EAP_PERMANENT_ID_REQUESTED`）。端末が永続 ID を返せば、フル認証で通る。運用の作業は要らない（2026-12-08 に、realm のない再認証 ID を持った実機で、この流れで通ることを確かめた）。
- realm のない仮名と再認証 ID を受けない版（`EAP_IDENTITY_INVALID` の `error` が `missing realm in identity`）では、こうした端末は最初の Identity で拒否され、端末の再起動でも直らない。この対応の入った版に上げる。

起こさないために:

- 鍵のファイルを失わない（13.4）。
- 鍵は定期には入れ替えない。古い鍵の行は、その鍵の仮名が届かなくなったのを確かめてから消す（13.3）。急がなければ残す。
- `RADIUS_PSEUDONYM_MAX_AGE` は既定の `0`（期限なし）のままにする。
- 仮名を渡した後に、仮名を読めない版や設定（鍵のファイルを消す、前の版に戻す）にしない。`RADIUS_IDENTITY_ISSUE` を `none` に戻すのはよい（鍵のファイルがあれば、発行済みの仮名は読める。13.5）。
- 仮名を渡し始める前に、使う端末が永続 ID の求めに応じるか（その設定がどうなっているか）を確かめておくとよい。

そのほか:

- Wi-Fi を切って入れ直しただけでは、認証（EAP）は起きないことがある（AP が前の認証の鍵を覚えている）。端末が ID を出すのは、AP が認証し直させたとき（Session-Timeout など）。確かめるときは、ルールの `sessionTimeout` を短くするか、AP の側で認証し直させる。
- 端末によっては、再起動をまたいで再認証 ID を保つ（再起動の後の最初の接続が高速再認証になる）。再起動や SIM の抜き差しで永続 ID に戻る端末もある。
- 再認証 ID は、文脈がなくても困らない。auth は仮名か永続 ID を求め（AT_FULLAUTH_ID_REQ。`EAP_FULLAUTH_ID_REQUESTED`）、それでも再認証 ID が返れば永続 ID を求める。
- 公開鍵で暗号化された永続 ID（IMSI を隠す仕組み）には対応していない。受けたら `EAP_IDENTITY_ENCRYPTED`（WARN）を出して拒否する。

実機で確かめた端末の動き（2026-12-07〜09。aka-radius を相手に、スマートフォン 1 種と通信モデムつきの PC 1 種。どちらも EAP-AKA。端末は種類ごとに 1 台）:

- 仮名: aka-radius が渡した仮名に、端末が自分で realm を付けて、文字を変えずに出す（`PSEUDONYM_ACCEPTED`）。
- 再認証 ID: aka-radius が realm を付けて渡したものを、そのまま出す（`REAUTH_STARTED`・`REAUTH_SUCCESS`。カウンターが 1 ずつ進み、取得先は呼ばれない）。
- 文脈がない再認証 ID（文脈を消した、期限で消えた）を出した端末は、AT_FULLAUTH_ID_REQ に仮名で答えて、フル認証になる。
- 回数の上限（32 回）の後は、端末は仮名から始めてフル認証になる（上限に達する回には次の再認証 ID を渡さないので、端末は再認証 ID を持っていない）。ログに `max_count` は出ない。
- フル認証から 24 時間の期限を過ぎた再認証 ID は、`REAUTH_FALLBACK` の `no_context` として出る（文脈のキーが期限で Valkey から消えているため。13.8）。端末は求められて仮名で答え、フル認証になる。どちらの場合も、端末の通信は続く。
- 加入者を止められて拒否された端末は、戻した後、再認証 ID を出さずに仮名から始めた。
- 確かめていないもの: ほかの種類の端末（iPhone など）、EAP-AKA' の実機での高速再認証（試験と手元の通しでは確かめてある）。ここにない種類の端末を使うときは、仮名と再認証 ID がそのまま返るかを、先に確かめるとよい（慎重に進めるなら、発行をまず `pseudonym` にして仮名を確かめ、通ってから `both` にする）。

### 13.8 ログの見方

auth のログ（`logs_on_host/auth.log`）。項目の詳細は D-04、調べ方は O-05。

| `event_id` | レベル | 内容 |
|---|---|---|
| `PSEUDONYM_ISSUED` | INFO | 次の仮名を渡した（`imsi`・`next_pseudonym`・`key_indicator`）。フル認証の Challenge を送るとき |
| `PSEUDONYM_ACCEPTED` | INFO | 仮名を IMSI に戻した（`imsi`・`identity`・`key_indicator`・`issued_at`）。この後はフル認証。`key_indicator` は、古い鍵の仮名がまだ届いているかの確かめに使う（13.3） |
| `PSEUDONYM_UNREADABLE` | INFO | 仮名を読めず、永続 ID を求める（`reason` は 13.7 の表。`identity`）。`reason` が `expired` のときだけ、鍵で戻せた `imsi`・`key_indicator`・`issued_at` も出る |
| `PSEUDONYM_ISSUE_ERR`・`REAUTH_ISSUE_ERR` | WARN | 次の仮名・再認証 ID を作れなかった（渡さずに認証は続ける） |
| `EAP_PERMANENT_ID_REQUESTED`・`EAP_FULLAUTH_ID_REQUESTED` | INFO | 端末に永続 ID を・仮名か永続 ID を求めた（`identity_type` は受けた ID の種類） |
| `EAP_IDENTITY_INVALID` | WARN | 求めた種類の ID が返らなかった、ID の形が違う（拒否） |
| `EAP_IDENTITY_ENCRYPTED` | WARN | 公開鍵で暗号化された永続 ID を受けた（拒否） |
| `EAP_CLIENT_ERROR` | WARN | 端末が AKA-Client-Error を返した（拒否）。`requested` は、その前に端末へ何を求めていたか: `permanent_id`（永続 ID。AT_PERMANENT_ID_REQ）・`fullauth_id`（仮名か永続 ID。AT_FULLAUTH_ID_REQ）・`challenge`（フル認証の Challenge）・`reauthentication`（高速再認証）。ほかに `imsi`（分かっていれば）、`nas_identifier`、`error_code`（端末の誤りの番号。あるとき）、`identity`（ID を求める前に端末が出していた ID。あるとき）。`requested` が `permanent_id` なら、永続 ID を返さない設定の端末（13.7） |
| `REAUTH_ISSUED` | INFO | 次の再認証 ID を渡し、文脈を置いた（`imsi`・`next_reauth_id`・`counter`・`reauth_count`）。Access-Accept のとき |
| `REAUTH_STARTED` | INFO | 高速再認証の要求を送った |
| `REAUTH_SUCCESS` | INFO | 高速再認証の Access-Accept（項目は `AUTH_SUCCESS` と同じ）。利用の集計は `reauthOk` |
| `REAUTH_FALLBACK` | INFO | 高速再認証をせず、フル認証にした（`reason` は下の表）。異常ではない |
| `REAUTH_FAILED` | WARN | 高速再認証の応答の検証に失敗した（拒否）。`reason` は `mac`（AT_MAC が合わない）・`counter`（カウンターが違う）・`no_encr_data`・`decrypt`・`context`・`derive`（中の誤り） |
| `REAUTH_STORE_ERR` | WARN・ERROR | 文脈を置けない・読めない（Valkey）。次はフル認証になる |
| `PSEUDONYM_KEYS_LOADED`・`PSEUDONYM_KEYS_RELOADED`・`PSEUDONYM_KEYS_NONE`・`PSEUDONYM_KEYS_LOAD_ERR` | INFO・ERROR | 鍵のファイルの読み込み（auth と acct。13.2・13.3） |

`REAUTH_FALLBACK` の `reason`:

| `reason` | 内容 |
|---|---|
| `disabled` | 再認証 ID を渡さない設定（`none`・`pseudonym`） |
| `no_context` | 文脈がない（使い切った、期限が切れた、加入者の変更や管理API で消した、Valkey を戻した） |
| `unreadable` | 文脈はあったが開けない（包んだ鍵の行を鍵のファイルから消した、鍵のファイルを作り直した） |
| `max_count`・`expired` | 回数の上限（`RADIUS_REAUTH_MAX_COUNT`）・期限（`RADIUS_REAUTH_MAX_AGE`）を超えた文脈が残っていた。ふつうは出ない（上限に達する回には次の再認証 ID を渡さず、期限では文脈のキーが消えて `no_context` になる）。出るのは、設定の値を小さくした後に、前の設定で置いた文脈が使われたときなど |
| `tenant_changed`・`rule_changed` | 刻印のテナント・採るルールが、フル認証のときと違う |
| `method` | 文脈の方式（EAP-AKA / EAP-AKA'）が、受けた再認証 ID と違う |
| `counter_too_small` | 端末が、カウンターが小さすぎると答えた（同じ会話でフル認証にする） |
| `store_error`・`random`・`build` | Valkey を読めない、乱数や要求の組み立ての失敗（中の誤り） |

- 高速再認証でも、加入者の状態・刻印・ルールによる拒否は、フル認証と同じ `AUTH_SUBSCRIBER_*`・`AUTH_STAMP_*`・`AUTH_POLICY_DENIED` で出る（6.2）。
- ふつうの流れ（`both` のとき）: 初めの認証（永続 ID）で `PSEUDONYM_ISSUED`・`REAUTH_ISSUED`・`AUTH_SUCCESS`。次の認証が再認証 ID なら `REAUTH_STARTED`・`REAUTH_ISSUED`・`REAUTH_SUCCESS`、仮名なら `PSEUDONYM_ACCEPTED`・`PSEUDONYM_ISSUED`・`AUTH_SUCCESS`。1 回の認証は同じ `trace_id` でたどれる。
- 発行した仮名と再認証 ID は、IMSI と並べてログに出る（`next_pseudonym`・`next_reauth_id`）。端末やエッジの側の記録にある仮名から IMSI を調べるときは、`PSEUDONYM_ISSUED` をその仮名で探す。ログを読める人を限るのは 9 章のとおり。IMSI をマスクする設定（`RADIUS_LOG_MASK_IMSI=true`）では、`imsi` も ID（`identity`・`next_pseudonym`・`next_reauth_id`）も一部を伏せて出るので、この突き合わせはできない。
- acct は、User-Name の仮名を IMSI に戻したことをログに出さない（`ACCT_START` などの `imsi` に、戻した IMSI が出る）。戻せなかったときは `ACCT_IMSI_UNKNOWN` の `user_name` に出る（12 章）。

## 14. Chargeable-User-Identity（CUI）

Access-Accept に Chargeable-User-Identity（RFC 4372。以下 CUI）を返せる（設計概要 §8.7）。訪問先のネットワークや AP の管理の仕組みが、IMSI を知らずに、同じ利用者の利用をまとめたり、迷惑な利用者を申告したりするための値である。あわせて、Access-Request の Operator-Name（RFC 5580）を読む。

| 用語 | 内容 |
|---|---|
| 回転の値（`rotate`） | 期間（既定 24 時間）ごとに変わる値。auth が IMSI を CUI の鍵で暗号化して作る 23 文字（先頭が `~`）。「値 → IMSI」の対応表は持たず、鍵で戻す。加入者ごとの設定の既定 |
| 固定の値（`fixed`） | 加入者ごとに決めた値（1〜64 文字。英数字と `.` `_` `-` `@`）。そのまま返す。鍵は要らない |
| 範囲 | 回転の値を作る単位。刻印のテナントと Operator-Name の組（Operator-Name がなければテナントだけ）。同じ加入者でも、範囲が違えば別の値になる |
| 鍵のファイル | `deployments/cui/keys`。回転の値を作る・戻す鍵。auth・acct・admin が読む。仮名の鍵のファイル（13 章）とは別のファイル |

- CUI を返しても、認証の可否は変わらない（CUI は認可に使わない）。CUI を返せないとき（鍵がないなど）も、Access-Accept は返す。
- 高速再認証（13 章）の Access-Accept にも、同じ決め方で返す。
- 同じ加入者・同じ範囲・同じ期間なら、同じ値を返す。外の相手は、期間をまたいで同じ利用者を追えない。申告を受けたら、その値からこちらで加入者を調べる（14.4）。
- ローミングの連合に参加するための受け口や属性は、ここには含まれない（設計概要 §8.7）。

### 14.1 設定

`.env` に書き、変えたら auth と admin を作り直す（`SIGHUP` で読み直すのは鍵のファイルだけ）。

| 変数 | 既定 | 内容 |
|---|---|---|
| `RADIUS_CUI` | `requested` | Access-Accept に CUI を返す条件（auth）。ノード全体の設定。下の表 |
| `RADIUS_CUI_PERIOD` | `24h` | 回転の値が変わる間隔（2h〜744h で、1 時間の倍数）。区切りは日本時間にそろえる（`24h` なら日本時間の 0 時。利用の集計の日と同じ）。**auth と admin に同じ値を渡す**（admin は、加入者の「今の値」を出すのに使う。compose は `.env` の 1 つの値を両方に渡すので、変えたら両方を作り直す） |
| `RADIUS_CUI_KEYS_FILE` | `/etc/aka-radius/cui/keys` | 鍵のファイル（コンテナの中のパス）。compose が auth・acct・admin に固定で渡すので、`.env` には書かない |

`RADIUS_CUI` ごとの動き:

| 設定 | 動き |
|---|---|
| `off` | 返さない |
| `requested`（既定） | Access-Request に CUI が付いていたときだけ返す（RFC 4372 の求め方。NAS は、値が NUL 1 オクテットの CUI か、前に受け取った値の CUI を付ける。値は問わない）。1 回の認証の最初か最後の Access-Request のどちらかに付いていればよい。CUI を求めるかどうかは、AP（NAS）の側の設定による |
| `always` | 求められていなくても返す |

- 回転か固定かは、ここでは決めない。加入者ごとの設定（14.3）で決まる。
- 期間を変えると、その時から回転の値が変わる（期間の長さも値に入っているので、前の値がいつからいつまでのものかは、変えた後でも戻せる）。値が変わるのは各端末の次の認証からで、区切りの時刻に認証をし直させることはしない。

### 14.2 使い始める

前の版から上げた後（11 章）に行う。回転の値を返すには、鍵のファイルが要る。**鍵を置かなければ、回転の加入者（設定をしていない加入者は全員）には CUI を返さず、固定の加入者には返す。**

1. 鍵のファイルを作る。鍵そのものなので、画面に出さずにファイルに直接足す。鍵の印（`-indicator`）は 0〜15 のどれか。仮名の鍵のファイルを写して使わず、別に作る。

   ```bash
   cd deployments
   mkdir -p cui
   ( umask 077; touch cui/keys )
   docker compose run --rm --no-deps -T auth cui-key gen -indicator 1 >> cui/keys
   ```

   動いている auth があるなら、`docker compose exec -T auth aka-radius cui-key gen -indicator 1 >> cui/keys` でもよい。

2. コンテナ（UID 65532）が読めるようにする（仮名の鍵のファイルと同じ扱い）。

   ```bash
   sudo chown 65532:65532 cui/keys
   sudo chmod 600 cui/keys
   ```

3. 確かめる。鍵の数と、値を作るのに使う鍵の印（最後の行）だけが出る（鍵の値は出ない）。

   ```bash
   docker compose run --rm --no-deps -T auth cui-key check
   # keys: 1
   # issuing indicator: 1
   # result: OK
   ```

   `permission denied` なら、持ち主と権限が 2 のとおりになっていない。1 の途中で止めて、鍵が 1 行もないファイル（`touch` しただけ）が残っても、auth と admin は起動する（鍵がないのと同じ扱い。`CUI_KEYS_NONE`。鍵を足すまで、回転の値を返さないだけ）。そのときは `cui-key check` が誤りで終わる。コンテナが読めないファイル（2 をしていない）と、形の違う行のあるファイルは、置いたままにしない（その間に auth か admin が起動し直すと、起動しない。`CUI_KEYS_LOAD_ERR`。2 章の表）。

4. 鍵のファイルの写しを、Valkey のバックアップとは別の場所に保管する（14.5）。
5. auth・acct・admin に読ませる。`.env` を変えていなければ、`SIGHUP` でよい（止まらない）。

   ```bash
   docker compose kill -s HUP auth acct admin
   docker compose logs --since 1m auth acct admin | grep CUI_KEYS
   docker compose up -d auth acct admin
   ```

   最後の `up -d` は、`SIGHUP` を送ったコンテナに Docker が付ける「手で止めた」の印を消すため（3 章の注記。動いているコンテナは作り直されない）。`.env` の `RADIUS_CUI`・`RADIUS_CUI_PERIOD` も変えたときは、`SIGHUP` の代わりに作り直す（`docker compose up -d --force-recreate auth acct admin`。`--force-recreate` は、設定の変わらない acct にも、後から作った鍵のファイルを読ませるため。auth と acct は数秒止まり、エッジが送り直す）。

6. ログを確かめる。3 つのコンテナのすべてに `CUI_KEYS_RELOADED`（作り直したときは `CUI_KEYS_LOADED`）が出て、`count` が鍵の数、`issuing_indicator` が値を作るのに使う鍵の印になっている。`CUI_KEYS_NONE`（ファイルがない・鍵が 1 行もない）・`CUI_KEYS_LOAD_ERR`（読めない・形が違う）なら、1〜3 を見直す。管理API の `/status` の `cuiKeyCount` が鍵の数になる（admin が読んだ数）。
7. CUI を求める AP から端末が認証すると、auth のログの `AUTH_SUCCESS`・`REAUTH_SUCCESS` の `cui_kind` が `rotate`（固定にした加入者は `fixed`）になり、`cui` に返した値が出る（14.7）。`cui_kind` が `none` のままなら、12 章の「CUI が返らない」。

- 使うのをやめるときは、`.env` に `RADIUS_CUI=off` と書いて auth を作り直す。**鍵のファイルは消さない**（返した値から加入者を調べるのに要る。14.5）。

### 14.3 加入者ごとの設定

値の決め方は、加入者ごとに `rotate`（既定）か `fixed` を選ぶ。設定をしていない加入者（この版より前に登録した加入者を含む）は `rotate`。

| 方式 | 返す値 | 向く使い方 |
|---|---|---|
| `rotate` | 期間ごとに変わる値（鍵から作る）。範囲ごとに別の値 | ふつうはこちら。外の相手に、長い期間にわたって同じ利用者だと分かる値を渡さない |
| `fixed` | 決めた値。期間でも範囲でも変わらない（Operator-Name が付いていても同じ値） | テナントの中の仕組みが、利用者を決まった名前で見分けたいとき |

- 設定は、管理面の画面（aka-ossbss の加入者の画面）か、管理API の `PATCH /admin/v2/subscribers/{imsi}` で行う。登録のときには決められない（登録した加入者は `rotate` で始まる）。本文の `cui` は次のどちらか。

  ```json
  {"cui": {"mode": "fixed", "value": "alice@example.com"}}
  {"cui": {"mode": "rotate"}}
  ```

- 固定の値は 1〜64 文字で、英数字と `.` `_` `-` `@` だけ。回転の値の先頭の `~` は使えない（形だけで、回転の値と見分けられる）。
- **固定の値に秘密を入れない。** 値は AP と Accounting に流れ、auth のログ・セッション・監査ログにも残る。
- 同じ固定の値を、複数の加入者に付けられる（1 人が複数の端末を持つ場合）。重なりは断らない（テナントをまたいでも断らない。値は、その加入者のテナントの AP にだけ返る）。同じ値をいくつの加入者が持つかは、14.4 の調べ方で分かる。同じテナントの中で同じ値を 2 人以上に付けると、Accounting では、その値から加入者を決められない（14.6。ふだんは Class のセッションで決まるので、集計には響かない）。
- 変更は、その加入者の次の認証（高速再認証を含む）から効く。CUI の設定だけの変更では、高速再認証の文脈は消えない（13.6 のルールの変更と違い、次の認証をフル認証にしない）。つながっている端末のセッションと、AP が覚えている値は、次の認証まで前のまま。
- `terminated` の加入者は変えられない（6.1）。
- 今の設定は、加入者の読み出し（`GET /admin/v2/subscribers/{imsi}`）の `cui` に出る。`rotate` の加入者には、今の値 `current` と、その値が変わる時刻 `currentUntil` も出る。これは Operator-Name のない Access-Request に返す値で、加入者のルールのテナントが 1 つに決まり、admin が鍵を読んでいるときだけ出る（Operator-Name の付いた要求には別の値を返す。実際に返した値は、セッションの `cui` と auth のログで見る）。
- 変更は監査ログ `subscriber.update` に残り、`detail.cui` に前後の設定（固定の値を含む）が入る。

### 14.4 値から加入者を調べる

外の相手から「この CUI の利用者」と申告を受けたときなどに、値から加入者（IMSI）を調べる。相手が Access-Request に Operator-Name を付けていたなら、その値も一緒に聞いておく（回転の値の範囲を確かめるのに使う）。

| 値 | 調べ方 | さかのぼれる期間 |
|---|---|---|
| 回転の値（`~` で始まる 23 文字） | 鍵で戻す（IMSI と、その値を返していた期間が分かる）。下の 2 つの口 | 鍵のファイルにその鍵の行がある限り（14.5。13 か月は行を消さない） |
| 固定の今の値 | 索引から引き、加入者の今の設定がその値かを確かめる（今その値を持つ加入者）。下の 2 つの口 | 設定がある限り |
| 固定の前の値、削除した加入者の固定の値 | 監査ログ（`subscriber.update` の `detail.cui` の前後の値、`subscriber.delete` の内容）を値で探す | 監査ログの保存の期間（ノードのファイルは 14 日。それより前は aka-ossbss の側の監査ログ） |
| その認証で返した値 | セッション（`GET /admin/v2/sessions` の `cui`・`operatorName`）、auth のログ（14.7） | セッションは 24 時間、ログはノードで 2 週間 |

口は 2 つあり、同じ結果を返す。

**管理API `GET /admin/v2/cui/lookup`**（管理面の画面は、aka-provisioner を通してこの口を使う）。クエリは `cui`（必須）と `operatorName`（任意）。応答の項目は OpenAPI にある。当たらなければ `items` が空で返る。読み出しなので、aka-radius の監査ログには残らない（誰が調べたかは、呼び出した側の aka-ossbss が残す）。

**ノードの上のコマンド `cui decode`**（管理面が使えないときや、ノードの上で確かめるとき）。admin のコンテナで動かす。利用者を特定する操作なので、操作者（`-operator`）と理由（`-reason`）が必須で、監査ログ `cui.decode`（管理クライアントは `cli`）に、値・理由・結果を残す。

```bash
docker compose exec admin aka-radius cui decode -cui '<値>' -operator <操作した人> -reason '<理由>' [-operator-name <Operator-Name>]
```

- 回転の値は `~` で始まるので、シェルに展開されないように、値を引用符で囲む。
- `-operator-name` は、その値を受け取った相手が Access-Request に付けていた Operator-Name。付いていなかったなら省く。

回転の値の出力:

```
kind: rotate
imsi: 440100123456789
period: 2027-01-01T15:00:00Z to 2027-01-02T15:00:00Z
key indicator: 1
scope: tenant 42
subscriber exists: true
```

| 行 | 読み方 |
|---|---|
| `imsi` | その値を返した加入者 |
| `period` | その値を返していた期間（始まり以上、終わりより前。UTC で出る。例は日本時間の 1 月 2 日 0 時から 3 日 0 時） |
| `key indicator` | その値を作った鍵の印 |
| `scope` | 範囲を確かめられたか。`tenant <ID>` は、加入者の今のルールのテナントと、指定した Operator-Name の組が、値の範囲に合った。`not confirmed` は、合わなかった（下） |
| `subscriber exists` | その IMSI の加入者が今いるか（削除した加入者の値も戻せる） |

`scope` が `not confirmed` になるのは、次のどれか。どの場合も、`imsi` と `period` は鍵で戻した値で、正しい。

- Operator-Name が違う。Operator-Name の付いた要求に返した値なのに `-operator-name` を付けていない、付けた名前が違う（大文字と小文字、前後の文字まで同じにする）、付いていなかった要求の値なのに付けた。
- 値を返した後に、加入者のルールのテナントを変えた。
- 加入者を削除した（`subscriber exists: false`）。

固定の値の出力（今その値を持つ加入者。100 件まで）:

```
kind: fixed
subscribers: 2
imsi: 440100123456789
imsi: 440100123456790
```

- 回転の値で、戻せない値（でたらめな値、鍵の行を消した後の値）は、`error: cannot decode the value …` で終わる（調べたことは監査ログに残る。`result` が `not_decodable`）。鍵のファイルがない・読めない・鍵が 1 行もないときも誤りで終わる（`error: load the CUI keys: …`。これも監査ログに残る。`result` が `keys_unavailable`）。固定の値は、鍵のファイルがなくても調べられる。
- 固定の値で出るのは、今の設定がその値の加入者だけ。数（`subscribers`、管理API の `total`）も、確かめた後の数になる。
- 管理API の応答では、同じことが `scopeMatched`・`tenantId`・`subscriberFound`・`keysLoaded` に出る（`keysLoaded` が `false` なら、admin が鍵を読んでいない。14.2 の 5・6）。
- どちらの口も、テナントでは絞らない。ほかのテナントの加入者の IMSI を、テナントの利用者に見せないのは、管理面（aka-ossbss）の役目である。

### 14.5 鍵を保管する・足す

- 鍵のファイルの写しを取り、仮名の鍵のファイル（13.4）と同じ形で、**Valkey のバックアップとは別の場所**に、運用者だけが読める形で保管する（Valkey のバックアップには入らない。10 章）。
- **鍵のファイルを失うと、それまでの回転の値は戻せなくなる**（値から加入者を調べられない）。固定の値には影響しない。認証は止まらず、新しい鍵を作って読ませれば（14.2 の 1〜6）、CUI は返し続けられる（値は全部変わる）。鍵の印を前と違う値にしておくと、前の鍵の値を鍵の印で見分けられる。
- **鍵の行は 13 か月は消さない。** 値を作るのに使わなくなった行（最後の行でなくなった行）も、その鍵で作った値を戻すのに要る。消してよいのは、最後の行でなくなってから 13 か月を過ぎた行だけ（それより古い値も、行があれば戻せるが、保証しない）。鍵の印は 0〜15 の 16 個で、同じ印は 1 つのファイルに書けない。
- この鍵は加入者の鍵（Ki・OPc）ではない。漏れたときの害は、回転の CUI の値から IMSI と期間を読めることと、加入者の値を作れること（認証は通せない）。

鍵を足す（漏えいの疑いなど、理由のあるときだけ。定期には足さない）:

**鍵を足すと、読み直した時から、回転の加入者の全員の値が変わる**（期間の区切りを待たない）。外の相手からは、その時点で全員が別の利用者に見える。前の鍵の行を残している間は、前の値も戻せる。

1. 新しい鍵を**最後の行**に足す。鍵の印は、今のファイルにない値にする。前の行は消さない。

   ```bash
   docker compose exec -T auth aka-radius cui-key gen -indicator 2 | sudo tee -a cui/keys > /dev/null
   docker compose exec -T auth aka-radius cui-key check
   # keys: 2
   # issuing indicator: 2
   # result: OK
   ```

2. auth・acct・admin の 3 つに読み直させ、ログの `CUI_KEYS_RELOADED`（`count`・`issuing_indicator`）を 3 つとも確かめる。

   ```bash
   docker compose kill -s HUP auth acct admin
   docker compose logs --since 1m auth acct admin | grep CUI_KEYS
   docker compose up -d auth acct admin
   ```

3. 鍵のファイルの写しを取り直す（写しにない鍵で作った値は、ファイルを失うと戻せない）。

- 読み直しで読めない・形が違うときは、前の鍵のまま続ける（`CUI_KEYS_LOAD_ERR`、ERROR）。同じ鍵の印が 2 行あるのも誤りになる。ファイルがない・鍵が 1 行もないときも、前の鍵のまま続ける（`CUI_KEYS_NONE`。`keeps_previous` が `true`）。`SIGHUP` の前に `cui-key check` で確かめる。
- 3 つのコンテナは同じファイルを読む。auth だけに読み直させると、acct は新しい値を IMSI に戻せず（14.6）、admin は前の鍵の値を「今の値」として出し、新しい値から加入者を引けない。必ず 3 つに送る。
- 鍵のファイルはディレクトリごとマウントしているので、その場で書き換えても、置き換えても、読み直しで新しい中身を読む。

### 14.6 Accounting

NAS は、Access-Accept で受け取った CUI を Accounting-Request に付ける。acct は、Accounting の IMSI を決める手がかりに CUI を使う（6.3。順は、Class のセッション → 前の Accounting の記録 → CUI → User-Name。ふだんは Class のセッションで決まる）。回転の値も固定の値も、**その Accounting の刻印のテナントの中でだけ**使う（ほかのテナントに向けた値や、ほかのテナントの加入者の値を持ち込まれても、その加入者の利用に数えない）。

| Accounting の CUI | 使い方 |
|---|---|
| 回転の値 | 鍵で IMSI に戻し、範囲（その Accounting の刻印のテナントと Operator-Name の組）が、値を作ったときの範囲と合うものだけを使う。期間は見ない（期間をまたぐ長いセッションでも決められるように） |
| 固定の値 | その値を持ち、ルールに刻印のテナントを持つ加入者が 1 人だけのときに使う（同じテナントの中で同じ値を複数の加入者に付けていれば、CUI からは決めない。同じ値をほかのテナントの加入者が持っていても、混ざらない）。信頼する刻印のない Accounting（テナントが `0`）では使わない（ログは出ない） |
| NUL 1 オクテット | 「値を受け取っていない」の印なので、ないものとして扱う |

- `ACCT_CUI_SCOPE_MISMATCH` は、Accounting に付いてきた回転の値を戻したら、その Accounting の範囲（刻印のテナントと Operator-Name の組）に向けて作った値ではなかった、という知らせ（`acct_session_id`、`tenant_id`・`operator_name` は Accounting の側の値、`cui_imsi` は値から戻した加入者。その Accounting を集計した加入者ではない）。その CUI は使わず、`cui_imsi` の加入者の利用には数えない（ほかの手がかりで IMSI が決まれば、そちらで集計する）。レベルは場面で変わる。
  - **WARN**: Class のセッションがなく（セッションで IMSI が決まらなかった）、再送でもないとき。CUI が手がかりになるはずの場面で、使えなかった。ほかのテナントの AP が受け取った値（か、ほかの相手に向けた値）を付けた Accounting が来た、Accounting に刻印がない・信頼しない送信元（テナントが `0` になり、合わない。`ACCT_TENANT_UNKNOWN` も見る）、NAS が Access-Request と Accounting-Request で Operator-Name を同じに付けていない、のどれか。続けて出る `ACCT_IMSI_UNKNOWN`・`ACCT_SESSION_NOT_FOUND` と合わせて見る。
  - **DEBUG**: Class のセッションがあったとき（IMSI はセッションで決まっていて、CUI を使う場面でなかった）と、再送のとき。Access-Request と Accounting-Request で Operator-Name の付け方が違う NAS（片方にだけ付ける、値が違う）では、Accounting のたびにこれが出るが、集計には響かない（ログレベルを DEBUG にしたときだけ見える）。
- `ACCT_CUI_UNREADABLE`（DEBUG）は、回転の値の形だが読めなかった。`reason` が `no_key` なら acct が鍵を読んでいない、`decode` なら戻せなかった（でたらめな値、鍵の行を消した値、acct が読んでいない鍵の値）。`ACCT_CUI_LOOKUP_ERR`（ERROR）は、固定の値から加入者を引くときに Valkey を読めなかった。どちらも `acct_session_id` が付き、その CUI を使わないだけで、Accounting の処理は続ける。
- acct が鍵を読んでいなければ、回転の値からは決めない（ログは DEBUG の `ACCT_CUI_UNREADABLE` だけ）。acct の起動か読み直しのログが `CUI_KEYS_LOADED`・`CUI_KEYS_RELOADED` になっているかを見る。acct は、鍵のファイルがなくても、読めなくても起動する。

### 14.7 ログの見方

| `event_id` | コンテナ | レベル | 内容 |
|---|---|---|---|
| `CUI_KEYS_LOADED`・`CUI_KEYS_RELOADED` | auth・acct・admin | INFO | 鍵のファイルを読んだ（起動のとき・`SIGHUP`）。`count` が鍵の数、`issuing_indicator` が値を作るのに使う鍵の印 |
| `CUI_KEYS_NONE` | auth・acct・admin | WARN・INFO | 鍵がない（鍵のファイルがないか、鍵が 1 行もない）。鍵なしで続ける。auth で、CUI を返す設定（`requested`・`always`）なのに鍵を 1 つも読んでいないときだけ WARN（回転の加入者に CUI を返せない）。ほかは INFO。`keeps_previous` が `true` なら、前に読んだ鍵のまま続けている（`SIGHUP` のときに、ファイルがなかったか鍵が 1 行もなかった） |
| `CUI_KEYS_LOAD_ERR` | auth・acct・admin | ERROR | 鍵のファイルはあるが読めない・形が違う。起動のときなら auth と admin は起動しない（acct は鍵なしで起動する）。`SIGHUP` のときは前の鍵のまま続ける |
| `AUTH_SUCCESS`・`REAUTH_SUCCESS` | auth | INFO | `cui_kind` が返した CUI の種類（`rotate`・`fixed`。返さなければ `none`）。返したときは `cui` に値、Operator-Name が付いていたときは `operator_name` |
| `CUI_SKIPPED` | auth | DEBUG | 回転の加入者に、鍵がなくて CUI を返さなかった（`reason` は `no_key`）。認証ごとに出るので DEBUG にしてある（起動のときの `CUI_KEYS_NONE` で気づく） |
| `CUI_ISSUE_ERR` | auth | ERROR | 回転の値を作れなかった（CUI を付けずに Accept は返す） |
| `ACCT_CUI_SCOPE_MISMATCH` | acct | WARN・DEBUG | Accounting の回転の CUI が、その Accounting の範囲に向けた値でなかった（`cui_imsi` は値から戻した加入者）。セッションで IMSI が決まらず、再送でもないときだけ WARN（14.6） |
| `ACCT_CUI_UNREADABLE`・`ACCT_CUI_LOOKUP_ERR` | acct | DEBUG・ERROR | Accounting の回転の CUI を読めなかった（`reason` は `no_key`・`decode`）・固定の値から加入者を引けなかった（14.6） |

- auth の起動のログ（`auth起動開始`）の `cui`・`cui_period`・`cui_keys_file` で、設定を確かめられる。
- CUI が返らないとき（`cui_kind` が `none`）は、次の順に見る。
  1. auth の起動のログの `cui` が `off` でないか。
  2. `requested` なら、NAS が Access-Request に CUI を付けているか（付けていなければ返さない。AP の側の設定。確かめるだけなら、一時に `always` にして比べる）。
  3. その加入者が `rotate` なら、auth が鍵を読んでいるか（起動か読み直しのログ。`CUI_KEYS_NONE`・`CUI_KEYS_LOAD_ERR` でないか）。`fixed` の加入者には、鍵がなくても返る。
- `RADIUS_LOG_MASK_IMSI=true` にしても、`cui` と `operator_name` はマスクされない（`imsi`・`cui_imsi` はマスクされる）。
- 返した値は、IMSI と並べて auth のログに出る。値から、その認証を探すには:

  ```bash
  zcat -f logs_on_host/auth.log* | jq -c 'select(.cui == "<値>") | {time, event_id, imsi, tenant_id, operator_name, nas_identifier, session_id}'
  ```

  ノードのログは 2 週間で消える（9.1）。それより前の回転の値は、鍵で戻す（14.4）。
- 監査ログ（9.2）には、加入者の CUI の返し方の変更（`subscriber.update` の `detail.cui`）と、コマンドで値から加入者を調べたこと（`cui.decode`）が残る。前に付けていた固定の値を探すには:

  ```bash
  zcat -f audit/audit-*.jsonl* | jq -c 'select(.action == "subscriber.update" and .detail.cui.from.value == "<値>") | {time, operator, target, detail}'
  ```

### 14.8 戻したとき

| 場面 | 回転の値 | 加入者ごとの設定と固定の値 |
|---|---|---|
| Valkey を写しから戻した（鍵のファイルはそのまま） | 変わらない（Valkey に依らず、鍵と時刻から作る）。前の値も今までどおり戻せる | 写しの時点に戻る。**写しの後に変えた設定（回転 ⇔ 固定、固定の値）は元に戻る** |
| 鍵のファイルを写しから戻した（Valkey はそのまま） | 写しにある鍵で作った値は戻せる。写しの後に鍵を足していたなら、その鍵で作った値は戻せず、読み込んだ時から回転の値が全部変わる | 変わらない |
| 鍵のファイルを失った（写しもない） | それまでの値は戻せない。新しい鍵を作るまで、回転の加入者には CUI を返さない（14.5） | 変わらない |

- Valkey を戻した後は、写しの後に CUI の設定を変えた加入者を確かめて、設定し直す。aka-ossbss の毎日の突き合わせ（10 章）は、状態・取得先・ルールを台帳に合わせ直すが、CUI の設定は見ない。写しの後に変えた加入者は、aka-ossbss の側の監査ログ（か、戻す前に取っておいた `audit/` のファイルの `subscriber.update`）から拾う。
- 固定の値から加入者を引く索引は、加入者と一緒に写しの時点に戻る（食い違わない）。
- セッション（返した CUI の記録を含む）も写しの時点に戻る（10 章）。
