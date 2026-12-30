# D-02 Valkey データ設計仕様書 (r30)

- 対象: aka-radius が Valkey に置くデータ（キー、型、期限、項目、だれが書き・読むか、原子性）。
- 正: コード（下の表の「コード」の列）と設計概要 `docs/design-overview.md` §6（高速再認証の文脈は §8.6、Chargeable-User-Identity（CUI）は §8.7）。本書はその要約で、食い違えばコードを正とする。
- 関連: D-01 設計仕様書、D-09 Auth Server 詳細設計書（EAP の会話と判定）、D-10 Acct Server 詳細設計書（Accounting と利用の集計）、D-13 管理API 詳細設計書、運用ガイド `docs/operation-guide.md` の 10 章（バックアップと戻し）。

## 1. 全体方針

| 項目 | 内容 |
|---|---|
| 置き場所 | compose の `valkey`（`valkey/valkey:9.1.2`）。auth・acct・admin とコマンドが `valkey:6379` につなぐ（環境変数 `RADIUS_VALKEY_HOST`・`RADIUS_VALKEY_PORT`・`RADIUS_VALKEY_PASSWORD`）。ホストには `127.0.0.1:6379` だけに出す |
| 認証 | `requirepass`（`.env` の `VALKEY_PASSWORD`。空なら compose が起動を断る） |
| 永続化 | AOF（`appendonly yes`、`appendfsync everysec`）。バックアップはスナップショットを取るスクリプト（運用ガイドの 10 章） |
| メモリー | `maxmemory 1gb`、`maxmemory-policy noeviction`（あふれたら書き込みが誤りになる。黙って消さない）。見積もりは §5 |
| 構成 | 単一ノード。登録・変更・削除と Accounting と高速再認証の文脈の Lua は、スクリプトの中でキーを組み立てる（取得先ごとの数、固定の CUI の値の索引、利用の集計、索引、再認証 ID から引く文脈）ので、クラスターでは動かない |
| 置かないもの | 鍵（Ki・OPc）と SQN（取得先が持つ）、取得先の登録簿と証明書（ファイル。D-09）、管理クライアントのピン（ファイル）、CK・IK（auth のメモリーの中だけで使い、Valkey には書かない）、仮名と IMSI の対応表（持たない。仮名は鍵で IMSI に戻す。§2 の注記）、仮名の鍵（ファイル）、回転の CUI の値と、その値と IMSI の対応表（持たない。回転の値は鍵で作り、鍵で IMSI に戻す。§3.6）、CUI の鍵（ファイル） |
| 時刻の形 | 加入者と RADIUS クライアントの日時は RFC 3339（UTC、秒まで）。セッションと Accounting の時刻は Unix 秒。利用の集計の日は日本時間の `yyyymmdd` |

本PoC（eapaka-radius-server-poc）からの主な変更: 鍵と SQN の入った `sub:` と `policy:` を、状態・取得先・ルールを持つ `sub:` 1 つに置き換えた。加入者と RADIUS クライアントに索引（`subs`・`clients`）を足し、`SCAN` による一覧をやめた。セッションの索引を期限つきの Sorted Set にした。利用の集計・取得先ごとの数・遮断器の状態の報告・セッションの数を足した。監査ログの Stream を `audit` に改めた。仮名と高速再認証（2026-12）で、高速再認証の文脈（`reauth:`）を足した。Chargeable-User-Identity（2026-12）で、加入者の CUI の設定（`sub:` の `cui_mode`・`cui_value`）と、固定の値の索引（`cui:fixed:`）を足した。

## 2. キーの一覧

| キー | 型 | 期限 | 書く | 読む | コード |
|---|---|---|---|---|---|
| `sub:{imsi}` | Hash | なし | admin（管理API） | auth、admin、acct（Accounting の固定の CUI を確かめるときだけ） | `internal/subscriber` |
| `subs` | Sorted Set | なし | admin | admin | 同上 |
| `cnt:src:{sourceId}` | String（整数） | なし | admin | auth（登録簿の読み直し）、admin | 同上 |
| `cui:fixed:{値}` | Set | なし | admin（加入者の変更・削除の Lua） | acct（Accounting の固定の CUI から IMSI を決める）、admin（`GET /cui/lookup`）、コマンド `cui decode` | 同上 |
| `client:{ip}` | Hash | なし | コマンド `client` | auth、acct（パケットごと）、admin | `internal/clients`、`internal/radiussrv` |
| `clients` | Set | なし | コマンド `client` | admin、コマンド | `internal/clients` |
| `eap:{traceId}` | Hash | 60 秒（書くたびに延ばす） | auth | auth | `internal/auth/session` |
| `sess:{uuid}` | Hash | 24 時間（Start・Interim で延ばす） | auth（作る）、acct（更新・削除） | acct、admin | `internal/sessions`、`internal/acct/store` |
| `idx:sess:imsi:{imsi}` | Sorted Set | なし（メンバーごとの期限をスコアに） | auth、acct | admin | 同上 |
| `idx:sess:tenant:{tenantId}` | Sorted Set | 同上 | auth、acct | admin | 同上 |
| `stat:sessions` | Hash | なし | acct（1 時間ごとの掃除） | admin | `internal/sessions` |
| `acct:seen:{送信元 IP}:{NAS}:{Acct-Session-Id}` | Hash | 24 時間（受けるたびに延ばす） | acct | acct | `internal/acct/store` |
| `usage:{yyyymmdd}:{tenantId}:{imsi}` | Hash | その日の始まりから 8 日 | auth（`auth_ok`・`reauth_ok`）、acct | admin | `internal/usage`、`internal/acct/store` |
| `usage:idx:{yyyymmdd}` | Sorted Set | 同上 | auth、acct | admin | `internal/usage` |
| `stat:sources` | String（JSON） | なし | auth | admin | `internal/auth/source`（`status.go`） |
| `audit` | Stream | 件数の上限 | admin、コマンド | admin | `internal/audit` |
| `reauth:{再認証 ID}` | Hash | フル認証からの残りの時間（§4.6） | auth（置く・取り出して消す）、admin とコマンド `reauth clear`（消す） | auth | `internal/reauth`（加入者の Lua の中で消す断片は `internal/subscriber` が使う） |
| `reauth:imsi:{imsi}` | String | 同上 | 同上 | auth、admin | 同上 |
| `reauth:index` | Sorted Set | なし（メンバーごとの期限をスコアに） | auth、admin | admin（`/status` の数） | `internal/reauth` |

- 「admin」は管理API、「コマンド」は `aka-radius client …` などの運用のコマンド（admin のコンテナで動かす。運用ガイドの 4 章）。
- 管理API の口と、どのキーを読むかの対応は D-13 にある。
- 仮名のためのキーはない。仮名は IMSI を鍵のファイルの鍵で暗号化したもので、「仮名 → IMSI」の対応表を Valkey にもメモリーにも持たない（設計概要 §8.5、`internal/pseudonym`）。auth と acct は、受けた仮名を鍵で IMSI に戻す。Valkey を戻しても空にしても、発行済みの仮名は読める。鍵のファイルを失うと、発行済みの仮名はすべて読めなくなる。
- 回転の CUI のためのキーもない。回転の値は、IMSI・期間・範囲（刻印のテナントと Operator-Name の組）を CUI の鍵のファイルの鍵で暗号化したもので、認証のたびに auth が計算し、「値 → IMSI」の対応表を Valkey にもメモリーにも持たない（設計概要 §8.7、`internal/cui`）。acct と admin は、受けた値を鍵で IMSI に戻す。Valkey に置くのは、加入者ごとの設定（§3.1 の `cui_mode`・`cui_value`）と、固定の値の索引（§3.6）、その認証で返した値の控え（§4.2 の `sess:` の `cui`）だけである。

## 3. 永続のデータ

### 3.1 加入者 `sub:{imsi}`

IMSI（15 桁の数字）ごとに、状態・取得先・認可ポリシーのルールと、CUI の設定を持つ。テナントへの所属は持たない（aka-ossbss の台帳にある）。

| 項目 | 形 | 内容 |
|---|---|---|
| `state` | `active` / `inactive` / `terminated` | 状態。規則は aka-vecgen と同じ（設計概要 §6.2） |
| `state_changed_at` | RFC 3339 | 状態を変えた日時（登録のときは登録の日時） |
| `source_id` | 文字列 | 認証ベクターの取得先の ID（取得先の登録簿の `id`。必須） |
| `rules` | JSON の配列 | 認可ポリシーのルール（1〜32 件。§3.2） |
| `cui_mode` | `fixed`（あるときだけ） | CUI を固定の値で返す加入者にだけある。項目がなければ回転（`rotate`。既定） |
| `cui_value` | 文字列（あるときだけ） | 固定の値（1〜64 文字。英数字と `.` `_` `-` `@`）。`cui_mode` と組で書き、組で消す |
| `created_at`、`updated_at` | RFC 3339 | 登録と最後の変更の日時 |

- `state` か `source_id` のない `sub:`（本PoC の形のデータ）は、形の誤りとして扱う。auth はベクターを取らずに拒否し（`AUTH_SUBSCRIBER_INVALID`）、管理API は 500 を返す（段階 2-3 の G2。移し替えはしない）。
- 値の範囲（IMSI 15 桁、ルールの件数、NAS-Identifier・SSID の長さ、VLAN、Session-Timeout、CUI の固定の値の文字と長さ）は管理API で確かめてから書く（D-13、OpenAPI）。
- CUI の設定（設計概要 §8.7）は、回転（`rotate`）か固定（`fixed`）のどちらか。回転の加入者には `cui_mode`・`cui_value` の項目がない（CUI を足す前に登録した加入者も、項目がないので回転として読む。移し替えは要らない）。`cui_mode` が `fixed` でも `cui_value` が空なら、回転として読む。登録（`POST /subscribers`）では書かず（回転で始まる）、変更（`PATCH` の `cui`）で書く。回転に戻すと 2 つの項目を消す。
- 回転の値そのものは `sub:` に持たない（鍵で計算する。§2 の注記）。auth は、Access-Accept の前に状態を確かめ直すときに読んだ `sub:` の設定で、返す値を決める（高速再認証でも同じ）。そのため、設定の変更は次の認証から効く。

### 3.2 ルール（`rules` の要素）

| 項目 | 内容 |
|---|---|
| `tenantId` | 刻印のテナントの ID（1 以上。必須） |
| `nasId` | NAS-Identifier（253 バイトまで）。`*` はどれでも。大文字と小文字を区別する |
| `ssids` | SSID の配列（32 バイト・32 個まで）。`["*"]` はどれでも（ほかの SSID と混ぜられない）。大文字と小文字を区別しない |
| `vlanId` | 任意（1〜4094）。省くと Access-Accept に VLAN を付けない |
| `sessionTimeout` | 任意（1〜86400 秒）。省くと Session-Timeout を付けない |

評価（配列の順に見て、テナント・NAS-Identifier・SSID がすべて一致した最初のルールを採り、一致しなければ拒否する）は `subscriber.Match` で、D-09 に書く。本PoC の `default`（allow / deny）はない。

### 3.3 加入者の索引 `subs` と取得先ごとの数 `cnt:src:{sourceId}`

- `subs` は IMSI の Sorted Set（スコアはすべて 0）。`ZRANGEBYLEX` で辞書順の一覧と前方一致（管理API の `GET /subscribers` の `prefix` と `cursor`）、`ZLEXCOUNT` で数、`ZCARD` で全体の数（`/status`）を取る。
- `cnt:src:{sourceId}` は、その取得先を指している加入者の数。admin の `/status`・`/sources` に出し、auth は登録簿の読み直しで「加入者が指している取得先を消していないか」を確かめるのに使う（D-09）。

加入者・索引・数は、次の Lua で一度に書き換える（`internal/subscriber/store.go`）。

| 操作 | Lua の中ですること | 断る条件 |
|---|---|---|
| 登録 | `sub:` を書き、`subs` に足し、`cnt:src:{sourceId}` を 1 増やす | すでにいる |
| 変更（取得先・ルール・CUI の設定） | 取得先が変われば、前の数を 1 減らし新しい数を 1 増やす。CUI の設定を変えるなら、固定の値の索引を付け替える（下）。`updated_at` を書く。取得先かルールを変えるなら、その IMSI の高速再認証の文脈を消す（CUI の設定だけの変更では消さない） | いない、`terminated` |
| 状態の変更 | `state`・`state_changed_at`・`updated_at` を書き、高速再認証の文脈を消す（同じ状態なら何もせず、文脈も消さない） | いない、`terminated` から（戻しは reinstate だけ） |
| 戻し（reinstate） | `terminated` を `inactive` にする。高速再認証の文脈を消す | いない、`terminated` でない |
| 削除 | `sub:` を消し、`subs` から外し、数を 1 減らす。固定の CUI の加入者なら、その値の索引（`cui:fixed:{値}`）から IMSI を外す。高速再認証の文脈を消す | いない、`active` |

- 取得先が登録簿にあるかは、Lua の前に admin が確かめる（登録簿はファイルで、Valkey にない）。
- 削除してもセッションと利用の集計は消さない（期限で消える）。
- 高速再認証の文脈（§4.6）は、加入者を書き換えるのと同じ Lua の中で消す（`reauth:imsi:{imsi}` から今の再認証 ID を引き、`reauth:{再認証 ID}`・`reauth:imsi:{imsi}` を消し、`reauth:index` から外す）。止めた・ルールや取得先を変えた加入者が、手元の鍵だけで再認証できないようにするため（設計概要 §8.6）。変更（取得先・ルール）は、値が前と同じでも消す。登録では消さない（文脈がない）。
- CUI の設定だけの変更（`PATCH` に `cui` だけ）では、文脈を消さない。CUI は認証の可否に関わらず、auth が Access-Accept の前に加入者を読み直して値を決めるので、次の認証が高速再認証でも新しい設定の値を返せるため（設計概要 §8.7）。同じ変更に取得先かルールも入っていれば、文脈を消す。
- CUI の設定の変更では、同じ Lua の中で、前の設定が固定ならその値の索引から IMSI を外し（`SREM`）、新しい設定が固定なら `cui_mode`・`cui_value` を書いて新しい値の索引に IMSI を足す（`SADD`）。新しい設定が回転なら 2 つの項目を消す（`HDEL`）。加入者と索引を一度に書き換えるので、索引が加入者の設定とずれない。状態の変更と戻しは、CUI の設定と索引に触れない（止めた・`terminated` の加入者も、削除するまで索引に残る）。

### 3.4 RADIUS クライアント `client:{ip}` と索引 `clients`

RADIUS クライアントは MVP ではエッジ（のトンネルの IP）だけで、コマンド `aka-radius client add / update / remove` で書く（設計概要 §12、運用ガイドの 4 章）。管理API は読み出しだけで、共有シークレットは返さない。

| 項目 | 内容 |
|---|---|
| `name` | 名前（英数字と `.` `_` `-`、1〜64 文字） |
| `secret` | 共有シークレット（空白と制御文字を除く ASCII で 16〜128 文字）。平文で持つ（RADIUS の検証に要るため）。Valkey のバックアップの扱いに注意する |
| `trust_stamp` | `1` / `0`。`1` のクライアントが付けたテナントの刻印だけを使う（設計概要 §8.3） |
| `created_at`、`updated_at` | RFC 3339 |

- キーの IP は、auth・acct が送信元を引くときと同じ形に直してから書く（IPv4 は 4 つの数、IPv6 は短い形。IPv4 に写した IPv6 は IPv4。ゾーンつきは誤り）。
- `clients` は IP の Set で、一覧（`GET /clients`、`client list`）と数（`/status` の `clientCount`）に使う。追加・削除は `client:` と同じ Lua で行う。Valkey に直接書いたクライアントは索引にないので一覧に出ない（消して入れ直す）。
- auth・acct はパケットのたびに `HGET client:{ip} secret`と `trust_stamp`（刻印を使ってよいか）を引くので、変更はすぐに効く。登録のない送信元は、予備の共有シークレット（`RADIUS_FALLBACK_SECRET`。既定は空）がなければ捨てる（`RADIUS_NO_SECRET`）。予備の共有シークレットで受けた送信元は、刻印を信頼しない。
- 本PoC の `idx:client:{id}`・`seq:client`（ID の採番）と `vendor` の項目はなくした。

### 3.5 監査ログ `audit`

管理API とコマンドの変更の操作を 1 件ずつ `XADD` する（`MAXLEN ~ RADIUS_AUDIT_MAX_LEN`、既定 10000）。同じ内容を日ごとのファイル（`RADIUS_AUDIT_DIR` の `audit-YYYYMMDD.jsonl`）にも書く（D-04、運用ガイドの 9.2）。

| 項目 | 内容 |
|---|---|
| エントリ ID | Stream の ID（`{ミリ秒}-{連番}`）。時刻はここから求める |
| `operator` | 操作者（管理API は `X-Operator-Id`、コマンドは `-operator`） |
| `mgmt_client` | 管理クライアントの識別名（コマンドは `cli`） |
| `action` | 操作（例 `subscriber.create`） |
| `target` | 対象（IMSI、RADIUS クライアントの IP など。コマンド `cui decode` は、調べた CUI の値） |
| `detail` | 変更の内容（JSON の文字列） |
| `trace_id` | トレースID |

- 管理API の `GET /audit-logs` は `XREVRANGE` で新しい順に返す。
- Stream に書けなくても操作は成功のまま（`AUDIT_WRITE_ERR`）。コマンドは Valkey に届かないときもファイルには書く。

### 3.6 固定の CUI の値の索引 `cui:fixed:{値}`

固定の CUI の値から、その値を持つ加入者を引くための索引（設計概要 §8.7）。キーの `{値}` は固定の値そのもの（1〜64 文字。英数字と `.` `_` `-` `@`）、メンバーは IMSI の Set。

| 項目 | 内容 |
|---|---|
| 書く | admin だけ。加入者の変更と削除の Lua（§3.3）の中で、`sub:` と一度に書き換える。ほかから直接は書かない |
| 読む | admin の `GET /cui/lookup` とコマンド `cui decode`（値から加入者を引く。100 件まで。テナントでは絞らない）、acct（Accounting に付いた固定の CUI から IMSI を決める。刻印のテナントで絞る。D-10） |
| 期限 | なし。最後のメンバーを外すと、Valkey がキーを消す |

読み方（`internal/subscriber/store.go` の `fixedCUI`。どの読み手も同じ）:

1. `SCARD` で索引のメンバーの数を取る。0 なら「いない」。
2. 1,000 件までなら `SMEMBERS` で全部を読み、IMSI の辞書順に並べる。それより多ければ `SSCAN` で一部だけを読む（順は決まらない）。
3. 読んだ IMSI ごとに、加入者の今の設定を `HMGET sub:{imsi} cui_mode cui_value rules` で読み（パイプラインでまとめて）、**`cui_mode` が `fixed` で `cui_value` がその値の加入者だけを残す**。そうでない IMSI（加入者がいない、設定が変わっている）は返さず、数（`total`）からも引く。索引は書き換えない。
4. テナントで絞る読み方（acct の `FixedCUIForTenant`）では、さらに、ルール（`rules`）にそのテナントを持つ加入者だけを残す。
5. 残った IMSI を上限の件数で切って返す。`total` は残った加入者の数。

- 同じ値を複数の加入者に付けられる（1 人が複数の端末を持つ場合）ので、Set にしている。値は一意でなくてよく、テナントをまたいで同じ値になることも断らない。索引はテナントを持たない（テナントは、読むときに加入者のルールで絞るか、呼び出し側が台帳で絞る）。
- 手順 3 の確かめは、索引に残った IMSI を返さないためにある。ふだんは、加入者の変更・削除の Lua が索引を `sub:` と一度に書き換えるので、ずれない。ずれるのは、索引を知らない前の版の aka-radius に戻している間に加入者を消した・設定を消した場合など（前の版の Lua は索引に触れない）。残ったメンバーは害がない（返さない）が、消えもしない。
- acct は、信頼する刻印のある Accounting でだけ固定の値を使う。その値を持ち、ルールに刻印のテナントを持つ加入者が 1 人だけ（手順 4 の後の `total` が 1）のときに、その IMSI を使う。いない・2 人以上なら CUI からは IMSI を決めない。同じ値をほかのテナントの加入者が持っていても、数に入らない（回転の値と同じく、その Accounting の刻印のテナントの中でだけ使う。設計概要 §8.7）。
- 管理API の `GET /cui/lookup` とコマンド `cui decode` は、テナントで絞らずに、今その値を持つ加入者を返す（どのテナントの加入者かは、台帳を持つ aka-ossbss が絞る）。
- 索引にあるのは「今その値を持つ加入者」だけである。値を付け替えた・回転に戻した・削除した加入者は、その Lua の中で前の値の索引から外れる。前の値は監査ログ（`subscriber.update` の `cui` の前後の値、`subscriber.delete` の内容。D-04 §7）で調べる。
- 回転の値（`~` で始まる 23 文字）の索引はない（鍵で戻す。§2 の注記）。`~` は固定の値に使えない文字なので、形だけで固定の値と見分けられる。
- Valkey をバックアップから戻すと、`sub:` の設定と索引は同じ時点の中身に一緒に戻る（写しの後の CUI の設定の変更は、ルールの変更と同じく戻る。運用ガイド 14.8）。Valkey に `sub:` を直接書いた加入者は索引にないので、値から引けない（管理API で設定し直す）。

## 4. 一時のデータ

### 4.1 EAP の会話 `eap:{traceId}`

EAP の会話（Access-Request の往復）の間、状態とベクターから導いた値（高速再認証では、文脈から取り出した値）を持つ。キーのトレースID は、State 属性の値・ログの `trace_id`・取得先への `X-Trace-ID` に同じ値を使う（UUID。最初の Access-Request で作る）。

| 項目 | 内容 |
|---|---|
| `imsi` | IMSI。永続 ID はその IMSI、仮名は鍵で戻した IMSI、高速再認証は文脈の IMSI。端末に ID を求めている間（`WAITING_IDENTITY`）は空 |
| `identity` | 鍵の導出に使う端末の Identity（最後の AT_IDENTITY か EAP-Response/Identity。再同期でも使う）。端末が送ったままの値（realm つき）で、仮名で始めたときは仮名、再認証 ID で始めたときは再認証 ID（IMSI には置き換えない。RFC 4187 §7） |
| `eap_type` | `23`（EAP-AKA）/ `50`（EAP-AKA'） |
| `stage` | 状態機械の状態（`NEW`・`WAITING_IDENTITY`・`IDENTITY_RECEIVED`・`CHALLENGE_SENT`・`REAUTH_SENT`。D-09）。`REAUTH_SENT` は、高速再認証の要求（AKA-Reauthentication）を送って応答を待っている |
| `permanent_id_requested` | AT_PERMANENT_ID_REQ で永続 ID を求めたか |
| `fullauth_id_requested` | AT_FULLAUTH_ID_REQ で仮名か永続 ID を求めたか（再認証 ID を受けて、高速再認証をしないとき） |
| `asked_identity`、`asked_imsi` | AKA-Identity で ID を求めるときに書く。`asked_identity` は、求める直前に端末が出していた Identity（送ったままの値）。`asked_imsi` は、それが期限を過ぎた仮名（`RADIUS_PSEUDONYM_MAX_AGE` に 0 以外を設定したとき）だった場合に、鍵で戻せた IMSI（そうでなければ空）。端末が求めに応じなかったときのログ（`EAP_CLIENT_ERROR` の `identity`・`imsi`。D-04）に出すだけで、判定と認証には使わない |
| `source_id` | ベクターを取った取得先（再同期で同じ取得先に要求する） |
| `tenant_id`、`rule_index` | ベクターを取る前の判定で使った刻印のテナントと、採ったルールの番号 |
| `vlan_id`、`session_timeout` | 採ったルールの値（Access-Accept に付ける。0 なら付けない） |
| `cui_requested`、`operator_name` | 会話の最初の Access-Request に Chargeable-User-Identity の属性が付いていたか（`1` / `0`。値は問わない。NAS が CUI を求める印）と、その Operator-Name（印字できる ASCII で空白のない 1〜253 オクテットのものだけ。なければ・形が違えば空）。会話の状態を作るとき（フル認証の最初の要求、ID を求める最初の要求、高速再認証の開始）に書き、後からは書き換えない。Access-Accept を返すときに、最後の Access-Request に印や Operator-Name が付いていなければ、この値を使う（設計概要 §8.7） |
| `rand`、`autn`、`xres` | 取得先から受けた値（16 進） |
| `k_aut`、`msk` | 導いた K_aut と MSK（16 進）。CK・IK（CK'・IK'）は書かない。高速再認証では `k_aut` は文脈の K_aut で、`msk` は空（MSK は応答を確かめた後に導き、そのまま Access-Accept に載せる） |
| `next_reauth_id` | 端末に渡した次の再認証 ID の `@` より前（渡していなければ空）。認証が成功したら、この ID で文脈を置く（§4.6） |
| `k_encr`、`reauth_key` | K_encr と、再認証の MSK の導出に使う鍵（EAP-AKA は MK、EAP-AKA' は K_re）。16 進。次の再認証 ID を渡したときと、高速再認証の間だけ持つ（渡していなければ空）。文脈に置く材料で、会話の間（60 秒まで）は `k_aut`・`msk` と同じく包まずに持つ |
| `counter`、`nonce_s` | 進行中の高速再認証で送った AT_COUNTER の値と AT_NONCE_S（16 進）。応答の確かめと MSK の導出に使う |
| `reauth_count`、`full_auth_at` | 進行中の高速再認証の、文脈から写した値（フル認証の後に済んだ再認証の回数、フル認証の時刻の Unix 秒）。成功したら、次の文脈に引き継ぐ |
| `resync_count` | 再同期の回数（上限 1。設計概要 §7.3） |

- 書くたびに期限を 60 秒に戻す。Access-Accept を返すとき、拒否するとき（判定・検証・再同期の上限など）は消す。それ以外は期限で消える。
- 会話の流れと、いつどの項目を書くかは D-09。

### 4.2 セッション `sess:{uuid}` と索引

Access-Accept のときに auth が作り、Class 属性に UUID を入れる。acct が Accounting で更新し、Stop で消す。Class のセッションがないときは、acct が Start・Interim で作り直すことがある（下の注記）。

| 項目 | 書く時 | 内容 |
|---|---|---|
| `imsi`、`tenant_id` | Accept（作り直しでは Start・Interim） | IMSI と刻印のテナント |
| `nas_ip` | Accept、Start・Interim | 送信元（エッジのトンネルの IP） |
| `nas_identifier` | Accept、Start・Interim | AP の NAS-Identifier（エッジの奥の AP を見分ける） |
| `start_time` | Accept、Start（作り直しでは今から Acct-Session-Time を引いた時刻） | 開始の時刻（Unix 秒） |
| `last_update` | Accept、Start・Interim | 最後に更新した時刻 |
| `calling_station_id`、`client_ip`、`acct_id` | Start・Interim | Calling-Station-Id、Framed-IP-Address、Acct-Session-Id |
| `seconds`、`input_octets`、`output_octets` | Start・Interim | Accounting の最後の累計（Gigawords を含む。表示用） |
| `cui` | Accept（返したときだけ） | Access-Accept で返した CUI の値（回転の値か固定の値）。返さなかった認証のセッションには項目がない |
| `operator_name` | Accept（あったときだけ） | Access-Request の Operator-Name。なければ項目がない |

- 期限は 24 時間で、Start・Interim のたびに延ばす。
- 索引 `idx:sess:imsi:{imsi}`・`idx:sess:tenant:{tenantId}` のメンバーはセッションの UUID、スコアはセッションの期限の時刻（Unix 秒）。auth の作成は `MULTI` で `sess:` と両方の索引を書き、acct の更新・削除は §4.3 の Lua の中で索引も直す。
- 期限を過ぎた索引のメンバーは、管理API が読むとき（`ZREMRANGEBYSCORE`）と、acct の起動のときと 1 時間ごとの掃除で消す。掃除はテナントの索引のメンバーを数えて `stat:sessions`（`count`、`counted_at`）に書く（`/status` の `sessionCount`）。メンバーがなくなった索引は Valkey が消す。
- Class のセッションが消えていて（Access-Accept を経ないつなぎ直し、期限切れ、auth の作成の失敗）、Start・Interim で IMSI が分かれば、acct が §4.3 の Lua の中でセッションを作り直す（`imsi`・`tenant_id` は Accounting で決めた値、索引も書く。段階 6-5）。Class がない・IMSI が分からない・Stop のときは作らない（利用の集計だけを行う。D-10）。
- `cui`・`operator_name` は、その認証で何を返したかの控えで、管理API の `GET /sessions` に出す（`cui`・`operatorName`。設計概要 §8.7 の「どこまでさかのぼれるか」）。auth が作成の `MULTI` の中で書き、acct の更新は触れない（Start・Interim で延ばしても残る）。acct が作り直したセッションには、この 2 つの項目がない（Access-Accept を経ていないので、返した値が分からない）。
- 本PoC の `idx:user:{imsi}`（期限も掃除もない Set）はなくした。

### 4.3 Accounting の重複の判定 `acct:seen:…`

キーは `acct:seen:{送信元の IP}:{NAS-Identifier（なければ NAS-IP-Address）}:{Acct-Session-Id}`（エッジの奥の AP の間で Acct-Session-Id が重ならないように）。

| 項目 | 内容 |
|---|---|
| `last` | 最後に受けた種類（`start` / `interim` / `stop`） |
| `sec`、`in`、`out` | 前回の累計（時間、受信・送信のオクテット。Gigawords を含む） |
| `imsi`、`tenant` | 集計に使った IMSI とテナント（次の Accounting で、刻印やセッションがないときに使う） |

1 つの Accounting-Request につき 1 つの Lua（`internal/acct/store/record.go` の `accountScript`）で、次をまとめて原子的に行う（段階 2-4 の J2）。

1. `last` と今回の種類で重複と順序の誤りを判定する（Start の重複、Stop の後の Stop、同じ累計の Interim は重複）。
2. Class のセッションがあれば、その IMSI とテナントを読む。IMSI はセッション → `acct:seen` → 要求の属性から決めた IMSI（Chargeable-User-Identity → User-Name）の順、テナントは信頼する刻印 → `acct:seen` → セッション → `0` の順に決める。要求の属性からの IMSI は、acct が Lua を呼ぶ前に決めて、1 つの値として渡す。CUI が付いていれば先に見る（回転の値は CUI の鍵で戻し、範囲が合うものだけ。固定の値は、信頼する刻印があり、その値を持ってルールに刻印のテナントを持つ加入者が 1 人だけのとき。§3.6）。CUI から決まらなければ User-Name を見る（永続 ID の形ならその IMSI、仮名なら鍵のファイルの鍵で戻した IMSI。再認証 ID などは読めないので空）。細部は D-10。
3. 今回の累計から前回の累計を引いて増分を出す（減っていれば今回の値をそのまま増分にする）。
4. 重複でなく、IMSI と日が決まれば、利用の集計（§4.4）に足し込み、索引に足す。
5. `acct:seen` の累計・種類・IMSI・テナントを書き、期限を 24 時間に戻す。
6. セッションがあれば、Start・Interim では項目と期限と索引のスコアを延ばし、Stop ではセッションを消して索引から外す。Class があってセッションがなく、Start・Interim で IMSI が決まれば、セッションを作り直してから同じように書く。

判定の規則と、増分・日の決め方の細部は D-10。累計は Lua の数（倍精度）で扱うので、1 つのセッションで 2^53 まで正確である。

### 4.4 利用の集計 `usage:{yyyymmdd}:{tenantId}:{imsi}` と索引 `usage:idx:{yyyymmdd}`

課金レコードの材料として、日本時間の日・テナント・IMSI ごとに数える（課金レコード §5.2）。

| 項目 | 足す時 | 値 |
|---|---|---|
| `auth_ok` | auth の Access-Accept（フル認証） | 1 |
| `reauth_ok` | auth の Access-Accept（高速再認証） | 1 |
| `sessions` | Accounting-Start（重複でないもの） | 1 |
| `seconds` | Interim・Stop | Acct-Session-Time の増分 |
| `in_octets`、`out_octets` | Interim・Stop | 受信・送信のオクテット（Gigawords を合わせた値）の増分 |

- 日は、auth は受け取った時刻、acct は Event-Timestamp（なければ・1 時間以上先なら受け取った時刻）の日本時間の日付。7 日より前の日には足し込まない。
- テナントの分からない Accounting はテナント `0` で数える。
- 集計のキーと索引の期限は、その日の始まりから 8 日（7 日分を取り出せるように 1 日余裕を持たせる）。
- 索引は `{tenantId}:{imsi}` の Sorted Set（スコア 0）で、管理API の `GET /usage` が辞書順のページ送りに使う。
- auth の `auth_ok`・`reauth_ok` は `MULTI` で `HINCRBY`・`EXPIREAT`・`ZADD` を行う。acct の足し込みは §4.3 の Lua の中で行う。
- `auth_ok` はフル認証の成功だけを数える（課金レコードの「認証の成功」。仮名で始めたフル認証も入る）。高速再認証の成功は `reauth_ok` に別に数え、管理API の `/usage` の `reauthOk` に出す（設計概要 §10.2）。高速再認証をしたことのない日・IMSI のキーには `reauth_ok` の項目がなく、0 として読む。

### 4.5 遮断器の状態 `stat:sources`

auth のプロセスの中にある取得先ごとの遮断器の状態を、admin が `/status`・`/sources` に出すための報告（段階 2-5 の K4）。auth が状態の変わったときと 30 秒ごとに、まるごと書き換える。

```json
{"reportedAt":"2026-10-29T01:23:45Z","sources":{"vecgen":{"state":"closed","since":"2026-10-29T00:00:00Z"}}}
```

`reportedAt` が古ければ、auth が止まっているか Valkey に書けていない（運用ガイドの 3 章）。

### 4.6 高速再認証の文脈 `reauth:{再認証 ID}`・`reauth:imsi:{imsi}` と索引 `reauth:index`

フル認証（と高速再認証）の成功のときに、端末に渡した次の再認証 ID で auth が置く。次の認証が再認証 ID で始まったら、auth が取り出して（消して）使う（設計概要 §8.6、D-09）。再認証 ID を渡す設定（`RADIUS_IDENTITY_ISSUE` が `reauth`・`both`。既定は `none`）のときだけ作られる。

| キー | 中身 |
|---|---|
| `reauth:{再認証 ID}` | 文脈（Hash）。キーの再認証 ID は `@` より前の 23 文字（先頭の 1 文字は EAP-AKA が `4`、EAP-AKA' が `8`。残りは乱数 16 オクテットの base64url 22 文字） |
| `reauth:imsi:{imsi}` | その IMSI の今の再認証 ID（String）。文脈は IMSI ごとに 1 つで、IMSI から文脈を消すのに使う |
| `reauth:index` | 文脈のある IMSI の Sorted Set（スコアは文脈の期限の時刻の Unix 秒）。管理API の `/status` の `reauthContextCount` に使う |

`reauth:{再認証 ID}` の項目:

| 項目 | 内容 |
|---|---|
| `imsi` | IMSI |
| `eap_type` | `23`（EAP-AKA）/ `50`（EAP-AKA'）。再認証 ID の先頭の文字の方式と違えば、高速再認証をしない |
| `keys` | 包んだ鍵（base64。下の「鍵の包み方」） |
| `counter` | 次の高速再認証で送る AT_COUNTER の値（フル認証の後は 1。成功のたびに 1 増える） |
| `count` | フル認証の後に済んだ高速再認証の回数（上限 `RADIUS_REAUTH_MAX_COUNT`。既定 32） |
| `tenant_id`、`rule_index` | フル認証のときの刻印のテナントと、採ったルールの番号。高速再認証のときの値と違えば、フル認証にする |
| `full_auth_at` | フル認証の時刻（Unix 秒）。期限の起点で、高速再認証を重ねても変わらない |

鍵の包み方（`internal/pseudonym` の `SealSecret`・`OpenSecret`）:

- 包むのは、再認証の MSK の導出に使う鍵（EAP-AKA は MK 20 オクテット、EAP-AKA' は K_re 32 オクテット）‖ K_encr 16 オクテット ‖ K_aut（EAP-AKA は 16、EAP-AKA' は 32 オクテット）をつないだもの。Ki・OPc ではなく、1 回のフル認証から導いた期限つきの鍵である。
- 包む鍵は、仮名の鍵のファイルの鍵（発行に使う、最後の行の鍵）から HKDF-SHA256 で導いた AES-256-GCM の鍵（仮名の鍵そのものは使わない）。付け足しのデータは `{再認証 ID}|{IMSI}` で、別の再認証 ID や IMSI の文脈に写しても開けない。
- `keys` の値は、鍵の印 1 オクテット ‖ ノンス 12 オクテット ‖ 暗号文とタグ、を base64（パディングなし）にしたもの。開けるときは、鍵の印に当たる鍵をファイルから選ぶ（鍵を入れ替えても、古い鍵の行が残っていれば開ける）。
- 鍵のファイルは Valkey のバックアップとは別に保管するので、Valkey のバックアップだけでは文脈の鍵を取り出せない。鍵のファイルがなければ、auth は文脈を置かない（再認証 ID を渡す設定で鍵のファイルがなければ、auth は起動しない）。

期限:

- `reauth:{再認証 ID}` と `reauth:imsi:{imsi}` の期限は、フル認証の時刻 ＋ `RADIUS_REAUTH_MAX_AGE`（既定 24 時間。2026-12-06 に実機での確かめの後に、この値のままと決めた。設計概要 §17.1 の PR16）までの残りの秒。高速再認証を重ねても延びない。残りが 1 秒に満たなければ置かない（auth は Access-Accept を返すが、`REAUTH_ISSUED` は出さない）。
- `reauth:index` に期限はない。メンバーは、文脈を取り出す・消すときに外す。期限で消えた文脈のメンバーは、admin が `/status` で数える前に `ZREMRANGEBYSCORE` で外す。

操作はどれも 1 つの Lua で原子的に行う（`internal/reauth/reauth.go`）。

| 操作 | だれが・いつ | Lua の中ですること |
|---|---|---|
| 置く | auth。次の再認証 ID を渡した認証が成功し、Access-Accept を返すとき | その IMSI の前の文脈（別の再認証 ID）があれば消す。`reauth:{再認証 ID}` を書いて期限を付け、`reauth:imsi:{imsi}` に再認証 ID を期限つきで書き、`reauth:index` に IMSI を期限のスコアで足す |
| 取り出す | auth。再認証 ID で認証が始まったとき | `reauth:{再認証 ID}` を読んで消す（1 回で使い切り）。`reauth:imsi:{imsi}` がその再認証 ID を指していれば、それも消して `reauth:index` から外す。なければ空を返す |
| 消す | admin（`DELETE /subscribers/{imsi}/reauth`）と、ノードの上のコマンド `aka-radius reauth clear`（同じ `Store.DeleteByIMSI`） | `reauth:imsi:{imsi}` から再認証 ID を引き、両方のキーを消して `reauth:index` から外す |
| 加入者の変更の中で消す | admin。加入者の変更・状態の変更・戻し・削除（§3.3） | 加入者の Lua の終わりに、上の「消す」と同じことをする |

- 取り出した後に、包んだ鍵を開けない・項目の形が違うと分かったときも、文脈は消えたままである（auth はフル認証にする。D-06）。
- 取り出した文脈で高速再認証が成功すると、次の再認証 ID で新しい文脈を置く（`counter`・`count` を 1 増やし、`full_auth_at` はそのまま）。回数の上限に達する回には次の再認証 ID を渡さないので、文脈は残らない。失敗・拒否・フル認証への切り替えでは、文脈は消えたままで、次のフル認証の成功で新しく置く。
- 置けなくても Access-Accept は返す（次の認証はフル認証になる）。
- 再認証 ID を渡さない設定に切り替えると、auth は発行済みの再認証 ID を受けても文脈を取り出さない。残っている文脈は期限で消える。
- エッジの IP や台数は、キーにも項目にも入れない（フル認証と高速再認証が別のエッジを通ってもよい）。

## 5. メモリーの見積もり

規模（加入者 20 万、同時のセッション 20,000、ピーク 50 TPS）での見込み。規模の試験（段階 6）で測って直す。

| データ | 件数の目安 | 見込み |
|---|---|---|
| `sub:` と `subs` | 20 万件（ルール数件） | 約 100 MB |
| `cui:fixed:` | CUI を固定にした加入者の数（同じ値の加入者は 1 つのキーにまとまる）。回転の加入者の分はない | 未計測。1 件あたり 100〜200 バイトほどの見込み（キーの名前に値（64 文字まで）が入り、メンバーは IMSI 1 つ）。加入者 20 万をすべて固定にしても数十 MB |
| `usage:` と索引 | 1 日に使った IMSI の数 × 8 日（多くて 160 万件） | 数百 MB（約 250 バイト/件） |
| `sess:` と索引 | 20,000 件 | 約 10〜20 MB |
| `acct:seen:` | 24 時間に始まったセッションの数 | 数十 MB |
| `eap:` | ピーク 50 TPS × 数秒 | 1 MB 未満 |
| `reauth:` と索引 | `RADIUS_REAUTH_MAX_AGE`（既定 24 時間）の間にフル認証をした IMSI の数（多くて加入者の数）。再認証 ID を渡す設定のときだけ | 1 件あたり約 880 バイト、20 万件で約 168 MiB（実測）。1 件は Hash（8 項目。`keys` は 108〜146 文字。676〜753 バイト）＋ String（80 バイト）＋ 索引のメンバー（約 77 バイト） |
| `audit` | 10,000 件 | 数 MB |

- 高速再認証の文脈の分は、手元の検証環境で測った（2026-12-07。aka-mvpset の概要 §20.7）。実物の文脈 1 件は、Hash が 676 バイト（EAP-AKA）・753 バイト（EAP-AKA'）、IMSI から引く String が 80 バイト、索引が 1 要素あたり約 77 バイト。実物と同じ形の文脈 20 万件で、`used_memory` が 168 MiB 増えた（スナップショットは 68 MiB）。包んだ鍵の項目（`keys`）が Valkey の `hash-max-listpack-value`（64）より長く、Hash が小さい作り（listpack）にならないので、項目の長さからの机上の概算（100〜140 MB）より大きい。VPS の規模の試験（段階 6。高速再認証を足す前）の実測に足すと、加入者 20 万とセッション約 27 万件があるときで約 400 MiB になる。再認証 ID を渡す設定にするときは、`used_memory` を確かめてからにする。
- CUI の分は小さい。回転（既定）の加入者は Valkey に何も足さない（値は鍵で計算する）。固定にした加入者だけ、`sub:` に 2 つの項目（値の長さ＋数十バイト）と、索引の 1 件が増える。セッションは、CUI を返した認証の分だけ `cui`（回転は 23 文字、固定は 64 文字まで）と、Operator-Name があればその値が増える。どれも測っていない（机上の見込み）。
- 合計で 1 GB（`maxmemory`）に収まる見込み。`noeviction` なので、あふれると書き込みが誤りになり、auth は拒否、acct は Accounting-Response を返さない（D-06）。`INFO memory` の `used_memory` を監視する。

## 6. コンテナごとの使い方

| コンテナ | 主な操作 |
|---|---|
| auth | `client:` の `HGET`（共有シークレットと刻印の印）、`sub:` の `HGETALL`（判定と Accept の前の再確認。再確認で読んだ CUI の設定で、返す値を決める）、`eap:` の読み書き、Accept で `sess:`・索引・`usage:` を書く、再認証 ID で始まった認証で `reauth:` を取り出す、次の再認証 ID を渡した認証の Accept で `reauth:` を置く、`stat:sources` を書く、登録簿の読み直しで `cnt:src:` を読む |
| acct | `client:` の `HGET`、Accounting ごとに `accountScript`（`acct:seen:`・`sess:`・索引・`usage:`）、1 時間ごとに索引の掃除と `stat:sessions`。User-Name の仮名と回転の CUI は鍵のファイルで IMSI に戻すので、そのために Valkey は引かない。信頼する刻印のある Accounting に固定の形の CUI が付いていたときだけ、`cui:fixed:` の `SCARD`・`SMEMBERS` と、そのメンバーの `sub:` の `HMGET`（今の設定とルールの確かめ。§3.6）を引く（Lua の外。読めなければその CUI を使わずに続ける。D-06）。`reauth:` は使わない |
| admin | 加入者の Lua（その中で `reauth:` を消し、`cui:fixed:` を付け替える）と読み出し、`cui:fixed:` の読み出し（`GET /cui/lookup`）、`sess:`・索引・`usage:`・`clients`・`client:`・`stat:sources`・`stat:sessions`・`cnt:src:` の読み出し、`reauth:` を消す口、`reauth:index` の掃除と数、`audit` の読み書き。admin は仮名の鍵のファイルを読まない（文脈の鍵は開けない）。CUI の鍵のファイルは読む（加入者の今の回転の値を計算し、回転の値を IMSI に戻すため。Valkey には書かない） |
| コマンド | `client` が `client:`・`clients` の Lua と `audit`。`admin-cert create` が `audit`。`reauth clear` が `reauth:` と `audit`。`cui decode` が `cui:fixed:` とそのメンバーの `sub:`（固定の値）か、`sub:`（回転の値を戻した IMSI の加入者）の読み出しと `audit`。`cui-key` は Valkey を使わない |

- 接続はプロセスごとの go-redis の接続プール（auth・acct は接続 3 秒・コマンド 2 秒のタイムアウト、プール 10）。Valkey に届かないときの動きは D-06。

## 改訂履歴

| 版数 | 日付 | 内容 |
|------|------|------|
| r1 | - | 初版 |
| r2 | - | Shared Secret優先順位、Trace ID統合 |
| r3 | 2025-12-30 | EAPコンテキストにresync_count/permanent_id_requestedフィールド追加、セッションTTL超過時の動作明記、Go構造体更新 |
| r4 | 2026-01-12 | EAPコンテキスト構造体の変更: eap_type/autn/k_aut/msk追加、ck/ik削除。CK/IK非保存方針（セキュリティ上の理由）を明記。セクション4のデータアクセスフローに鍵導出処理の説明追加。 |
| r5 | 2026-01-20 | Accounting重複検出キャッシュ追加: セクション1プレフィックス一覧に`acct:seen:`追加、セクション3にサブセクションG新設 |
| r6 | 2026-01-20 | UUID仕様明記: セクション3.D/3.EにUUIDフォーマット（RFC 4122準拠、36文字）・生成パッケージ・検証方法を追記。Session UUIDとTrace IDの関係を明記。セッションTTL更新タイミングを「Interim受信ごと」から「Start/Interim受信時にリセット」に修正。 |
| r7 | 2026-01-21 | stageフィールド値明記: セクション3.Dにstageフィールドで使用する状態名一覧を追記（D-03/D-09との整合性確保）。旧仕様値（"identity"/"challenge"）の非推奨を明記。 |
| r8 | 2026-01-26 | SQN競合制御明記: セクション2.Aの`sqn`フィールド備考にCAS更新を追記、WATCH/MULTIによる原子更新方式の補足説明を追加 |
| r9 | 2026-01-27 | idx:userクリーンアップ方針追記: セクション3 F項にAdmin TUIでの読み取り時クリーンアップ方針を明記 |
| r10 | 2026-02-18 | 実装との整合: PolicyDoc→Policy型名変更、PolicyRuleフィールド更新（SSID/Action/TimeMin/TimeMax）、rulesのJSONサンプル更新、stage値を小文字に変更しmodel.Stage型として定義されている旨を明記、Go構造体定義例からredisタグ除去（ストア層変換方式の補足追記）、全コンストラクタシグネチャ追記 |
| r11 | 2026-02-27 | PolicyRule構造を実装コードに合わせて修正: フィールドをNasID/AllowedSSIDs/VlanID/SessionTimeoutに変更、JSONサンプルをNAS-ID/SSIDマッチング＋VLAN・セッションパラメータ形式に更新、Go構造体定義例も同期 |
| r12 | 2026-10-04 | 実装コードとの突き合わせによる修正: (1) 2.C 認可ポリシー: `nas_id` はワイルドカード不可の完全一致（大文字小文字区別）に訂正し、JSON例の `nas_id` "*" を削除。`allowed_ssids` の `"*"`・大文字小文字無視、評価順序（配列順で最初の一致）、SSID抽出、`default` の欠落・不正値（deny扱い）、ポリシー不在・JSON不正時のReject、`vlan_id`（JSON文字列、Tunnel属性3種）・`session_timeout`（>0で付与）、default allow時は属性なし、を明記 (2) 2.A: SQN更新は CAS ではなく単純な HSET（+32、再同期は SQN_MS+32、12桁小文字hex）であることに訂正し、テストベクターモード時のSQN扱い（`sqn` のみの Hash 作成を含む）を追記。`created_at` の形式を明記 (3) 2.B: name/vendor はサーバー未使用、Valkeyエラー時もフォールバックすることを明記 (4) 3.D: stage は大文字の `EAPState` 値で保存されることに訂正（実際に書かれる値を明記）、格納形式・TTLリセット・削除タイミング・書き込みの流れを追記 (5) 3.E: 各フィールドの書き込みタイミングを Auth Accept 時の作成を含めて訂正、実装に無い `ACCT_SESSION_EXPIRED` を削除し Start/Interim/Stop の不在時動作を実装どおりに記載 (6) 3.F: SADD は Auth Server の Accept 時であることを明記、Admin TUI の SCAN フォールバックを追記 (7) 3.G: 重複検出ロジックを実装どおりに訂正（Interim の `no_start_received` が実質出力されない点、Stop重複時は以降の処理をスキップ） (8) 4: 各サーバーのフローを実装に合わせて修正（Acct Server は idx:user に SADD しない、Accounting-On/Off を追記） (9) 1: 接続・認証・永続化設定を compose に合わせて修正、Type列追加、`stats:global` 未使用を注記 (10) 5: `pkg/model` の利用状況を明記し、Valkey と直接対応する各アプリの redis タグ付き構造体を追記。D-04 r19 の event_id 全面整合に合わせて修正（2.E の不在時動作の注記から実装に存在しない event_id 名 `ACCT_SESSION_EXPIRED` を削除し、TTL超過・未作成とも `ACCT_SESSION_NOT_FOUND` である旨に修正） |
| r13 | 2026-10-04 | acct-server の Interim シーケンス判定修正の反映: 3.E Acct Server のセッション処理で、Interim も `sess:{UUID}` の存在を確認し、不在時は `ACCT_SESSION_NOT_FOUND` を出力してセッションを作成しない（`imsi` を持たない Hash が作られる問題を解消）ことに修正、TTLの記述を補足。3.G 重複検出ロジックの Interim を実装どおりに修正（1回の GET で判定してから SET、値なしは `no_start_received`、`stop` は新設の `interim_after_stop` として `ACCT_SEQUENCE_ERR` を出力し処理継続。「`no_start_received` が出力されない」実装上の制約の記載を削除）。4 Acct Server の Interim フローを更新。D-10 の参照セクション番号を修正（5.6→5.8） |
| r14 | 2026-10-04 | テストベクターモードでも加入者登録を必須にした Vector API の実装修正の反映（2.A）: テストベクターモードで置き換えるのは Ki/OPc/AMF だけで、`sub:{IMSI}` の取得・`sqn` の解析と書き戻し・エラー処理は通常モードと同じ（未登録は404、Valkeyエラー・書き戻し失敗は500、`sqn` 解析エラーも500）に修正。既定 SQN `ff9bb4d0b607` へのフォールバック、`sqn` だけを持つ Hash の作成、`TEST_SQN_PERSIST_ERR` の記述を削除し、旧実装で作られた `sqn` だけの Hash の扱いを注記。SQN更新方式の注記に、書き戻し失敗時・未登録時の扱いがテストベクターモードでも同じである旨を追記 |
| r15 | 2026-10-04 | ポリシーの `nas_id` で `"*"` を任意の NAS に一致させた Auth Server の実装修正の反映（2.C）: `nas_id` の説明を「`"*"` 単独は任意の NAS-Identifier（NAS-Identifier が無い場合を含む）に一致、部分一致は行わない、それ以外は完全一致（大文字小文字区別）」に改め、r12 で記載した「ワイルドカード不可」を削除。JSON 例に `nas_id` `"*"` のルールを追加し、評価順（個別のNASのルールを前に置く）を説明。評価ロジック2に `nas_id` / `allowed_ssids` の一致条件を追記。5 の `PolicyRule.NasID` のコメントを `pkg/model` の更新後のコメントに合わせて修正 |
| r16 | 2026-10-04 | auth-server の trace_id 引き継ぎの実装修正の反映: 3.D の UUID の「生成」を、State属性の無い初回 Access-Request で生成し、以降は UUID 形式の State属性の値をそのまま Trace ID とする（ハンドラー層のログを含め1回の認証で同じ値。UUID 形式でない State は新規 UUID）記述に修正、4章の処理フロー 1. の Trace ID の「生成」を「決定」に修正 |
| r17 | 2026-10-04 | acct-server の重複 Interim の event_id 分離の実装修正の反映（3.G）: 重複・順序異常の検出ロジックで、直前と同一の `interim:{input}:{output}` の Interim（重複）に出力する event_id を `ACCT_DUPLICATE_START` から `ACCT_DUPLICATE_INTERIM` に変更（重複 Start は従来どおり `ACCT_DUPLICATE_START`） |
| r18 | 2026-10-04 | SQN競合制御の実装（Lua による `sqn` の比較・置き換え、競合時のやり直し最大3回、HTTP 409）の反映（2.A、5.2）: `sqn` フィールドの備考と「SQN更新方式（現行実装）」を、単純な HSET による後勝ちから、Lua スクリプト（`CompareAndSetSQN`。EVALSHA）で読んだ値と一致するときだけ書き換える方式に改めた。スクリプト本体、比較は `sqn` フィールドのみ・大文字小文字を正規化しない・キー不在時は作成しないこと、ベクター計算を書き換え成功後に行う順序、競合時のやり直し（1〜10ms待機、最大3回、`SQN_CONFLICT_RETRY`）と上限超過・期限切れ時の 409（`SQN_CONFLICT_ERR`）、再同期のやり直しで同期済みとみなす場合、書き換え後のベクター計算失敗時は SQN が進んだままになること、守る性質（IMSIごとに一意・単調増加）、WATCH/MULTI 設計からの経緯を記載。「WATCH/MULTI による CAS・リトライ・HTTP 409 は実装していない」の記述を削除。残っている制約として Admin TUI の加入者編集が `sqn` を上書きし巻き戻りうること（別PRで対応予定）を追記。5.2 ストア層変換方式の補足の Vector API の書き戻し方法を更新 |
| r19 | 2026-10-04 | Admin TUI の加入者編集による `sqn` の上書き（巻き戻り）を解消した実装修正の反映（2.A、4、5.2）: r18 で「残っている制約」として記載した Admin TUI による `sqn` の上書きを解消済みとし、「Admin TUI からの書き込み（加入者編集）」に改めた。Lua スクリプト（`updateSubscriberScript`）で存在チェックと更新をまとめて行うこと、SQN を変更していないとき（大文字小文字の違いだけを含む）は `ki` / `opc` / `amf` だけを更新し `sqn` を書き換えないこと、変更したときは編集開始時の値と一致する場合だけ更新し一致しなければ何も更新しないこと、加入者が削除されていればキーを作らないこと、新規作成・CSVインポートは例外であることを記載。`sqn` フィールドの備考を補足。Hex表記の「入力どおりに保存する」を「大文字に正規化して保存する」に訂正。4 の Admin TUI のデータアクセスと 5.2 ストア層変換方式の補足に編集時の Lua スクリプトを追記 |
| r20 | 2026-10-06 | `sess:{UUID}` に `nas_identifier`（NAS-Identifier）を追加した実装修正の反映: radsecproxy 等のプロキシ経由では `nas_ip`（送信元IP）がプロキシのIPになり NAS を区別できないため。Auth Server が Accept 時にポリシー評価に使った NAS-Identifier を書き、Acct Server が Start / Interim で NAS-Identifier があれば上書きする（なければ残す）。§2 のフィールド表・処理フロー・§5 の構造体を更新し、`nas_ip` がプロキシ経由ではプロキシのIPになる旨を追記 |
| r21 | 2026-10-07 | Admin TUI の加入者・RADIUSクライアント・認可ポリシーの store と validation を pkg に移した実装修正（Provisioning API（D-13）と共通で使うため。E-03 r11）の反映: §2.A の Admin TUI の加入者編集の実装箇所を `pkg/masterdata/subscriber.go` に、§5.2 のストア層変換方式の補足を `pkg/masterdata` に修正し、作成・変更を Lua スクリプトで原子的に行う旨を追記。Admin TUI の `internal/model` は廃止して `pkg/model` に統合 |
| r22 | 2026-10-08 | Provisioning API（D-13）の実装の反映: §2 の冒頭に Provisioning API も同じキー・形式で読み書きすること、§2.A に Provisioning API からの加入者の変更（`SubscriberStore.Patch`。`sqn` を指定しなければ触れない、指定した場合は比較せずに書き換える）、§4 に「Provisioning API」のアクセスパターン（CRUD、PATCH・PUT、`ListPage` による一覧、`/status` の件数、連動しない操作）を追加 |
| r23 | 2026-10-08 | RADIUSクライアントにサーバー採番の ID を導入（D-13 r5）: §1 のキー一覧に `idx:client:`（ID → IP の索引、String）と `seq:client`（採番のカウンター）を追加。§2.B に `id` フィールドと「IDと索引」（作成・上書き・IP の変更・削除の Lua、ID からの取得、起動時の採番 `EnsureIDs`、simwifi での確認）を追加。§4 の Admin TUI / Provisioning API のアクセスパターン、§5.1 の `RadiusClient` に `ID` を追加。Auth / Acct Server の `client:{IP}` の参照は変更なし |
| r24 | 2026-10-09 | Provisioning API の監査ログとセッションの参照（D-13 r6、API 0.3.0）: §1 のキー一覧に `audit:prov`（Stream）を追加し、§2.H（監査ログの写し。フィールド、XADD の MAXLEN、読み出し、メモリの目安）を新設。§3.F の注記に Provisioning API は索引を掃除しないことを、§5.1 の `pkg/model` の利用元に Provisioning API と `Policy` / `PolicyRule`（`pkg/masterdata` で使用。r21 以降の実態に合わせる）を、§4 の Provisioning API に監査ログの読み書きと `GET /sessions` の読み出し（`pkg/masterdata.SessionStore`）、`/status` の `sess:*` の件数を追記 |
| r25 | 2026-10-10 | 加入者の停止の印（一時停止・再開）を追加: §2.C の `policy:{IMSI}` にフィールド `status`（`active` / `suspended`。ないときは `active`）を加え、Auth Server の扱い（`suspended` はルールを評価せずに Reject・`AUTH_SUBSCRIBER_SUSPENDED`、不正値は安全側に Reject）と「停止の印」の節（書き込むのは停止・再開の操作だけ、ポリシーの保存・置き換えでは残る、CSV の取り込みの扱い、削除で消える、次の認証から効く、停止中も SQN は進む）を追加。§3 の Auth Server の処理フロー、Admin TUI・Provisioning API の操作（`PolicyStore.SetStatus`、PUT の応答の `status`）、§4 の `pkg/model.Policy` と Auth Server の `Policy` に `Status` を追記 |
| r26 | 2026-10-12 | PoC セット（eapaka-pocset）の品質改善のステップ 3（Go 1.27.2 への更新とイメージの版の固定）の反映: 接続方式の Valkey コンテナのイメージを `valkey/valkey:9.0` → `valkey/valkey:9.1.2` に |
| r27 | 2026-10-29 | MVP の段階 2-6 で改版（設計概要 §17.2）: MVP の作りに合わせて全面的に書き直した。キーの一覧を設計概要 §6.1 とコードに合わせ（`sub:` を状態・取得先・ルールに、`policy:`・`idx:user:`・`idx:client:`・`seq:client`・`audit:prov` をなくし、`subs`・`cnt:src:`・`clients`・`idx:sess:imsi:`・`idx:sess:tenant:`・`stat:sessions`・`stat:sources`・`usage:`・`usage:idx:`・`audit` を足した）、キーごとに書く・読むコンテナと原子性（Lua・MULTI）を書いた。`acct:seen:` を NAS ごとの Hash（前回の累計を持つ）に、`eap:` に取得先・テナント・ルール・Identity の項目を、`sess:` にテナントと累計を足した。Valkey の `maxmemory` を 1 GB にし、メモリーの見積もりを書いた。Go の構造体の写しと、Admin TUI・Provisioning API・Vector Gateway のアクセスの流れを削った |
| r28 | 2026-11-18 | MVP セットの段階 6-5 の Accounting のセッションの作り直し（aka-mvpset の確認事項 C6-4。受入試験の予行で、PMKSA のキャッシュのつなぎ直しのように Access-Accept を経ない Accounting が `ACCT_SESSION_NOT_FOUND`（WARN）を出し続けたため）の反映: §4.2 にセッションの作り直し（Start・Interim で、Class のセッションがなく IMSI が分かるとき。`imsi`・`tenant_id`・`start_time` の書く時）、§4.3 の手順 6 |
| r29 | 2026-12-06 | 仮名と高速再認証（設計概要 §8.5・§8.6、§17.1 の「仮名と高速再認証で決めたこと」）の反映: §2 のキーの一覧に `reauth:{再認証 ID}`・`reauth:imsi:{imsi}`・`reauth:index` を足し、仮名は Valkey に持たない（対応表なし）ことを書いた。§4.6 を新設（文脈の項目、鍵の包み方、期限、置く・取り出す・消すの Lua）。§3.3 の加入者の Lua に、変更・状態の変更・戻し・削除で文脈を消すことを足した。§4.1 の `eap:` に `fullauth_id_requested`・`next_reauth_id`・`k_encr`・`reauth_key`・`counter`・`nonce_s`・`reauth_count`・`full_auth_at` と状態 `REAUTH_SENT` を足し、`imsi`・`identity` の説明を改めた。§4.4 の利用の集計に `reauth_ok` を足し、`auth_ok` はフル認証だけとした。§4.3 に User-Name の仮名を鍵で戻すこと、§5 のメモリーの見積もりに文脈の分（未計測の概算）、§1・§6 に関わる記述を足した。同じ日に、実機での確かめの後に決めたこと（設計概要 §17.1 の PR15・PR16・PR17）を反映した: §4.1 の `eap:{traceId}` に `asked_identity`・`asked_imsi`（`EAP_CLIENT_ERROR` のログ用）を足し、§4.6 の既定の注記を決めた形に 2026-12-09: §5 の高速再認証の文脈のメモリーを、机上の概算から実測（20 万件で 168 MiB。aka-mvpset の概要 §20.7）に改めた（版は上げていない） |
| r30 | 2026-12-30 | Chargeable-User-Identity（CUI）を足した（設計概要 §8.7）: §3.1 の `sub:{imsi}` に `cui_mode`・`cui_value`（固定にした加入者だけ。回転の加入者は項目なし）、§3.3 の加入者の Lua（変更で固定の値の索引を付け替える、CUI の設定だけの変更では高速再認証の文脈を消さない、削除で索引から外す）、§3.6 を新設（固定の値の索引 `cui:fixed:{値}`。Set、メンバーは IMSI。読むときに加入者の今の設定で確かめ、索引に残った IMSI は返さない。acct は刻印のテナントで絞る）。§2 のキーの一覧に `cui:fixed:{値}` を足し、回転の値は Valkey に持たない（鍵で計算し、鍵で戻す）ことを書いた。§4.1 の `eap:{traceId}` に `cui_requested`・`operator_name`、§4.2 の `sess:{uuid}` に `cui`・`operator_name`（あるときだけ）、§4.3 の IMSI の決め方（セッション → `acct:seen` → CUI → User-Name）、§5 のメモリーの見積もり（固定の値の索引は固定にした加入者の分だけ。未計測）、§1・§3.5・§6 に関わる記述を足した |
