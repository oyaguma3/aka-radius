# aka-radius 設計概要

- 作成日: 2026-10-25
- 状態: Chargeable-User-Identity（CUI）を足した版（2026-12。§8.7、決めたことは §17.1 の終わり。MVP セットの v1.6.0 に入れる）。もとは MVP セット（aka-mvpset）の v1.3.0（タグ `mvpset-v1.3.0`。2026-12）に含まれる版。仮名と高速再認証を足した（§8.5・§8.6、決めたことは §17.1 の終わり）。VPS と実機 2 種で確かめた（aka-mvpset の概要 §18.17）。もとは MVP セットの v1.0.0（タグ `mvpset-v1.0.0`。2026-11）に含まれる版。段階 6 の規模の試験と受入試験の予行を通した（aka-mvpset の概要 §18.14）。段階 6-5 で決めたことは §17.1。経緯: 段階 2（2-1〜2-6）を終えた（2026-10-29）。§18 の確認事項は 2026-10-26 にすべて推奨案で合意した（§3.2 の決定事項 1〜13）。段階 2 で決めたことは §17.1 に記録した。本書は決定事項と段階の記録として残し、今の作りの細部はコード・OpenAPI・運用ガイド・改版した D-文書を正とする（§17.2）。
- 置き場所: 2026-10-27（MVP セットの段階 1）に、aka-mvpset の `docs/nodes/aka-radius.md` から本リポジトリの `docs/design-overview.md` に移した。本PoC の D-文書の体系は履歴ごと引き継ぎ、MVP の変更は本書にまとめる（段階 0 の進め方 S4。§17.2）。
- 対象: EAP-AKA / EAP-AKA' の RADIUS サーバー aka-radius（もとは eapaka-radius-server-poc。以下「本PoC」）。
- 関連:
  - aka-mvpset の[要件と構成の概要](https://github.com/oyaguma3/aka-mvpset/blob/main/docs/requirements-overview.md)（以下「概要」）: §5（配置）、§6.2〜§6.4（加入者のデータ・状態・台帳）、§8（テナントの刻印と認可）、§13（ログ）、§17.1（改修）、§19 の 5（未決。§19 にあった 3 と 4 は本書の決定事項 2・10 で決めた）
  - 認証ベクターAPI の契約（以下「契約」）: [av-api-contract.md](https://github.com/oyaguma3/aka-mvpset/blob/main/docs/av-api-contract.md)。とくに §16.2（aka-radius の改修 R1〜R7）
  - 課金レコード: [charging-records.md](https://github.com/oyaguma3/aka-mvpset/blob/main/docs/charging-records.md) §5.2・§8.1（利用の集計）
  - aka-vecgen の設計概要: aka-vecgen の [`docs/design-overview.md`](https://github.com/oyaguma3/aka-vecgen/blob/main/docs/design-overview.md)（状態の値と口、管理クライアントのピン、監査ログの書き出しをそろえる）
  - 本PoC: D-01（設計仕様書）、D-02（Valkey のデータ）、D-04（ログ）、D-08（インフラと運用）、D-09（auth-server）、D-10（acct-server）、D-12（vector-gateway）、D-13（Provisioning API 0.4.0）。段階 2-6 で改版・廃止した（§17.2。今の文書は[ドキュメント一覧](aka-radius_ドキュメント一覧_r77.md)）

## 1. 位置づけ

```
[エッジ（radsecproxy）] ──RADIUS/UDP（サービス用の WireGuard）──> auth（1812）・acct（1813）
                                                                  ────────── aka-radius ────────── Valkey
                                                          auth ──mTLS──> 取得先（aka-vecgen、他の実装）
[aka-provisioner] ──mTLS（サービス用の WireGuard）────────> 管理API（9444）
[運用者] ──SSH（運用用の WireGuard と踏み台）──> コマンド（RADIUS クライアント、取得先の登録簿）
```

- aka-radius は鍵（Ki・OPc）を持たない。認証のたびに、IMSI ごとに決めた取得先から契約に従って 1 ベクターを取る（概要の決定事項 5、契約の決定事項 3）。
- IMSI ごとに、状態・取得先 ID・認可ポリシーを持つ（概要 §6.2）。テナントへの所属は持たない（aka-ossbss の台帳にある）。
- テナントはエッジが付けた刻印（VSA）で判定する（概要 §8）。RADIUS クライアントはエッジ（のトンネルのアドレス）だけ。
- 課金レコードのために、IMSI・テナント・日ごとの利用の集計を作る（課金レコード §5.2）。
- 管理API の呼び出し側は aka-provisioner だけで、全権として扱う。

## 2. 範囲

| 区分 | 内容 |
|---|---|
| 対象 | EAP-AKA / EAP-AKA' のフル認証、仮名と高速再認証（§8.5・§8.6）、認証ベクターの取得（取得先の登録簿、取得先ごとの遮断器）、テナントの刻印による認可、Access-Accept の属性（MSK、VLAN、Session-Timeout、Class）、Accounting とセッション、重複応答のキャッシュ、利用の集計、管理API、監査ログ |
| 対象外 | 鍵と SQN（aka-vecgen などの取得先の役目）、Admin-TUI と CSV の一括投入（一括投入は aka-ossbss のジョブが 1 件ずつの管理API を呼ぶ。概要 §10）、EAP-SIM、公開鍵で暗号化された永続 ID（IMSI Privacy Protection。受けたら拒否する）、EAP-Nak（方式の切り替え）、EAP-Key-Name、AT_RESULT_IND、CoA / Disconnect、冗長化、IPv6 の RADIUS クライアント |

## 3. 決定事項

### 3.1 概要・契約・課金レコードで決めたこと

| # | 内容 | 出どころ |
|---|---|---|
| 1 | 鍵を持たない（vector-api を廃止）。Admin-TUI を廃止し、管理API で運用する（一部はコマンド）。Gin を外す。aka-vecgen 以外の取得先も並べて使える | 概要の決定事項 5 |
| 2 | 状態は Active / Inactive / Terminated（aka-vecgen と同じ規則。独立に管理） | 決定事項 6・7、概要 §6.3 |
| 3 | 取得先は IMSI ごとに必須。PLMN ごとの既定値は持たない。取得先とのつなぎ方は mTLS に限る | 決定事項 17 |
| 4 | テナントは VSA（Vendor-Id は環境変数で既定 32473、Vendor-Type 1、値はテナントの ID の 10 進の文字列）で判定する。「刻印を信頼する」の印のある RADIUS クライアントの刻印だけを使い、2 つ以上なら拒否する。テナントの条件があるルールで刻印がなければ拒否する。NAS-Identifier の前方一致は使わない | 決定事項 11・29、概要 §8 |
| 5 | 認可ポリシーはルールの配列。ルールはテナント（必須）、NAS-Identifier（`*` 可）、SSID、VLAN、Session-Timeout を持ち、テナント・NAS-Identifier・SSID がすべて一致した最初のルールを採る | 決定事項 12、概要 §6.2・§8.2 |
| 6 | セッションに刻印のテナントの ID を残す。重複応答のキャッシュを持つ。一覧の索引、一括取得、セッションの複数 IMSI の取得を持つ | 概要 §6.2・§6.4・§17.1 |
| 7 | ログの IMSI のマスクの既定をオフにする | 決定事項 26 |
| 8 | EAP-AKA' では `EAP_AKA_PRIME` で CK'・IK' を受け取り、自分では導出しない。`anId` を送る。応答の値の長さを確かめる。結果の分類は契約 §9.3。再同期の回数に上限を設ける。取得先ごとのタイムアウトは既定 3 秒で、再試行しない | 契約の決定事項 3・4・6・9・10、§16.2 |
| 9 | 利用の集計（IMSI・テナント・日ごと）を Valkey に 7 日持ち、管理API で取り出せるようにする | 課金レコードの決定事項 20、§5.2 |
| 10 | 状態の値は小文字の `active` / `inactive` / `terminated`、変更は `PUT …/state`、戻しは `POST …/reinstate`（理由が必須）。管理クライアントのピンはファイルにして `SIGHUP` で読み直す。監査ログは Stream と日ごとの JSONL | aka-vecgen の決定事項 2・7・9 |

### 3.2 本書で決めたこと

| # | 内容 | 決定日 |
|---|---|---|
| 1 | 1 つのモジュール `github.com/oyaguma3/aka-radius` にまとめ、コマンド `aka-radius` のサブコマンド `auth`・`acct`・`admin` を別々のコンテナで動かす（同じイメージ）。環境変数の接頭辞は `RADIUS_`（§4。確認事項 C1） | 2026-10-26 |
| 2 | vector-gateway は auth に取り込み、取得先ごとに接続と遮断器を持つ（§7.2。C2。概要 §19 で未決だったもの） | 2026-10-26 |
| 3 | 取得先の登録簿はファイルにして `SIGHUP` で読み直し、管理API は読み出しだけにする。使用中の取得先を消す読み直しは受け付けない。EAP-AKA' のネットワーク名は全体で 1 つ（`RADIUS_EAP_AKA_PRIME_NETWORK_NAME`、既定 `WLAN`）。方式は Identity の先頭の文字で決め、NAK による切り替えは扱わない（§7.1・§7.2。C3） | 2026-10-26 |
| 4 | 状態・刻印・認可ポリシーは、ベクターを取る前（最初の要求）に確かめる。Accept の前に状態だけもう一度確かめる（§8.1。C4） | 2026-10-26 |
| 5 | ルールに一致しないときは拒否する。本PoC の `default`（allow / deny）はなくす（§6.2・§8.2。C5） | 2026-10-26 |
| 6 | RADIUS クライアントはコマンドで管理し、管理API は読み出しだけにする（共有シークレットは返さない）（§11.2・§12。C6） | 2026-10-26 |
| 7 | 重複応答のキャッシュは auth と acct のプロセスのメモリーに持ち、30 秒保つ（§9。C7） | 2026-10-26 |
| 8 | IMSI は RADIUS の User-Name ではなく、EAP の Identity（EAP-Response/Identity と AT_IDENTITY）から取る（§8.1。C8） | 2026-10-26 |
| 9 | 再同期は 1 回の EAP の会話で 1 回まで（§7.3。C9。契約の決定事項 9） | 2026-10-26 |
| 10 | ログは Docker の `fluentd` のログドライバーと Fluent Bit でアプリごとのファイルに書き、日ごとに圧縮してノードで 2 週間持つ。データ面の aka-vecgen も同じ Fluent Bit に送る。監査ログは Stream と日ごとの JSONL で、Fluent Bit を通さない（§13。C10。概要 §19 で未決だったもの） | 2026-10-26 |
| 11 | 利用の集計は、Accounting の累計をセッションに持ち、増分の計算と足し込みを 1 つの Lua で行う。Gigawords と Event-Timestamp を扱う。刻印のないパケットはテナント `0` として集計する（§10.2。C11） | 2026-10-26 |
| 12 | セッションの IMSI とテナントの索引は Sorted Set（スコアは期限）にし、読むときと 1 時間ごとに期限切れを消す（§10.1。C12） | 2026-10-26 |
| 13 | 各コンテナのループバックに healthcheck の口（Valkey に届くか）を置く（§5。C13） | 2026-10-26 |

## 4. 技術方針

- 言語は Go 1.27.5。Go Workspace の 7 つのモジュールを、1 つのモジュール `github.com/oyaguma3/aka-radius` にまとめる。コマンドは 1 つ（`aka-radius`）で、サブコマンド `auth`・`acct`・`admin` をそれぞれ別のコンテナで動かす（同じイメージ。§18 の C1）。
- 環境変数の接頭辞は `RADIUS_`（§18 の C1）。
- 外部依存: `layeh.com/radius`、`github.com/oyaguma3/go-eapaka`、`github.com/redis/go-redis/v9`、`github.com/sony/gobreaker`、`github.com/google/uuid`。Gin（管理API・vector-gateway・vector-api・`pkg/httputil`）、resty（`net/http` に置き換える）、tview・tcell（Admin-TUI）、`wmnsk/milenage`（vector-api）は外す。
- HTTP は `net/http` のメソッドつき ServeMux、JSON は `encoding/json/v2`、ログは `log/slog`。
- auth と acct の中で重なっている部分（RADIUS の受信と検証、共有シークレットの解決、Valkey の接続）を 1 つのパッケージにまとめる。
- 要求ごとの期限（既定 4 秒。取得先のタイムアウト 3 秒より長く、エッジの再送の間隔 5 秒より短く）と、同時に処理する要求の上限（既定 256）を設ける。本PoC はどちらも持たず、取得先が遅いと goroutine が積み上がる。
- ブランチの流儀（feature → develop（squash）→ main）と D-文書の改版の規則は、本PoC のまま引き継ぐ。

## 5. 待ち受け

| 口 | ポート | 待ち受けるアドレス | 認証 |
|---|---|---|---|
| 認証（auth） | 1812/udp | サービス用の WireGuard のアドレス（エッジのトンネルの IP からだけ受ける） | 共有シークレット、Message-Authenticator 必須 |
| Accounting（acct） | 1813/udp | 同上 | 共有シークレット、Request Authenticator |
| 管理API（admin） | 9444/tcp | サービス用の WireGuard のアドレス（aka-provisioner から） | mTLS（管理クライアントのピン） |
| healthcheck | 各コンテナのループバック（`127.0.0.1:9090`、HTTP の `GET /healthz`） | コンテナの中だけ | なし（Valkey に届くかを返す。コマンド `aka-radius healthcheck` が叩く。段階 2-5 の K10） |

- 予備の共有シークレット（本PoC の `RADIUS_SECRET`）は既定で空にし、登録していない送信元のパケットは捨てる（概要 §5.3）。
- 取得先へは、auth のコンテナから mTLS でつなぐ。aka-vecgen とは、データ面のノードの中の共有の Docker のネットワークを使う。
- healthcheck の口を足すのは、本PoC が UDP と mTLS のために `pgrep` でしか確かめられなかったため。

## 6. データ（Valkey）

### 6.1 キーの一覧

| キー | 型 | TTL | 内容 | 本PoC からの変更 |
|---|---|---|---|---|
| `sub:{imsi}` | Hash | なし | `state`、`state_changed_at`、`source_id`、`rules`（JSON）、`created_at`、`updated_at`。CUI を固定にした加入者は `cui_mode`（`fixed`）と `cui_value`（§8.7。回転の加入者は項目なし） | もとの `sub:`（鍵と SQN）と `policy:` を置き換える |
| `subs` | Sorted Set | なし | IMSI の索引（辞書順。一覧と前方一致） | 新しく足す（本PoC は SCAN） |
| `cnt:src:{id}` | String | なし | 取得先ごとの加入者の数（登録・変更・削除の Lua で増減） | 新しく足す |
| `client:{ip}` | Hash | なし | RADIUS クライアント（`name`、`secret`、`trust_stamp`（`0`/`1`）、`created_at`、`updated_at`） | `trust_stamp` を足し、`vendor` を外す |
| `clients` | Set | なし | RADIUS クライアントの IP の索引（一覧と数。段階 2-5 の K2） | 本PoC の `idx:client:{id}`・`seq:client`（ID の採番）を置き換える |
| `stat:sources` | String（JSON） | なし | auth が報告する取得先ごとの遮断器の状態（`state`・`since`）と報告の時刻。状態が変わったときと 30 秒ごとに書く（`/status`・`/sources`。段階 2-5 の K4） | 新しく足す |
| `eap:{traceId}` | Hash | 60 秒 | EAP の会話の状態。本PoC の項目に、`tenant_id`、採ったルールの番号、`source_id`、`identity` を足す。仮名と高速再認証で、ID を求めた印、ID を求める前に端末が出していた Identity（`asked_identity`）とそれが期限を過ぎた仮名だったときに戻せた IMSI（`asked_imsi`。どちらもログに出すだけで、判定には使わない）、渡した次の再認証 ID、K_encr と再認証の鍵、進行中の高速再認証のカウンターと NONCE_S を足す（項目は D-02） | 項目を足す |
| `sess:{uuid}` | Hash | 24 時間（Start・Interim で延ばす） | セッション。`imsi`、`tenant_id`、`nas_ip`（エッジ）、`nas_identifier`、`calling_station_id`、`client_ip`、`acct_id`、`start_time`、`last_update`、Accounting の最後の累計（`seconds`・`input_octets`・`output_octets`。表示用）。Access-Accept で返した CUI（`cui`）と Access-Request の Operator-Name（`operator_name`）は、あるときだけ（§8.7） | `tenant_id` と累計を足す |
| `idx:sess:imsi:{imsi}`、`idx:sess:tenant:{id}` | Sorted Set | なし | セッションの索引。スコアはセッションの期限の時刻で、読むときと定期の処理で期限を過ぎたものを消す | 本PoC の `idx:user:`（TTL も掃除もない Set）を置き換える |
| `acct:seen:{送信元の IP}:{NAS-Identifier か NAS-IP-Address}:{Acct-Session-Id}` | Hash | 24 時間（受けるたびに延ばす） | Accounting の重複の判定（最後の種類）と前回の累計（時間・送受信の量）、IMSI、テナント（段階 2-4 の J2・J3） | NAS ごとに分け、累計を持たせる |
| `stat:sessions` | Hash | なし | acct が 1 時間ごとの掃除で数えたセッションの数と時刻（`/status`） | 新しく足す |
| `usage:{yyyymmdd}:{tenantId}:{imsi}` | Hash | 8 日 | 利用の集計（§10） | 新しく足す |
| `usage:idx:{yyyymmdd}` | Sorted Set | 8 日 | その日の集計のキーの索引（取り出しのページ送り） | 新しく足す |
| `audit` | Stream | 件数の上限 | 管理API とコマンドの監査ログ | `audit:prov` を改める |
| `reauth:{再認証 ID}` | Hash | フル認証からの残りの時間（既定 24 時間まで） | 高速再認証の文脈（§8.6） | 仮名と高速再認証で足す |
| `reauth:imsi:{imsi}` | String | 同上 | その IMSI の今の再認証 ID（文脈は IMSI ごとに 1 つ） | 同上 |
| `cui:fixed:{値}` | Set | なし | 固定の CUI の値から加入者を引く索引（メンバーは IMSI。加入者の変更・削除の Lua で保つ。§8.7） | CUI で足す |
| `reauth:index` | Sorted Set | なし（メンバーごとの期限をスコアに） | 文脈のある IMSI（`/status` の数） | 同上 |

- 鍵・SQN・vector-api のための `sub:` の項目はなくなる。
- 取得先の登録簿は Valkey に置かず、ファイルに置く（§7.1）。
- Valkey は AOF（`everysec`。本PoC のまま）、`noeviction`、`requirepass`。`maxmemory` は 1 GB に上げる（加入者 20 万件で約 100 MB、利用の集計 7 日分で数百 MB の見込み。規模の試験で測る）。

### 6.2 加入者

| 項目 | 内容 |
|---|---|
| `state` | `active` / `inactive` / `terminated`。規則は aka-vecgen の設計概要 §7 と同じ（物理削除は `active` ではできない、`terminated` では変更できない、戻しは理由が必須） |
| `source_id` | 取得先の登録簿の ID（必須）。登録・変更のときに登録簿にあるかを確かめる |
| `rules` | 認可ポリシーのルールの配列（1〜32 件。§8.2） |
| `cui` | CUI の返し方（§8.7）。`mode` は `rotate`（既定）か `fixed`、`fixed` なら `value`（1〜64 文字。英数字と `.` `_` `-` `@`）。登録のときは `rotate` で、変更（`PATCH`）で決める |

- 本PoC の `policy:` の `default`（ルールに一致しないときの allow / deny）はなくし、一致しなければ拒否する（§18 の C5）。

## 7. 認証ベクターの取得

### 7.1 取得先の登録簿

- ファイル（`RADIUS_SOURCES_FILE`。JSON）に置き、`SIGHUP` で読み直す（§18 の C3）。証明書と鍵は登録簿と同じディレクトリ `deployments/sources/` に置いてマウントし（段階 2-2 の B2。§14）、登録簿からはパスで指す。

| 項目 | 内容 |
|---|---|
| `id` | 取得先の ID（英小文字・数字・`-`。例 `vecgen`）。加入者の `source_id` が指す。変えない |
| `name` | 表示名 |
| `baseUrl` | `https://<ホスト>:<ポート>/nudm-ueau/v1`（契約 §5） |
| `clientCertFile`、`clientKeyFile` | aka-radius のクライアント証明書と鍵 |
| `serverCaFile` | 取得先のサーバー証明書を確かめる CA（aka-vecgen では自己署名のサーバー証明書そのもの） |
| `timeout` | 要求 1 回のタイムアウト（既定 `3s`） |

- 読み直しのとき、形が違う・ファイルが読めない場合は前の登録簿のまま続け、ログに出す。加入者が指している取得先（`cnt:src:{id}` が 0 でない）を消した登録簿も受け付けず、ログに出す。
- 管理API は登録簿を読み出すだけ（aka-ossbss が一括投入で取得先 ID を選ぶため。§11）。

### 7.2 取得の作り

- vector-gateway は auth に取り込む（§18 の C2）。auth の中の「取得先のクライアント」が、取得先ごとに HTTP の接続（keep-alive）と遮断器（gobreaker。連続 5 回の失敗で開き、30 秒で半開き）を持つ。
- 1 回の認証で 1 ベクターを取る。再同期のときにもう 1 回取る。先取りしない（契約 §7）。
- EAP-AKA は `eap-aka`、EAP-AKA' は `eap-aka-prime` と `anId` で要求する。`anId` は `RADIUS_EAP_AKA_PRIME_NETWORK_NAME`（既定 `WLAN`）で、同じ値を AT_KDF_INPUT に使う（契約 §6.4。§18 の C3）。
- 応答の要素の数・`avType`・値の長さを確かめる（契約 §6.3）。
- `X-Trace-ID` には認証のトレースID（State の値）を入れる。
- 結果の扱いは契約 §9.3 のとおり。どの拒否でも EAP-Failure の Access-Reject を返す（本PoC と同じ。応えずに再送を待つことはしない）。一時的な誤りと契約違反は遮断器に数える。

### 7.3 再同期

- 端末の Synchronization-Failure を受けたら、直前の Challenge の RAND と AUTS で取り直し、新しい Challenge を送る。
- 再同期は 1 回の EAP の会話で 1 回まで（本PoC は 32 回。§18 の C9）。2 回目の Synchronization-Failure は拒否する。

## 8. 認証の流れと認可

### 8.1 流れ

1. Access-Request を受け、送信元の共有シークレットで検証する（Message-Authenticator は必須。なければ捨てる）。重複応答のキャッシュ（§9）に当たれば、前の応答をそのまま返す。
2. State がなければ新しい会話。EAP の Identity（EAP-Response/Identity、または AKA-Identity の AT_IDENTITY）から IMSI と方式（先頭 `0` は EAP-AKA、`6` は EAP-AKA'）を決める（§18 の C8）。仮名なら鍵で IMSI に戻し、再認証 ID なら高速再認証に進む（§8.5・§8.6）。読めない仮名なら永続 ID を、文脈のない再認証 ID なら仮名か永続 ID を求める。
3. **ベクターを取る前に**、次を確かめる（§18 の C4）。どれかに当たれば、ベクターを取らずに EAP-Failure の Access-Reject を返す。
   - `sub:{imsi}` がある（未登録なら `AUTH_SUBSCRIBER_NOT_FOUND`）。
   - `state` が `active`（`AUTH_SUBSCRIBER_INACTIVE` / `AUTH_SUBSCRIBER_TERMINATED`）。
   - 刻印を読み（§8.3）、認可ポリシーで一致するルールがある（`AUTH_POLICY_DENIED`、`AUTH_STAMP_MISSING`、`AUTH_STAMP_MULTIPLE`）。
4. 取得先から 1 ベクターを取り、Challenge を送る。`eap:` に、テナントの ID と採ったルールの番号を残す。
5. 端末の応答の AT_MAC と AT_RES を確かめる。
6. Accept の前に `state` をもう一度読み、`active` でなくなっていれば拒否する（3 と 6 の間の数秒に止めた場合のため）。
7. セッションを作り、利用の集計に認証の成功を 1 足し（§10）、Access-Accept を返す。

- 本PoC は認可ポリシーを Challenge の検証の後に評価していたので、停止中・未登録の IMSI でもベクターを取り、取得先の SQN を進めていた。3 で先に確かめると、拒否する IMSI では取得先を呼ばない。

### 8.2 ルール

| 項目 | 内容 |
|---|---|
| `tenantId` | 必須。刻印のテナントの ID と一致すること |
| `nasId` | `*` か完全一致（大文字と小文字を区別）。テナントの中の NAS-Identifier |
| `ssids` | `["*"]` か SSID の配列（大文字と小文字を区別しない）。SSID は Called-Station-Id の最初の `:` より後ろ（本PoC と同じ） |
| `vlanId` | 任意（1〜4094）。Access-Accept の Tunnel-Type・Tunnel-Medium-Type・Tunnel-Private-Group-Id |
| `sessionTimeout` | 任意（秒）。Access-Accept の Session-Timeout |

- 配列の順に評価し、テナント・NAS-Identifier・SSID がすべて一致した最初のルールを採る。一致しなければ拒否する。
- ルールのテナントを、台帳の所属のテナントに限るかは aka-ossbss の設計概要で決める（aka-radius はルールのとおりに評価する）。

### 8.3 刻印

- Vendor-Specific（26）のうち、Vendor-Id が `RADIUS_STAMP_VENDOR_ID`（既定 32473）で Vendor-Type が `RADIUS_STAMP_VENDOR_TYPE`（既定 1）のものを読む。起動のときに両方の値をログに出す（概要 §8.1）。
- 送信元の RADIUS クライアントの `trust_stamp` が `1` のときだけ使う。`0` のクライアントの刻印は、ないものとして扱う。
- 2 つ以上あれば拒否する。値が 10 進の数字でなければ拒否する。
- Accounting でも同じように読み、セッションと利用の集計のテナントにする。

### 8.4 Access-Accept

本PoC と同じ: EAP-Success、MS-MPPE-Recv-Key / Send-Key（MSK）、Class（セッションの UUID）、ルールの VLAN と Session-Timeout、Proxy-State、Message-Authenticator。使われていない `policy/avp.go` は消す。
- Chargeable-User-Identity は、返す条件に合うときだけ付ける（§8.7）。

### 8.5 仮名

無線の区間に IMSI（永続 ID）が流れる回数を減らすために、フル認証のたびに次の仮名を端末に渡し、次の認証では仮名を受ける。

**形**（3GPP TS 33.234 §6.4 と同じ考え方）: 「仮名 → IMSI」の対応表を持たず、IMSI を鍵で暗号化したものを仮名にする。

| 項目 | 内容 |
|---|---|
| 長さ | 23 文字（`@` より前）: 先頭の 1 文字（EAP-AKA は `2`、EAP-AKA' は `7`）＋ base64url の 22 文字 |
| 22 文字の中身 | 鍵の印 4 ビット ‖ AES-256 の 1 ブロック（128 ビット） |
| ブロックの平文 | IMSI 8 オクテット（1 桁 4 ビット。上の 4 ビットは 1 で埋める）‖ 発行の時刻 3 オクテット（Unix 時間の「時」）‖ 乱数 5 オクテット |
| TS 33.234 との違い | 鍵は AES-256、発行の時刻を入れる（ログで見える。時間の期限を設定したときの判定にも使う）、文字は base64url |
| 受けたとき | 埋め・15 桁の数字・発行の時刻（未来でない。時間の期限を設定したときは、期限の内）を確かめる。その後は永続 ID と同じ判定（§8.1 の 3） |

- 対応表を持たないので、Valkey を戻しても発行済みの仮名は読める。永続 ID の要求に応じない端末（RFC 4187 §4.1.6、TS 33.234 §6.4.5）が、表の巻き戻りで締め出されることがない。実機での確かめ（2026-12-06。hostapd を相手にした端末の素の動き）で、永続 ID を返さない設定にした端末は、仮名を読めないと自分では戻れないと分かった（下の「読めない仮名と端末の動き」）。
- 乱数を含むので、同じ IMSI でも発行のたびに違う値になる。鍵で戻せるかぎり、前に発行した仮名も通る（1 つの IMSI に有効な仮名を 1 つに絞れない）。
- 仮名は認証の材料ではない（この後に EAP-AKA の認証がある）。でたらめな値と改ざんは、戻した平文の形で見分けて「読めない」として扱う。
- 仮名には realm を付けずに渡す（端末が付ける。実機でも、端末は渡した仮名に自分で realm を付けて出した。aka-radius の仮名の文字（大文字と `-`・`_` を含む）も、実機 2 種がそのまま返した。§17.1 の PR19）。鍵の導出に使う Identity（RFC 4187 §7）は、端末が送った仮名（realm つき）のまま。

**鍵のファイル**（`RADIUS_PSEUDONYM_KEYS_FILE`。compose は `deployments/pseudonym/keys`）:

- 1 行に 1 つ、`<鍵の印 0〜15>=<64 桁の 16 進>`。最後の行の鍵で発行し、ほかの鍵は読むだけに使う。`#` の行と空の行は読み飛ばす。
- 鍵は定期には入れ替えない（漏えいの疑いなどのときだけ新しい鍵を足す）。足すときは、新しい鍵を最後の行に足して `SIGHUP`（古い鍵は残す）。古い鍵の行は、その鍵の仮名が届かなくなったのを確かめてから消して `SIGHUP`（確かめ方は、`PSEUDONYM_ACCEPTED` の `key_indicator`。運用ガイド 13.3）。古い行を消すと、その鍵の仮名を持つ「永続 ID を返さない設定」の端末は戻れなくなる。鍵の印は 16 個まで。鍵は `aka-radius pseudonym-key gen` で作る。
- auth は、次の ID を渡す設定（`RADIUS_IDENTITY_ISSUE` が `none` 以外）で鍵のファイルがなければ起動しない。ファイルがあるのに読めない・形が違うときは、どの設定でも起動しない。読み直しに失敗したら前の鍵のまま続ける。`none` でも、鍵のファイルがあれば発行済みの仮名は読む。acct は、鍵のファイルがなくても読めなくても起動する（仮名の User-Name を読まないだけ）。
- 鍵を失うと、発行済みの仮名はすべて読めなくなる。Valkey のバックアップには入れず、別の場所に保管する（概要 §12・§15）。

**ID の種類と動き**（EAP-Response/Identity、または AKA-Identity の AT_IDENTITY）:

| 届いた ID | 動き |
|---|---|
| 永続 ID | 判定（§8.1 の 3）とフル認証 |
| 仮名（読める） | IMSI に戻して、判定とフル認証（`PSEUDONYM_ACCEPTED`） |
| 仮名（読めない: 鍵がない、形が違う。時間の期限を設定したときは、期限切れも） | AT_PERMANENT_ID_REQ で永続 ID を求める（`PSEUDONYM_UNREADABLE`）。応答が永続 ID か読める仮名なら進み、そうでなければ拒否 |
| 再認証 ID | §8.6。高速再認証をしないときは AT_FULLAUTH_ID_REQ で仮名か永続 ID を求め、それでも再認証 ID なら AT_PERMANENT_ID_REQ で永続 ID を求める |
| 公開鍵で暗号化された永続 ID（先頭が NUL） | `EAP_IDENTITY_ENCRYPTED` を出して拒否する（対応していない。見分けるだけ） |

- 次の ID は、フル認証と再同期の Challenge の AT_ENCR_DATA（K_encr で暗号化。AT_IV は毎回新しい乱数）に載せる。
- 何を渡すかは `RADIUS_IDENTITY_ISSUE` で決める: `none`（渡さない。既定）・`pseudonym`（仮名だけ）・`reauth`（再認証 ID だけ）・`both`。ノード全体の設定で、テナントや加入者ごとには変えられない。
- 仮名は時間の期限で断らない（`RADIUS_PSEUDONYM_MAX_AGE` の既定は `0` = 期限なし。§17.1 の PR13）。鍵で戻せる仮名は、発行からの時間によらず受ける。仮名が読めなくなるのは、運用者が鍵の行を消したとき（と鍵を失ったとき）だけ。理由: 永続 ID を返さない設定の端末は、読めない仮名のまま自分では戻れない。仮名は認証の材料ではない。もとの TS 33.234 にも時間の期限はない。0 以外の値（〜87600 時間）も設定でき、過ぎた仮名は読めない仮名（`expired`）として扱う。発行の時刻は仮名の中に残り、ログ（`PSEUDONYM_ACCEPTED` の `issued_at`）で見える。
- ログには、渡した仮名・再認証 ID と、仮名から戻した IMSI を出す（調査で仮名から IMSI を引けるようにする）。`RADIUS_LOG_MASK_IMSI` を有効にすると、IMSI と同じく伏せる。

- realm のない仮名と再認証 ID（`@` のないもの）も受けて、同じ流れに乗せる（§17.1 の W1）。文脈も鍵もないので、仮名か永続 ID を求め、フル認証になる。realm のない永続 ID は拒否する。

**読めない仮名と端末の動き**（2026-12-06 に、実機 2 種で hostapd 2.12 を相手に確かめた端末の素の動き。aka-radius を相手にした確かめ（2026-12-07〜09）は §17.1 の終わり）:

- 既定の設定の端末は、AT_FULLAUTH_ID_REQ には仮名、AT_PERMANENT_ID_REQ には永続 ID で答えた（2 種とも）。読めない仮名を受けても、永続 ID を求めればフル認証に進める。
- 端末の OS によっては、「仮の ID を使えるときは実際の ID をサーバーに返さない」に当たる設定がある（確かめた OS の既定はオフ）。オンにした端末は、仮名を読めないと AT_PERMANENT_ID_REQ に AKA-Client-Error（AT_CLIENT_ERROR_CODE 0）を返す。自動のつなぎ直しは 2 回で止まり、手でつなぎ直しても、Wi-Fi のネットワークの設定を削除して登録し直しても、同じ仮名を出して同じ結果になった（その OS は仮名をネットワークの設定ではなく SIM の側に持つ。再起動の後も再認証 ID を保っていたので、仮名も残ると見ている）。その設定をオフに戻すと、永続 ID を返してつながった。利用者に見えるのは「ネットワークに接続できませんでした」だけ。
- この端末は、サーバーの側では救えない（読めない仮名から加入者を知る方法がない）。運用者が見つけて案内できるように、ログ `EAP_CLIENT_ERROR`（WARN。拒否する）に、その前に端末へ何を求めていたか（`requested`: `permanent_id`・`fullauth_id`・`challenge`・`reauthentication`）、端末の誤りの番号（`error_code`）、求める前に端末が出していた Identity（`identity`）、NAS-Identifier（`nas_identifier`）を出す（§17.1 の PR15）。`requested` が `permanent_id` なら、永続 ID を返さない設定の端末が読めない仮名のまま断った、と読める。`imsi` は、分かっていれば出す（ID を求めている段階では、期限を過ぎた仮名から戻せたときだけ。そうでなければ空）。
- `PSEUDONYM_UNREADABLE` は、理由が `expired` のときだけ、鍵で戻せた `imsi`・`key_indicator`・`issued_at` も出す（誰の仮名だったかを残すため。認証には使わない）。ほかの理由は `reason` と `identity` だけ。
- ほかの EAP サーバーが渡した仮名を持ったままの端末が来ることがある（形が違うので `format` で読めない）。発行の設定（`none` を含む）に関わらず起きる。
- Wi-Fi の入れ直しだけでは EAP は起きない（AP が前の認証の鍵を覚えている）。端末が ID を出すのは、AP が認証し直させたとき（Session-Timeout など）。

### 8.6 高速再認証

ベクターを取らずに、前のフル認証の鍵で認証し直す（RFC 4187 §5、EAP-AKA' は RFC 9048 §3.3）。取得先（aka-vecgen）を呼ばないので、SQN は進まない。

**文脈**（Valkey。§6.1）: 再認証 ID から引く。項目は、IMSI、方式、鍵、カウンター、済んだ回数、フル認証のときのテナントと採ったルールの番号、フル認証の時刻。

- 鍵は、再認証の MSK の導出に使う鍵（EAP-AKA は MK、EAP-AKA' は K_re）と K_encr・K_aut。Ki と OPc ではないが、再認証の MSK を導出できるので、鍵のファイルの鍵から HKDF-SHA256 で導いた AES-256-GCM の鍵で包んで持つ（付け足しのデータは再認証 ID と IMSI）。Valkey のバックアップだけでは取り出せない。
  aka-radius は加入者の長期の鍵（Ki・OPc）を持たない、という決まり（概要の決定事項 5）は変わらない。持つのは、1 回のフル認証から導いた鍵で、期限つきである。
  認証の会話の間（60 秒まで）は、`eap:{traceId}` に K_aut・MSK と同じく包まずに持つ（もとからの作り）。
- 文脈は IMSI ごとに 1 つ。再認証 ID は 1 回で使い切り、成功のたびに次の再認証 ID で置き直す。期限はフル認証からの時間（`RADIUS_REAUTH_MAX_AGE`、既定 24 時間）で、回数の上限（`RADIUS_REAUTH_MAX_COUNT`、既定 32）に達する回には次の再認証 ID を渡さない。この 2 つの既定は、2026-12-06 に実機での確かめの後に、変えないと決めた（§17.1 の PR16）。期限では文脈のキーが Valkey から消えるので、期限を過ぎた再認証 ID は「文脈がない」（`no_context`）としてフル認証になる。上限の後は、端末は再認証 ID を持たないので仮名から始める（どちらも実機で見た）。フル認証にする理由の `expired`・`max_count` は、設定を小さくした後に前の文脈が使われたときなどの守りである。
- Valkey をバックアップから戻すと、写しの時点の文脈が、その後に使い終えた再認証 ID のまま戻る。その再認証 ID と鍵を持つ端末がもう一度使えば、高速再認証が通る（同じカウンターの値がもう一度使われる。NONCE_S は毎回新しい）。「1 回で使い切り」は、戻しをまたぐと成り立たない。通れるのは鍵を持つ端末だけで、判定（下の流れの 2）は毎回するので、製品は変えずに文書に書くと決めた（aka-mvpset の確認事項 SR8。運用ガイド 13.4）。実物の端末は使い終えた再認証 ID を持たないので、戻った文脈は次のフル認証で置き換わるか、期限で消える。
- 再認証 ID は、先頭の 1 文字（EAP-AKA は `4`、EAP-AKA' は `8`）＋乱数 16 オクテットの base64url 22 文字に、端末の ID の realm を付けて渡す（端末はそのまま使う。実機でも、端末は渡された再認証 ID を、realm つきのものは realm つきのまま、realm のないものは realm のないまま出した）。端末によっては、再起動をまたいで再認証 ID と文脈を保つ（再起動の後の最初の接続が高速再認証になる）。再起動や SIM の抜き差しで永続 ID に戻る端末もある。
- 文脈も鍵も、プロセスのメモリーだけには持たない（後で上流を複数にする余地を残す）。エッジの IP や台数は、文脈のキーにも条件にも使わない。フル認証と再認証が別のエッジを通っても通る（実機でも、AP が別のエッジへ切り替わった先で高速再認証が続いた）。

**流れ**:

1. 再認証 ID で始まったら、文脈を取り出す（ここで消える）。再認証 ID を渡さない設定、文脈がない・読めない、方式が違う、回数の上限か期限を超えた場合は、フル認証にする（`REAUTH_FALLBACK`。理由を `reason` に出す）。
2. フル認証と同じ判定（§8.1 の 3: 加入者の有無・状態・刻印・ルール）をする。通らなければ拒否する。
3. 刻印のテナントか、採るルールの番号がフル認証のときと違えば、フル認証にする（別のテナントのエッジを通った、ルールが変わった）。
4. AKA-Reauthentication を送る（AT_IV、AT_ENCR_DATA に AT_COUNTER・AT_NONCE_S・AT_NEXT_REAUTH_ID、AT_MAC）。
5. 応答の AT_MAC（NONCE_S を足して計算する）とカウンターを確かめる。合わなければ拒否する（`REAUTH_FAILED`）。端末が AT_COUNTER_TOO_SMALL で答えたら、同じ会話でフル認証の Challenge を送る。
6. 受理はフル認証と同じ（§8.1 の 6・7）: 状態をもう一度読み、新しいセッションを作り、新しい MSK を Access-Accept に載せる。利用の集計は `reauth_ok` に 1 足す（`auth_ok` には足さない。§10.2）。

- フル認証にするときは、AT_FULLAUTH_ID_REQ で仮名か永続 ID を求める（§8.5 の表）。
- 停止・解約・削除・ルールと取得先の変更のときは、加入者を書き換えるのと同じ Lua の中で、その IMSI の文脈を消す。2 の判定とあわせて、止めた加入者が手元の鍵だけで再認証できないようにする。逆向きの切断（CoA / Disconnect）はないので、つながっている端末が切れるのは、次の再認証か Session-Timeout のとき。
- 管理API の `DELETE /subscribers/{imsi}/reauth` でも消せる（§11.2）。ノードの上のコマンド `aka-radius reauth clear -imsi <IMSI>` も同じ働きをする（§12。状態を変えずに、次の認証をフル認証にしたいときに使う）。
- 外形監視は、いつも永続 ID でフル認証をする（取得先まで通すため。端末の役は仮名と再認証 ID を使わない）。

### 8.7 Chargeable-User-Identity（CUI）

Access-Accept に Chargeable-User-Identity（RFC 4372。以下 CUI）を返す。訪問先のネットワークや AP の管理の仕組みが、IMSI を知らずに、同じ利用者の利用をまとめたり、迷惑な利用者を申告したりするための値である。あわせて Access-Request の Operator-Name（RFC 5580）を読む。

OpenRoaming などのローミングの連合に参加するための、外との調整が要るもの（連合の PKI の受け口、連合の属性、3GPP の realm の DNS、プロファイルの配布）は範囲の外で、ここで作るのは aka-radius の中で閉じるものだけである。

**返す条件**（auth の設定 `RADIUS_CUI`）:

| 値 | 動き |
|---|---|
| `off` | 返さない |
| `requested`（既定） | Access-Request に CUI が付いていたときだけ返す（RFC 4372 の求め方。NAS は、値が NUL 1 オクテットの CUI か、前に受け取った値の CUI を付ける。値は問わない）。1 回の認証の最初の Access-Request か最後の Access-Request のどちらかに付いていればよい |
| `always` | 求められていなくても返す |

**値**は、加入者ごとの設定（§6.2 の `cui`）で決まる。

| 方式 | 値 | 鍵 |
|---|---|---|
| `rotate`（既定。設定のない加入者もこれ） | 期間ごとに変わる値を、CUI の鍵から作る（下） | 要る。なければ CUI を返さない（Accept は返す） |
| `fixed` | テナントの管理者が決めた値（1〜64 文字。英数字と `.` `_` `-` `@`）をそのまま返す | 要らない |

- 設定の変更は、次の認証（高速再認証を含む）から効く。CUI の設定だけの変更では、高速再認証の文脈は消さない（受理のときに加入者を読み直すので、次の高速再認証から新しい設定の値を返す）。
- 固定の値は、同じ値を複数の加入者に付けられる（1 人が複数の端末を持つ場合）。テナントをまたいで同じ値になることも断らない（値は、そのテナントの AP にだけ返る）。値は AP と Accounting に流れるので、秘密を入れない。
- 固定の値を返すのは、その加入者のルールに合ったテナントの AP からの認証（今、認証が通るのはこの場合だけ）。Operator-Name が付いていても同じ値を返す。後でほかの経路（ローミングの受け口など）を足すときは、その経路には固定の値を出さず、回転の値を返す。
- 高速再認証の Access-Accept にも、同じ決め方で返す。

**回転の値**は、対応表を持たずに、IMSI を鍵で暗号化して作る（仮名と同じ考え方。§8.5）。

- 形は 23 文字: 先頭の 1 文字 `~`（固定の値に使えない文字なので、形だけで見分けられる）＋ base64url の 22 文字（鍵の印 4 ビット ‖ AES-256 の 1 ブロック 128 ビット）。
- ブロックの平文は 16 オクテット: IMSI 8 オクテット（仮名と同じ詰め方）‖ 期間 4 オクテット（始まりの時刻 22 ビット（Unix 時間の「時」）‖ 長さ 10 ビット（時間））‖ 範囲の印 4 オクテット。乱数は入れない。
- **範囲**は、刻印のテナントと Operator-Name の組（Operator-Name がなければテナントだけ）。範囲の印は、その組のハッシュの先頭 4 オクテット。同じ加入者・同じ範囲・同じ期間なら同じ値になり、範囲か期間が違えば、鍵を持たない者には結び付けられない値になる。テナントを範囲に入れるので、あるテナントの AP が、ほかの相手の Operator-Name を名乗っても、その相手に返している値は得られない。
- **期間**の長さは `RADIUS_CUI_PERIOD`（既定 24 時間。2 時間〜31 日で、1 時間の倍数）。区切りは日本時間にそろえる（24 時間なら日本時間の 0 時。利用の集計の日と同じ）。期間の長さも値に入れるので、設定を変えた後も、前の値がいつからいつまでのものかを戻せる。値が変わるのは次の認証からで、区切りの時刻に認証をし直させることはしない。
- Operator-Name は、印字できる ASCII（空白なし。1〜253 オクテット）のものだけを使う。そうでなければ、ないものとして扱う。

**鍵**は CUI 専用のファイル（`RADIUS_CUI_KEYS_FILE`、既定 `/etc/aka-radius/cui/keys`。compose では `deployments/cui/keys`）。

- 形は仮名の鍵のファイルと同じ（1 行に `<鍵の印 0〜15>=<64 桁の 16 進>`。最後の行の鍵で作り、ほかの鍵は戻すだけに使う。`SIGHUP` で読み直す）。`aka-radius cui-key gen` で 1 行を作る（§12）。
- ファイルの鍵から HKDF-SHA256 で導いた鍵を使う（仮名の鍵と同じファイルを置かれても、同じ鍵にならない）。
- auth（値を作る）、acct（Accounting の CUI から IMSI を決める）、admin（加入者の今の値を出し、値から加入者を引く）が読む。**鍵がなくても起動する**（回転の加入者に CUI を返さず、値を戻せないだけ。CUI を返す設定で鍵がなければ、auth は起動のときに WARN `CUI_KEYS_NONE` を出す）。ファイルがないときと、鍵が 1 行もないとき（置いただけのファイル）が「鍵がない」。ファイルの形が違う・読めないときは、auth と admin は起動しない（読み直しなら前の鍵のまま続く）。
- 鍵を足す（最後の行に新しい鍵を書く）と、その時から回転の値が全部変わる。前の鍵の行を残している間は、前の値も戻せる。
- Valkey のバックアップには入らない。仮名の鍵と同じく、別に保管する（運用ガイド）。

**どこまでさかのぼれるか**（値から加入者を調べられる範囲）:

| 対象 | 調べ方 | 期間 |
|---|---|---|
| 回転の値 | 鍵で戻す（IMSI、期間、範囲が合うか）。`GET /cui/lookup`、コマンド `cui decode` | 鍵のファイルにその鍵の行がある限り。運用として 13 か月は鍵の行を消さない（それより古い値も、鍵があれば戻せるが、保証しない） |
| 固定の今の値 | 索引（`cui:fixed:{値}`）から引く。返す前に、加入者の今の設定で確かめる（索引を知らない前の版に戻している間に消した加入者などが索引に残っていても、返さない） | 設定がある限り |
| 固定の前の値、削除した加入者の固定の値 | 監査ログ（`subscriber.update` の `cui` の前後の値、`subscriber.delete` の内容）。aka-ossbss の監査ログにも残る | 監査ログの保存の期間（aka-ossbss は 13 か月） |
| その認証で返した値 | セッション（`cui`・`operator_name`）、auth のログ（`AUTH_SUCCESS`・`REAUTH_SUCCESS` の `cui`・`cui_kind`・`operator_name`） | セッションは 24 時間、ログは保存の期間 |

- 鍵のファイルを失うと、それまでの回転の値は戻せなくなる（固定の値には影響しない）。新しい鍵で始めれば、CUI は返し続けられる。
- Valkey をバックアップから戻すと、写しの後の CUI の設定の変更は戻る（ルールの変更と同じ。aka-ossbss の突き合わせは CUI の設定を見ないので、戻した後に設定を確かめる）。回転の値は Valkey に依らない。
- 外の相手は、期間をまたいで同じ利用者を追えない。申告を受けたら、その値（と、付いていれば Operator-Name）から、こちらで加入者を引く。

**Accounting**: NAS は、受け取った CUI を Accounting に付ける。IMSI の決め方（§10.2）に CUI を足す。どちらの値も、その Accounting の刻印のテナントの中でだけ使う（刻印のない Accounting では使わない）。

- 回転の値は鍵で戻し、範囲（その Accounting の刻印のテナントと Operator-Name の組）が合うものだけを使う。期間は見ない（長いセッションでも決められるように）。合わなければ使わず、`ACCT_CUI_SCOPE_MISMATCH` を出す（Class のセッションで IMSI が決まらなかったときは WARN、セッションで決まったときと再送では DEBUG）。
- 固定の値は、その値を持ち、ルールに刻印のテナントを持つ加入者が 1 人だけのときに使う（同じ値をほかのテナントの加入者が持っていても混ざらない）。

**入れなかったもの**: 連合の受け口と属性（上）、加入者の一括の設定、テナントごとの既定、期間の途中での値の切り替え、CUI による認可。

## 9. 重複応答のキャッシュ

- エッジ（radsecproxy）は、応答が 5 秒のうちに届かなければ同じ要求を送り直す。本PoC には応答のキャッシュがないので、送り直された要求を新しい要求として処理してしまう。その結果、Accept の後に最後の要求が届くと Reject になり、Identity の要求が届くとベクターをもう 1 つ取って SQN を進めていた。
- auth と acct のそれぞれが、プロセスのメモリーに応答のキャッシュを持つ（§18 の C7）。

| 項目 | 内容 |
|---|---|
| キー | 送信元の IP とポート、Identifier、Request Authenticator（RFC 5080 §2.2.2） |
| 値 | 送った応答のバイト列 |
| 持つ時間 | 30 秒（エッジの再送の窓 5 秒 × 2 回より長く） |
| 処理中の重複 | 捨てる（最初の要求の応答がキャッシュに入れば、次の再送に返る） |
| 大きさ | ピーク 50 TPS × 1 回の認証あたり 2〜3 往復 × 30 秒で、約 5,000 件・数 MB |

- プロセスを再起動するとキャッシュは消える（その間の再送は新しい要求として扱われる。害は SQN が 1 つ進むことと、Accept の後の再送が拒否になること）。
- Accounting の重複は、このキャッシュに加えて、`acct:seen` と累計からの増分の計算（§10.2）で数え直しを防ぐ。

## 10. Accounting と利用の集計

### 10.1 セッション

- Accept のときに `sess:{uuid}` を作り、Class に UUID を入れる。Accounting-Start・Interim では Class でセッションを引き、項目と期限を更新する。Stop で消す。
- 索引 `idx:sess:imsi:` と `idx:sess:tenant:` のスコアは期限の時刻にし、更新のたびに延ばす。読むときと 1 時間ごとの処理で、期限を過ぎたものを消す（本PoC は Stop が届かなかった分の索引が残り続けた）。
- Class がない・セッションが消えている Accounting は、User-Name の IMSI と刻印のテナントで利用の集計だけを行う（本PoC と同じく `ACCT_SESSION_NOT_FOUND` をログに出す）。**段階 6-5 で改めた**: Class があってセッションが消えているとき、Start・Interim で IMSI が分かればセッションを作り直す（`ACCT_SESSION_RESUMED`。§17.1 の「段階 6-5 で決めたこと」）。
- セッションの開始の時刻の索引は、20,000 件で一覧の時間を測ってから決める（概要 §19 の 5）。

### 10.2 利用の集計（課金レコード §5.2）

| 項目 | 足し込む時 | 値 |
|---|---|---|
| `auth_ok` | auth の Access-Accept（フル認証） | 1 |
| `reauth_ok` | auth の Access-Accept（高速再認証。§8.6） | 1 |
| `sessions` | Accounting-Start（重複でないもの） | 1 |
| `seconds` | Interim・Stop | Acct-Session-Time の前回の累計からの増分 |
| `in_octets`、`out_octets` | Interim・Stop | Acct-Input/Output-Octets と Gigawords（× 2^32）を合わせた値の、前回の累計からの増分 |

- 前回の累計は重複の判定のキー（`acct:seen:…`）に持ち、重複の判定・増分の計算・累計の更新・集計への足し込み・セッションと索引の更新を 1 つの Lua で原子的に行う（段階 2-4 の J2 で、セッションに持つ案から改めた。Class がない・セッションが消えている Accounting でも増分を計算できるように）。同じ値の再送は増分が 0 になるので、数え直しにならない。累計が減ったとき（NAS の作り直しなど）は、その値をそのまま増分とみなし、ログに出す（`USAGE_COUNTER_RESET`）。
- 日は Event-Timestamp があればその時刻、なければ受け取った時刻の、日本時間の日付。キーは `usage:{yyyymmdd}:{tenantId}:{imsi}` で、8 日で消える（7 日分を取り出せるように 1 日余裕を持たせる）。
- 刻印のないパケットはテナントの ID を `0` として集計し、ログに出す（エッジを通らないパケットは来ない前提だが、取りこぼしを見えるようにする）。
- 本PoC の acct が持たなかった Gigawords と Event-Timestamp を扱うようにする。
- 課金レコードの「認証の成功」（`auth_success_count`）は `auth_ok`（フル認証）のまま。`reauth_ok` は `/usage` に別の項目（`reauthOk`）で出す。
- Accounting の IMSI は、セッション → 重複の判定のキー → Chargeable-User-Identity（§8.7）→ User-Name の順で決める。User-Name は、永続 ID の形ならその IMSI、仮名なら鍵で戻した IMSI（期限は見ない）。AP は EAP の Identity を User-Name に写すので、仮名で認証した端末の User-Name は仮名になる。実機での確かめ（2026-12-06）では、AP は EAP-Response/Identity の値をそのまま入れた（AKA-Identity の往復で別の ID に落ちても変わらない。サーバーが読めない古い再認証 ID のこともある）。IMSI の決め方は変えない（まず Class のセッション。§17.1 の PR18）。再認証 ID の User-Name は読めない（文脈は使い切りで残らない）ので、Class のセッションで決まる。エッジが User-Name を NAS-Identifier と同じ値で補うことがあるが、どの形にも当たらないので IMSI と読み違えない。

### 10.3 Accounting の重複の判定

- `acct:seen:…`（§6.1）に最後の種類（`start` / `interim` / `stop`）を持ち、判定と更新を §10.2 の 1 つの Lua で行う（本PoC は GET と SET の 2 回で、原子的でなかった）。
- 判定の規則（Start の重複、Stop の後の Interim など）は本PoC の D-10 のまま。

## 11. 管理API（9444、mTLS）

項目の詳細は OpenAPI（`docs/openapi/admin-api.yaml`。2.0.0 は段階 2 で書き、仮名と高速再認証で 2.1.0 にした）にある。本PoC の Provisioning API 0.4.0（D-13）の後継で、互換は持たない。

### 11.1 認証・ヘッダー・エラー

- mTLS 必須。管理クライアントのピンはファイル（`RADIUS_ADMIN_CLIENTS_FILE`）で、`SIGHUP` で読み直す。同じ識別名に新旧 2 つのフィンガープリントを書ける（aka-vecgen の決定事項 7）。
- `X-Operator-Id`、`X-Trace-ID` は本PoC と同じ。エラーは ProblemDetails で `cause` を入れる。`cause` は本PoC の Provisioning API 0.4.0 の名前を残し（`INVALID_MSG_FORMAT`・`INVALID_QUERY_PARAM`・`MANDATORY_IE_MISSING`・`MANDATORY_IE_INCORRECT`・`OPTIONAL_IE_INCORRECT`・`USER_NOT_FOUND`・`SUBSCRIBER_ALREADY_EXISTS`・`SYSTEM_FAILURE`）、MVP で足す誤りは aka-vecgen と同じ名前（`SUBSCRIBER_ACTIVE`・`SUBSCRIBER_TERMINATED`・`STATE_TRANSITION_NOT_ALLOWED`）、aka-radius だけにある `UNKNOWN_SOURCE` を足す（段階 2-3 の G11。前の版の `VALIDATION_ERROR`・`SUBSCRIBER_NOT_FOUND`・`SUBSCRIBER_EXISTS` は、aka-vecgen 2-1 で「もとの名前を残す」と決める前に書いたもの）。
- `Idempotency-Key` は扱わない。再送の判定は aka-provisioner に任せる（aka-vecgen の決定事項 11 と同じ）。

### 11.2 口

すべて `/admin/v2` の下。

| 口 | 内容 | 本PoC からの変更 |
|---|---|---|
| `GET /status` | 版、起動日時、加入者の数、RADIUS クライアントの数、セッションの数、取得先ごとの加入者の数と遮断器の状態（auth の報告）、刻印の Vendor-Id と Vendor-Type、管理クライアントの識別名と読み直しの日時 | 取得先・刻印・管理クライアントを足す |
| `GET /subscribers` | 一覧（カーソル、1 ページ 500 件まで、IMSI の前方一致）。`total` を返す | `subs` の索引を使う（本PoC は SCAN） |
| `POST /subscribers/batch-get` | 一括取得（`imsis` 500 件まで）。`items` と `notFound` | 新しく足す |
| `POST /subscribers` | 登録（`imsi`、`state`（`active` / `inactive`）、`sourceId`、`rules`） | 加入者と認可ポリシーを 1 つにする |
| `GET /subscribers/{imsi}` | 個別の取得 | 同上 |
| `PATCH /subscribers/{imsi}` | 変更（`sourceId`、`rules`、`cui`）。`terminated` では 409。`cui` は `{"mode":"rotate"}` か `{"mode":"fixed","value":"…"}`。`cui` だけの変更では高速再認証の文脈を消さない | 同上。`cui` は 2.2.0 |
| `PUT /subscribers/{imsi}/state` | 状態の変更（`state`、任意の `reason`） | `/policies/{imsi}/status` を置き換える |
| `POST /subscribers/{imsi}/reinstate` | `terminated` から `inactive` に戻す（`reason` 必須） | 新しく足す |
| `DELETE /subscribers/{imsi}` | 物理削除。`active` では 409。セッションは消さない（期限で消える） | 状態の検査を足す |
| `DELETE /subscribers/{imsi}/reauth` | 高速再認証の文脈を消す（次の認証はフル認証になる）。文脈がなくても 204 | 仮名と高速再認証で足す（2.1.0） |
| `GET /cui/lookup` | CUI の値から加入者を引く（`cui` 必須、`operatorName` 任意）。回転の値は鍵で戻して、IMSI・期間（`periodStart`・`periodEnd`）・範囲を確かめられたか（`scopeMatched`、確かめられたテナント `tenantId`）・加入者が今いるか（`subscriberFound`）を返す。固定の値は、今その値を持つ加入者（100 件まで。`total`）を返す。当たらなければ `items` は空。鍵を読んでいなければ `keysLoaded` が `false`。テナントでは絞らない（呼び出し側が台帳で絞る）。読み出しなので監査ログには残さない | CUI で足す（2.2.0） |
| `GET /sessions` | セッションの一覧（絞り込み: `tenantId`、`imsi`（複数可、100 件まで）。カーソル） | テナントと複数 IMSI の絞り込みを足す |
| `GET /usage` | 利用の集計（`date`（日本時間の日付）必須、カーソル、1 ページ 1,000 件まで） | 新しく足す |
| `GET /clients` | RADIUS クライアントの一覧（IP の順、ページ送りなし。IP、名前、`trustStamp`、作成と更新の日時。共有シークレットは返さない） | 書き込みと `/secret` をなくす |
| `GET /sources` | 取得先の登録簿（ファイルの順。クライアント証明書の主体名・期限・フィンガープリント、サーバーの CA の主体名と期限、加入者の数、遮断器の状態。鍵とファイルのパスは返さない） | 新しく足す |
| `GET /audit-logs` | 監査ログ | — |

- 本PoC の `/subscribers/{imsi}/keys`、`/policies` 系、`/clients` の書き込み、`/clients/{id}/secret` はなくす。
- 加入者の応答の形（例）: `imsi`、`state`、`stateChangedAt`、`sourceId`、`rules`、`createdAt`、`updatedAt`。
- 2.2.0（CUI）で、加入者に `cui`（`mode`、固定なら `value`、回転なら今の値 `current` と変わる時刻 `currentUntil`。今の値は、Operator-Name のない要求に返す値で、ルールのテナントが 1 つに決まり、鍵があるときだけ返す）、セッションに `cui`・`operatorName`、`/status` に管理API が読んだ CUI の鍵の数（`cuiKeyCount`）、口 `GET /cui/lookup` を足した。口と項目を足しただけで、2.1.0 の呼び出し側はそのまま動く。
- 2.1.0（仮名と高速再認証）で、`/status` に高速再認証の文脈のある加入者の数（`reauthContextCount`）、`/usage` に高速再認証の成功の回数（`reauthOk`）を足した。口と項目を足しただけで、2.0.0 の呼び出し側はそのまま動く。

## 12. コマンド

`docker compose exec admin aka-radius <サブコマンド>` のように、動いているコンテナの中で使う。書き込みのコマンドは監査ログに残す（管理クライアントは `cli`、操作者は `-operator`。既定 `cli`）。読むだけのコマンドは残さない。

| サブコマンド | コンテナ | 内容 |
|---|---|---|
| `client add / list / update / remove` | admin | RADIUS クライアント（エッジのトンネルの IP、名前、共有シークレット、`trust_stamp`）。エッジを足すときに、WireGuard のピアの設定と一緒に行う（§18 の C6）。`-trust-stamp` は必須。共有シークレットは標準入力の 1 行から読むか、`-generate` で作って 1 回だけ表示する（16〜128 文字）。auth・acct はパケットのたびに引くので、すぐに効く |
| `sources check` | auth（`docker compose run --rm --no-deps auth sources check`） | 取得先の登録簿のファイルの検査（形、証明書と鍵の組、証明書の期限。30 日より近ければ警告）と、各取得先への接続の確かめ（TLS でつながり、HTTP の応答が返るか。応答の状態は問わない） |
| `admin-cert [show]`・`admin-cert create` | admin | 管理API のサーバー証明書の表示（主体名・SAN・期限・フィンガープリント）と、自己署名の証明書と鍵（ECDSA P-256、10 年）の作成 |
| `pseudonym-key gen`・`pseudonym-key check` | auth | 仮名の鍵のファイルに足す 1 行の作成（鍵そのものなので、ファイルに直接足す）と、鍵のファイルの検査（鍵の数と発行に使う鍵の印。鍵の値は出さない）。§8.5 |
| `reauth clear -imsi <IMSI>` | admin | その加入者の高速再認証の文脈を消す（次の認証はフル認証になる）。管理API の `DELETE /subscribers/{imsi}/reauth` と同じ働き。監査ログ `subscriber.reauth.clear`。加入者がいるかは確かめず、文脈がなくても成功で終わる。§8.6 |
| `cui-key gen`・`cui-key check` | auth | CUI の鍵のファイルに足す 1 行の作成と、鍵のファイルの検査（鍵の数と値を作るのに使う鍵の印。鍵の値は出さない）。§8.7 |
| `cui decode -cui <値> -operator <名前> -reason <理由>` | admin | CUI の値から加入者を引く（回転の値は IMSI・期間・範囲、固定の値は今その値を持つ加入者）。`-operator-name` で、その値を受け取った相手の Operator-Name を渡す。読むだけのコマンドだが、利用者を特定する操作なので、操作者と理由を必須にして監査ログ `cui.decode` に残す。管理API の `GET /cui/lookup` と同じ結果を、ノードの上で得るための口。§8.7 |
| `fingerprint` | どれでも | 標準入力の証明書（PEM）の SHA-256 のフィンガープリントの表示（ピンのファイルに書く値） |
| `healthcheck` | どれでも | 同じコンテナのループバックの healthcheck の口に問い合わせる（compose の healthcheck） |

## 13. ログと監査ログ

- ログの経路は本PoC のまま、Docker のログドライバー `fluentd` から Fluent Bit に送り、アプリごとのファイルに書く（§18 の C10）。ホストの logrotate で日ごとに圧縮し、ノードで 2 週間持つ（本PoC は 30 世代）。監視用の PC が取りに行く（概要 §13）。データ面の aka-vecgen も同じ Fluent Bit に送る。
- `event_id` は本PoC の D-04 を引き継ぎ、次を足す・改める: `AUTH_SUBSCRIBER_NOT_FOUND`・`AUTH_SUBSCRIBER_INACTIVE`・`AUTH_SUBSCRIBER_TERMINATED`（`AUTH_SUBSCRIBER_SUSPENDED` を置き換える）、`AUTH_STAMP_MISSING`・`AUTH_STAMP_MULTIPLE`・`AUTH_STAMP_INVALID`・`AUTH_STAMP_LOOKUP_ERR`、`AUTH_SUBSCRIBER_INVALID`・`AUTH_SUBSCRIBER_LOOKUP_ERR`、`EAP_IDENTITY_MISMATCH`、`AUTH_DUPLICATE_REPLAYED`・`ACCT_DUPLICATE_REPLAYED`、`RADIUS_OVERLOAD`、`VECTOR_*`（取得先の ID つき。`VECTOR_IMSI_NOT_FOUND` をなくし `VECTOR_REJECTED` に）、`SOURCES_RELOADED`、`ADMIN_CLIENTS_RELOADED`、`USAGE_COUNTER_RESET`・`USAGE_WRITE_ERR`、`ACCT_TENANT_UNKNOWN`・`ACCT_IMSI_UNKNOWN`・`ACCT_USAGE_TOO_OLD`・`ACCT_EVENT_TIMESTAMP_FUTURE`・`ACCT_STAMP_MULTIPLE`・`ACCT_STAMP_INVALID`・`ACCT_STAMP_LOOKUP_ERR`、`SESSION_SWEPT`・`SESSION_SWEEP_ERR`。
- `RADIUS_LOG_MASK_IMSI` の既定を `false` にする（決定事項 26）。
- 仮名と高速再認証で足した `event_id`（`PSEUDONYM_*`・`REAUTH_*`・`EAP_PERMANENT_ID_REQUESTED`・`EAP_FULLAUTH_ID_REQUESTED`・`EAP_IDENTITY_ENCRYPTED`）と項目は D-04 にある。端末の AKA-Client-Error のログ `EAP_CLIENT_ERROR`（WARN）には、`trace_id`・`imsi`（分かっていれば）に加えて、`requested`（その前に端末へ何を求めていたか: `permanent_id`・`fullauth_id`・`challenge`・`reauthentication`）、`nas_identifier`、`error_code`（AT_CLIENT_ERROR_CODE の値。属性があるとき）、`identity`（ID を求める前に端末が出していた Identity。あるとき）を出す（§8.5、§17.1 の PR15）。
- CUI で足した `event_id`: `CUI_KEYS_LOADED`・`CUI_KEYS_RELOADED`・`CUI_KEYS_NONE`（CUI を返す設定で鍵がなければ WARN）・`CUI_KEYS_LOAD_ERR`、`CUI_SKIPPED`（DEBUG。鍵がなくて回転の値を返さなかった）、`CUI_ISSUE_ERR`、acct の `ACCT_CUI_SCOPE_MISMATCH`（WARN。セッションで IMSI が決まったときと再送では DEBUG）・`ACCT_CUI_UNREADABLE`（DEBUG）・`ACCT_CUI_LOOKUP_ERR`。`AUTH_SUCCESS`・`REAUTH_SUCCESS` に `cui_kind`（`rotate`・`fixed`・`none`）と、あれば `cui`・`operator_name` を足した。
- 監査ログは Valkey の Stream（件数の上限つき）と、日ごとの追記だけの JSONL のファイル（`RADIUS_AUDIT_DIR`）に書く（aka-vecgen の決定事項 9）。本PoC の「標準出力が正本、Stream が写し」と、Admin-TUI のリダイレクト頼みの監査ログは、この 1 系統にまとめる。ファイルの形・日本時間の区切り・前の日の gzip・14 日での削除は aka-vecgen と同じ（段階 2-5 の K9）。

## 14. 配備

- compose に auth・acct・admin・Valkey・Fluent Bit を置く。データ面のノードで aka-vecgen と並べる。
- 1812/udp・1813/udp と 9444/tcp は、サービス用の WireGuard のアドレスにだけ結び付け、nftables の `DOCKER-USER` で送信元を絞る（概要 §5.3）。
- auth は、aka-vecgen が作る共有の Docker のネットワークに参加する（本PoC の `aka-av` を vector-gateway から auth に移す）。
- CUI の鍵のファイルは、ディレクトリ `deployments/cui/` をマウントして auth・acct・admin に渡す（§8.7。仮名の鍵と同じく、ファイルがなくても起動できる）。`RADIUS_CUI_PERIOD` は auth と admin に同じ値を渡す（admin は加入者の今の値を出すのに使う）。
- 仮名の鍵のファイルは、ディレクトリ `deployments/pseudonym/` をマウントして auth と acct に渡す（§8.5。ファイルがなくても起動できるように、secrets ではなくディレクトリにした）。
- 取得先の登録簿と、取得先ごとのクライアント証明書・鍵・サーバーの CA は、ディレクトリ `deployments/sources/` をマウントして渡す（段階 2-2 の B2）。管理クライアントのピンのファイルは Docker の secrets で、管理API のサーバー証明書はディレクトリ `deployments/certs/admin/` で渡す（段階 2-5）。読み直しは `docker compose kill -s HUP auth admin`。仮名の鍵のファイルの読み直しは、auth と acct に送る（`docker compose kill -s HUP auth acct`）。

## 15. 試験

| 層 | 内容 |
|---|---|
| 単体 | EAP の状態機械（AT_IDENTITY からの IMSI、再同期の上限 1）、刻印（信頼の印、2 つ以上、数字でない値）、ルールの評価、増分の計算（Gigawords、累計の減少、再送）、重複応答のキャッシュ、登録簿の読み直し（形の誤り、使用中の取得先の削除） |
| 結合（実際の Valkey、取得先の模型。段階 2 の実装では、結合試験は miniredis と偽の取得先と本物の UDP で書き、本物の Valkey は CI の「README の手順の通し確認」と検証機の通しで確かめた（T-01）） | 認証の流れ（拒否する IMSI で取得先を呼ばないこと）、Accounting と利用の集計、索引の掃除、管理API（状態、一括取得、セッションの絞り込み、利用の取り出し）、遮断器 |
| 結合（aka-vecgen） | aka-vecgen を相手に、EAP-AKA と EAP-AKA' の認証と再同期（eapaka_test）。本PoC の手順書の結合試験（T-03）は、Go のコードで動く試験に置き換えて CI で走らせる |
| E2E | aka-mvpset の `scripts/e2e.sh`（エッジを通す経路、刻印、状態による拒否。概要 §16.3） |
| 規模 | 加入者 20 万件・セッション 20,000 件で、ピーク 50 TPS を 30 分（概要 §16.1）。一覧とセッションの絞り込みの時間 |

## 16. Admin-TUI の機能の行き先

| 本PoC の Admin-TUI | MVP |
|---|---|
| 加入者・認可ポリシーの登録・編集・削除・停止と再開 | aka-ossbss の画面 → aka-provisioner → 管理API |
| CSV の取り込みと書き出し（鍵とシークレットを含む） | aka-ossbss の一括投入（概要 §10）。書き出しはなくす |
| RADIUS クライアント | コマンド（§12） |
| 統計 | `GET /status`、監視 |
| セッションの一覧と検索 | aka-ossbss の画面（`GET /sessions`） |
| セッションの索引の掃除 | 自動（§10.1） |

## 17. 進め方

### 17.1 段階

| 段階 | 内容 | 終わりの確かめ |
|---|---|---|
| 1 | リポジトリ `aka-radius` を作り、本PoC の履歴ごと移す。改名だけ（module パス、コマンド、環境変数の接頭辞、Docker のネットワーク名、イメージ名、文書） | 今の CI が通る |
| 2-1 | 1 つのモジュールと 1 つのコマンドにまとめ、Admin-TUI と vector-api を外す。auth と acct の共通の部分をまとめる（Gin はこの手順では外さない。2-2 と 2-3 で口ごと消える） | 単体、ビルド |
| 2-2 | 取得先の登録簿と取得先のクライアント（vector-gateway の取り込み、契約の R1〜R7。gateway の Gin が消える） | 単体、aka-vecgen との結合、検証機での最初の通し（eapaka_test で EAP-AKA・EAP-AKA'・再同期） |
| 2-3 | 加入者（状態、取得先、ルール）、刻印、判定の順の変更、Identity の取り方、重複応答のキャッシュ、要求の期限と上限、管理API 2.0.0 の加入者の口（provisioning-api を置き換える。Gin がすべて消える） | 単体、結合。**済み（2026-10-28）**: 下の「段階 2-3 で決めたこと」 |
| 2-4 | Accounting の作り直し（セッションの索引、増分、Gigawords、利用の集計）、`/sessions` と `/usage` の口 | 単体、結合。**済み（2026-10-28）**: 下の「段階 2-4 で決めたこと」 |
| 2-5 | 管理API 2.0.0 の残り（RADIUS クライアントと取得先の読み出し）、コマンド、ピンのファイル、監査ログの書き出し、healthcheck、共有のネットワークの名前 `eapaka-prov` を決め直す | 結合。**済み（2026-10-28）**: 下の「段階 2-5 で決めたこと」 |
| 2-6 | D-文書の改版、運用ガイド、README | 検証機で全体を通す（刻印はエッジの代わりの radsecproxy で付け、Accounting は radclient で送る）。**済み（2026-10-29）**: 下の「段階 2-6 で決めたこと」 |
| 6-5 | aka-mvpset の受入試験の予行で分かったことの直し（Accounting のセッションの作り直し、運用ガイドの HUP の注記） | 単体、結合（miniredis）、本物の Valkey 9.1.2。**済み（2026-11-18）**: 下の「段階 6-5 で決めたこと」 |

- 手順の組み替え（2026-10-27。aka-mvpset の概要 §18.5 の H3）: データの形と、それを読み書きする口は同じ手順で変える（管理API の加入者の口を 2-3 に、`/sessions`・`/usage` を 2-4 に移した）。
- 2-1・2-2 は aka-vecgen の 2-1 の後に行う（概要 §18.5 の H1）。
- 手順ごとに feature ブランチと develop への PR（squash）を作り、develop → main は段階 2 の終わりに 1 回だけ行う。D-文書は 2-6 でまとめて改版し、それまでは本書を正とする（概要 §18.5 の H6）。
- aka-provisioner との契約の試験は、aka-provisioner を作り直す段階 3-1 で行う（概要 §18.5 の H4）。

段階 2-3 で決めたこと（2026-10-28。確認事項 G1〜G12 はすべて推奨案で合意）:

- G1: 1 つの feature ブランチと 1 つの PR にした（加入者のデータの形を変えると auth と admin が同時に変わるため）。
- G2: 本PoC の形のデータ（鍵と SQN の入った `sub:`、`policy:`）は移し替えない。`state` のない `sub:` は、ベクターを取らずに拒否する（`AUTH_SUBSCRIBER_INVALID`）。管理API では 500 になる。
- G3: `masterdata`・`model`・`validation`（と使われていない `apperr`・`httputil`）を、`internal/subscriber` に置き換えた。登録・変更・状態の変更・削除は Lua で `sub:`・`subs`・`cnt:src:{id}` を一度に書き換える（Lua の中で取得先ごとの数のキーを組み立てるので、Valkey は単一ノード）。ルールの評価（`subscriber.Match`）も同じパッケージにし、`internal/auth/policy` を消した。
- G4: admin は取得先の登録簿のディレクトリを読み取り専用でマウントし、ID と証明書の期限だけを読む（鍵は読まない。`source.ReadInfos`）。`SIGHUP` で読み直す。auth は、加入者が指している取得先（`cnt:src:{id}` が 0 でない）を消す読み直しを断る（2-2 の B3）。
- G5: RADIUS クライアントの「刻印を信頼する」の印（`client:{ip}` の `trust_stamp`）は auth が読むだけ。印を付けるのは、2-5 のコマンドができるまで Valkey に直接書く。予備の共有シークレットで受けた送信元は印なしとして扱う。
- G6: IMSI は EAP-Response/Identity の Type-Data と AKA-Identity の AT_IDENTITY から取り、User-Name は判定に使わない（違えば `EAP_IDENTITY_MISMATCH`）。鍵の導出に使う Identity は `eap:` の `identity` に残し、再同期でも使う（RFC 4187 §7）。
- G7: 要求の期限（`RADIUS_REQUEST_TIMEOUT`、既定 4 秒）と同時に処理する上限（`RADIUS_MAX_INFLIGHT`、既定 256）を、auth と acct に共通の受け口（`radiussrv.Guard`）に入れた。上限を超えた要求は応えずに捨て（`RADIUS_OVERLOAD`。1 秒に 1 回に間引く）、期限を過ぎた処理は拒否で終える。
- G8: 重複応答のキャッシュは `radiussrv.Guard` に作り、auth と acct の両方に入れた（§9 のとおり。件数の上限 50,000、超えたら古いものから消す）。処理中の重複は捨て、応えなかった要求（捨てた、パニック）は印を残さない。
- G9: Accept のときに `sess:` に `tenant_id` を書く。`eap:` に `identity`・`tenant_id`・`rule_index`・`vlan_id`・`session_timeout` を足した。セッションの索引の作り直しと利用の集計は 2-4。
- G10: 管理API は `net/http` の `/admin/v2` で作り直し、`/status`・加入者の 8 つの口・`/audit-logs` にした。`/admin/v1` はすべてなくした（Gin が依存から消えた）。管理クライアントのピンは 2-5 まで `RADIUS_ADMIN_CLIENTS` のまま。監査ログの Stream は `audit` に改め、項目を aka-vecgen にそろえた（日ごとのファイルは 2-5）。RADIUS クライアントの ID の採番（本PoC の起動のときの処理）もなくした（RADIUS クライアントは 2-5 のコマンド）。
- G11: §11.1 の `cause` の名前を直した。
- G12: OpenAPI は `docs/openapi/admin-api.yaml`（2.0.0-draft）。`provisioning-api.yaml` は D-13 と一緒に 2-6 で廃止の記録をする。刻印を付けた通しは 2-6（エッジの代わりの radsecproxy）。
- そのほか: IMSI は本PoC と同じ 15 桁、ルールの値の範囲（NAS-Identifier 253 バイト、SSID 32 バイト・32 個、VLAN 1〜4094、Session-Timeout 1〜86400 秒）も本PoC と同じ。SSID の `*` はほかの SSID と混ぜられない。`/status` に取得先ごとの加入者の数を出す（遮断器の状態は auth の中にあるので 2-5 で決める）。

段階 2-4 で決めたこと（2026-10-28。確認事項 J1〜J12 はすべて推奨案で合意）:

- J1: 1 つの feature ブランチと 1 つの PR にした。
- J2: 前回の累計を、セッションではなく重複の判定のキー（`acct:seen:…`。Hash）に持つ（§10.2 を改めた）。1 つの Accounting につき 1 つの Lua（`internal/acct/store` の `accountScript`）で、重複の判定・増分・累計の更新・集計への足し込み・セッションと索引の更新を行う。
- J3: 重複の判定のキーは `acct:seen:{送信元の IP}:{NAS-Identifier（なければ NAS-IP-Address）}:{Acct-Session-Id}`（エッジの奥の AP の間で Acct-Session-Id が重ならないように）。
- J4: 増分は今回の累計から前回の累計を引いたもの。Start の重複・Stop の後の Stop・同じ値の Interim は数えない。累計が減ったら、その値をそのまま増分にする。順序の誤り（`no_start_received`・`interim_after_stop`・`start_after_stop`）はログを出して数える。Stop の後の Start は 0 から数え直す。
- J5: 日は Event-Timestamp（受け取った時刻より 1 時間以上先なら受け取った時刻。`ACCT_EVENT_TIMESTAMP_FUTURE`）の日本時間の日付。7 日より前の日には足し込まない（`ACCT_USAGE_TOO_OLD`）。集計のキーは、その日の始まりから 8 日で消える。
- J6: テナントは、信頼する刻印 → 重複の判定のキーに残したテナント → セッションのテナントの順。どれもなければ `0`（`ACCT_TENANT_UNKNOWN`）。IMSI は、セッション → 重複の判定のキー → User-Name の永続 ID の順。分からなければ集計しない（`ACCT_IMSI_UNKNOWN`）。
- J7: auth は Access-Accept で集計に `auth_ok` を 1 足す（`internal/usage`。書けなくても Accept を返し、`USAGE_WRITE_ERR`）。
- J8: セッションと索引は `internal/sessions`（auth・acct・admin で共通）。auth が Accept で作って索引に足し、acct が Start・Interim で期限を延ばし、Stop で消す。acct が起動のときと 1 時間ごとに期限切れの索引を消す（`SESSION_SWEPT`）。本PoC の `idx:user:` はなくした。
- J9: `GET /sessions` は `tenantId` か `imsi`（カンマ区切り 100 件まで）のどちらか 1 つが必須。期限の早い順、1 ページ 1,000 件まで、カーソルは位置。
- J10: `GET /usage` は `date`（日本時間の `YYYY-MM-DD`）が必須。テナントと IMSI の辞書順、1 ページ 1,000 件まで。
- J11: `/status` に、acct が数えたセッションの数と時刻を出す（`sessionCount`・`sessionsCountedAt`）。
- J12: Accounting-On/Off はログだけ。acct の試験は、gomock をやめて偽物と miniredis で書き直した（`internal/acct/mocks` を消した）。
- そのほか: acct は、記録できない（Valkey に書けない）ときは Accounting-Response を返さない（NAS に送り直させて、利用の集計の取りこぼしを防ぐ。本PoC は書けなくても応答していた）。acct も刻印の Vendor-Id・Vendor-Type（`RADIUS_STAMP_VENDOR_ID`・`RADIUS_STAMP_VENDOR_TYPE`）を読む。累計は Lua の数（倍精度）で扱うので、1 つのセッションで 2^53 オクテット（約 9 PB）までは正確。

段階 2-5 で決めたこと（2026-10-28。確認事項 K1〜K15 はすべて推奨案で合意）:

- K1: 1 つの feature ブランチと 1 つの PR にした。aka-vecgen の Fluent Bit の重ね合わせ（K14）は aka-vecgen の main に直接コミットした。
- K2: RADIUS クライアントは `client:{ip}`（`name`・`secret`・`trust_stamp`・`created_at`・`updated_at`）と索引の Set `clients`（`internal/clients`）。§6.1 の `idx:client:{id}`・`seq:client` は消した。コマンド `client add / list / update / remove`（admin のコンテナ）。`-trust-stamp` は必須、共有シークレットは標準入力の 1 行か `-generate`（16〜128 文字、空白と制御文字を除く ASCII）。IP は auth・acct が引く形に直す（IPv4 に写した IPv6 は IPv4、ゾーンつきは誤り）。Valkey に直接書いたクライアントは索引にないので、一覧に出ない（消して入れ直す）。
- K3: `GET /clients` は全件を IP の順に返す（共有シークレットは返さない）。`/status` に `clientCount`。
- K4: auth が遮断器の状態を `stat:sources`（JSON）に、状態が変わったときと 30 秒ごとに書く。admin は `/status` と `/sources` に `circuitBreaker`（`state`・`since`・`reportedAt`）を出す。報告がなければ返さない。
- K5: `GET /sources` はクライアント証明書の主体名・期限・フィンガープリントと、サーバーの CA の主体名と期限を返す（鍵とファイルのパスは返さない）。
- K6: `sources check` は auth のコンテナで動かす（`docker compose run --rm --no-deps auth sources check`）。接続の確かめは、遮断器を通さずに基底の URL へ GET を 1 回送り、HTTP の応答が返るか（TLS 1.3 では、取得先がクライアント証明書を断ったことはハンドシェイクの後でしか分からないため、ハンドシェイクだけでは足りない）。
- K7: 管理クライアントのピンは `RADIUS_ADMIN_CLIENTS_FILE`（既定 `/run/secrets/admin-clients`。compose の secrets）。形は aka-vecgen と同じ。環境変数 `RADIUS_ADMIN_CLIENTS` はなくした。`SIGHUP` でピン・サーバー証明書・取得先の登録簿を読み直す（それぞれ、失敗したら前のまま）。ピンが 1 つもないファイルは、起動でも読み直しでも誤りにした（aka-vecgen は空のファイルを受ける。aka-radius の admin は管理API のためだけのコンテナなので、だれも使えない状態で動かさない）。`/status` に `adminClientsLoadedAt`。
- K8: `admin-cert`（表示）と `admin-cert create -hosts … -out <dir>`（自己署名、`server.pem` 644・`server.key` 600、上書きは `-force`、監査ログ `admin-server-certificate.create`）。`fingerprint` は標準入力の PEM。
- K9: 監査ログは `internal/audit`（admin とコマンドで共通）。`RADIUS_AUDIT_DIR`（既定 `/var/lib/aka-radius/audit`）・`RADIUS_AUDIT_RETENTION_DAYS`（14）・`RADIUS_AUDIT_MAX_LEN`（10000。`RADIUS_ADMIN_AUDIT_MAX` を改めた）。admin は起動のときにディレクトリに書けるかを確かめ、起動のときと 1 時間ごとに圧縮と削除をする。
- K10: healthcheck の口は `internal/health`（`RADIUS_HEALTH_ADDR`、既定 `127.0.0.1:9090`、`GET /healthz`、Valkey の PING を 1 秒まで）。compose の healthcheck は `aka-radius healthcheck`。
- K11: イメージは `gcr.io/distroless/static-debian13:nonroot`（UID 65532）。マウントするファイルは 65532 で読めるようにする（README の「起動手順」）。
- K12: admin の profile を外し、既定の `docker compose up` で起動する。
- K13: 共有のネットワークは `aka-radius-admin`（`RADIUS_ADMIN_SHARED_NETWORK`）、admin の別名も `aka-radius-admin`。証明書は `deployments/certs/admin/`。aka-provisioner の重ね合わせの付け替えは段階 3-1、D-文書の直しは 2-6。
- K14: Fluent Bit の出力に `app.vecgen`（`vecgen.log`）と `app.vecgen-valkey`（`vecgen-valkey.log`）を足した。aka-vecgen 側は `compose.fluent-bit.yaml`。
- K15: OpenAPI を 2.0.0 にした。
- K16（2-5 のマージの後の develop の CI で見つけた）: 2-3 の重複応答のキャッシュ（`radiussrv.Guard`）は、応答を送ってからキャッシュに入れていたので、その間に届いた再送を処理中として捨てていた（acct の結合試験がたまに落ちた）。応答はキャッシュに入れてから送るように直した。これだけでは足りず、段階 2-6 の確認事項 M11 で補った: `layeh.com/radius` の `PacketServer` も、同じ送信元と Identifier の要求をハンドラーが戻るまで黙って捨てていた。`radiussrv.Server` の一番外のハンドラーで処理を goroutine に渡してすぐに戻り、重複は `Guard` だけで扱う。停止のときは、処理中のパケットが応答を送り終えるのを待ってから待ち受けを閉じる。

段階 2-6 で決めたこと（2026-10-28〜29。確認事項 M1〜M11 はすべて推奨案で合意）:

- M1: 順は、検証機の通し → 小さなコードの直しと運用ガイド・README（PR 1 つ）→ D-文書（PR 1 つ）→ develop から main へ、とした。ただし M6 のコードの直しは検証機の通しより先に入れた（通しで直しとバックアップからの戻しも確かめるため。読み替え）。
- M2: D-文書の分け方は §17.2 のとおり。
- M3: 廃止する文書はファイルを消し、ドキュメント一覧に「廃止した文書」の節を作って、最後の版・廃止した日・移した先・本PoC の固定のコミット（`1f8aad1`）のその文書へのリンクを残す。
- M4: 改版した D-文書は、コード・OpenAPI・運用ガイドを正にして参照し、その写し（compose の全文、main.go、構造体の定義、試験の一覧など）を持たない。本書は決定事項と段階の記録として残し、題の「（下書き）」を外した。
- M5: 運用ガイド `docs/operation-guide.md` を新しく作り（12 章。aka-vecgen と同じく版数を持たない）、廃止する O-01〜O-04 の要る部分を取り込んだ。README は起動と基本の操作に絞り、ドキュメントの節は案内だけにした。
- M6: 小さなコードの直し: Valkey の `maxmemory 1gb`、1812・1813/udp の公開先 `RADIUS_UDP_BIND`（既定 `127.0.0.1`）、Valkey のバックアップと戻しのスクリプト（`scripts/`）、lnav の書式、管理クライアントを断るイベントの名前 `ADMIN_CLIENT_REJECTED`（aka-vecgen にそろえた）、CI の「README の手順の通し確認」。
- M7: 検証機の通しは aka-mvpset の `verify/stage2/`（29 項目。2026-10-29 に 29/29）。エッジの代わりの radsecproxy は、Debian 13 の 1.11.2 をテナントごとに 1 つ、UDP から UDP へ刻印を付けて使った（aka-mvpset の概要 §18.5 の H7 が書いていたパッチ版の radsecproxy ではなく、刻印を付けるだけなので配布の版で足りる。読み替え）。radclient はコンテナで動かした。
- M8: 段階 2 の締めは、develop から main への PR を merge commit でマージし（タグは付けない）、aka-mvpset の `versions.env` の `VECGEN_REF`・`RADIUS_REF` を更新する。
- M9: §7.1・§14 の取得先の証明書の渡し方を、Docker の secrets からディレクトリのマウントに改めた（段階 2-2 の B2）。§17.2 を M2 の分け方に改めた。
- M10: CLAUDE.md の案内を、改版した D-文書と運用ガイドに向け直した。
- M11: §17.1 の K16 の行に書いたとおり（RADIUS のライブラリの重複の判定に再送を捨てさせない）。
- N1（2-6 の途中で見つけた）: 固定の時刻で期限（EXPIREAT）を付ける試験が、miniredis の時計が実際の時刻のままのため、日付が進むと落ちた（acct の記録の 3 件は 2026-10-29 から）。試験で miniredis の時計を同じ時刻に合わせた（#12）。
- N2（2-6 で見つけ、段階 3 の始めに直した）: admin が起動のときに Valkey に届かないときのログにも `VALKEY_CONN_ERR` を付けた。lnav の書式の項目を今のログに合わせた（ないものを消し、`acct_session_id`・`tenant_source`・`reason`・`rule_index`・`delta_*` を足した）。取得先のクライアントと登録簿の読み込みを `encoding/json/v2` にした（§4。登録簿の知らない項目と後ろに続くデータは、今までどおり誤りにする。取得先の応答の項目の名前は、大文字と小文字を区別して照合するようになった）。

段階 6-5 で決めたこと（2026-11-18。aka-mvpset の確認事項 C6-4・C6-6 は推奨どおりで合意）:

- 背景: aka-mvpset の段階 6-4 の受入試験の予行（業者の AP と実機の端末を一晩つないだ）で、端末が PMKSA のキャッシュでつなぎ直すと、AP は前の Class を付けて Accounting を送るが、Access-Accept がないのでセッションがなく、`ACCT_SESSION_NOT_FOUND`（WARN）が一晩に 163 回出た（利用は集計されていた）。セッションの一覧にもその端末が出なかった。
- C6-4: Accounting の Start・Interim で、Class があってセッションがなく、IMSI が分かれば（セッション → `acct:seen` → User-Name の順）、記録の Lua の中でセッションを作り直す。`imsi`・`tenant_id` は Accounting で決めた値（テナントは刻印 → `acct:seen` → `0`）、`start_time` は今から Acct-Session-Time を引いた時刻、索引も書く。ログは `ACCT_SESSION_RESUMED`（INFO。`class_uuid`・`imsi`・`tenant_id`）。Class がない・IMSI が分からない・Stop のときは今どおり作らず、`ACCT_SESSION_NOT_FOUND`（WARN）。D-02（r28）・D-04（r41）・D-06（r23）・D-10（r20）・O-05（r29）・ドキュメント一覧（r74）を改版した。
- C6-6: 運用ガイド 3 章の `SIGHUP` に、送ったコンテナはホストを再起動すると Docker だけでは起き上がらないこと（aka-mvpset の T5-15）と、送った後に `docker compose up -d` で印を消すこと（aka-mvpset の配置では `aka-compose-up.service` が起こす）。
- 試験: `TestAccount_SessionResumed`（作り直し、開始の時刻、索引、次の Interim は作り直さない、Stop で消す、Stop・IMSI なし・Class なしでは作らない、刻印のない Start）、`TestIntegration_AccountingResumesSession`（RADIUS の受け口から。直す前のコードで落ちることを確かめた）、`TestProcess_ResultLogs`（INFO と WARN の出し分け）。Lua は本物の Valkey 9.1.2 でも同じに動くことを手元で確かめた。

仮名と高速再認証で決めたこと（2026-12-06。aka-mvpset の確認事項 PF1〜PF10・PR1〜PR12 と、実機での確かめの後の PR13〜PR19）:

| # | 決めたこと |
|---|---|
| PF5 | 何を渡すかの切り替えは、ノード全体の設定 1 つ（`RADIUS_IDENTITY_ISSUE`）。テナント・加入者の単位は後の版 |
| PF6・PR9 | 課金レコードの認証の成功（`auth_ok`）はフル認証だけ。高速再認証は `reauth_ok` に別に数え、`/usage` に項目を足す |
| PF10・PR11 | AT_RESULT_IND、EAP-Nak（方式をまたぐ再認証）、EAP-Key-Name は入れない。公開鍵で暗号化された永続 ID は、見分けて拒否するだけ |
| PR1 | EAP-Success と EAP-Failure の Identifier を、直前の EAP-Response の Identifier と同じにする（RFC 3748 §4.2）。本PoC からの作りは ＋ 1 で、実機は受けていたが、試験の道具（eapaka_test）の規則 R-04 が不合格にする |
| PR3 | 仮名は対応表を持たず、TS 33.234 §6.4 の形に合わせた 23 文字（§8.5） |
| PR4 | 仮名の鍵は世代つきのファイル。最後の行の鍵で発行し、`SIGHUP` で読み直す。Valkey のバックアップとは別に保管する |
| PR5 | 文脈は `reauth:{再認証 ID}` と `reauth:imsi:{imsi}`。IMSI ごとに 1 つ、1 回で使い切り。回数の上限と期限は設定 |
| PR6 | 文脈の鍵は、鍵のファイルの鍵から導いた鍵で包んで持つ。「aka-radius は長期の鍵（Ki・OPc）を持たない」は変わらない |
| PR7 | 高速再認証でも、状態・刻印・ルールを毎回確かめる。テナントか採るルールが変わればフル認証にする。状態・ルール・取得先の変更と削除で文脈を消す |
| PR8 | 高速再認証の Accept でも新しいセッションと Class を作る。Accounting の IMSI の出どころに「User-Name の仮名を戻す」を足す |
| PR10 | 管理API に文脈を消す口と、`/status` の数を足す（2.1.0）。aka-provisioner は中継せず、aka-ossbss の画面も作らない（後の版） |
| PR12 | aka-vecgen の側だけで止めた加入者が、文脈の残るあいだ高速再認証で通ることは、運用ガイドに書く（表の下。期限と回数の既定を短くする案は PR16 で入れないと決めた） |
| PR13 | 仮名は時間の期限で断らない。`RADIUS_PSEUDONYM_MAX_AGE` の既定を `720h` から `0`（期限なし）にした。鍵で戻せる仮名は発行からの時間によらず受け、読めなくなるのは鍵の行を消したとき（と鍵を失ったとき）だけ。理由: 永続 ID を返さない設定の端末は、読めない仮名のまま自分では戻れない。仮名は認証の材料ではない。もとの TS 33.234 にも時間の期限はない。0 以外の値は今までどおり設定でき、過ぎた仮名は `expired` で読めない扱いになる |
| PR14 | 仮名の鍵は定期には入れ替えない（漏えいの疑いなどのときだけ新しい鍵を足す）。古い鍵の行は、その鍵の仮名が届かなくなったのを確かめてから消す（`PSEUDONYM_ACCEPTED` の `key_indicator`。MVP セットの KPI では、鍵の印ごとの受理の数として見えるようにする。aka-mvpset の側で足す）。古い行を消すと、その鍵の仮名を持つ「永続 ID を返さない設定」の端末は戻れなくなる。鍵の印は 16 個まで |
| PR15 | 永続 ID を返さない端末（読めない仮名で AT_PERMANENT_ID_REQ を断る端末）は、サーバーの側では救えない。ログ `EAP_CLIENT_ERROR` に `requested`・`nas_identifier`・`error_code`・`identity` を足し、`PSEUDONYM_UNREADABLE` は `expired` のときに `imsi`・`key_indicator`・`issued_at` も出して、運用者が見つけて案内できるようにした。そのために会話の状態に `asked_identity`・`asked_imsi` を持つ（判定には使わない）。対処は端末の側で、その設定をオフにする |
| PR16 | 高速再認証の回数と期限は 32 回・24 時間のまま（変えない）。aka-vecgen の側だけで止めた加入者が最長 24 時間は高速再認証で通ることは、運用ガイドに書いたとおり（PR12） |
| PR17 | `RADIUS_IDENTITY_ISSUE` のコードの既定は `none` のまま。前の版から入れ替えて `.env` を変えなければ今までどおり動き、鍵のファイルも要らない。運用者が鍵を置いて `both` にして使い始める（運用ガイド 13.2）。切り替えはノード全体に効くが、効くのは各端末の次のフル認証からで、`none` に戻しても発行済みの仮名は読める |
| PR18 | Accounting の IMSI の決め方は変えない（まず Class のセッション、次に User-Name の永続 ID か読める仮名）。Access-Accept に User-Name を返して AP に使わせる案は入れない。User-Name が再認証 ID や読めない ID で、セッションも失っているとき（Valkey を戻した直後など）は IMSI を決められない |
| PR19 | aka-radius を相手にした実機の確かめは、認可のルールの Session-Timeout を短く（120 秒）して端末を置いたまま取る（MVP セットの側の手順）。aka-radius の仮名（大文字と `-`・`_` を含む 23 文字）を端末がそのまま返すかは、基準取りでは分からなかった（hostapd の仮名は小文字の 16 進）。この確かめで、2 種ともそのまま返すと分かった（2026-12-07〜09。表の下の「aka-radius を相手にした実機での確かめ」）。仮名の文字の形は変えない |
| W1 | realm のない仮名と再認証 ID を、Identity の解析で受ける（2026-12-08。実機の確かめで見つけた）。ほかの EAP サーバー（realm を付けずに再認証 ID を渡すもの）から来た端末は、その再認証 ID を realm なしで出す。前の作り（本PoC から）は `@` のない ID をすべて `EAP_IDENTITY_INVALID` で拒否し、端末は再起動やネットワークの削除をしても ID を持ったままなので、つながれないままになった。受けた後は、文脈のない再認証 ID・読めない仮名として、仮名か永続 ID を求める。realm のない永続 ID は拒否のまま。realm のない ID で始まった認証で渡す次の再認証 ID には realm を付けない |

- 確認事項にないこと: 再認証 ID に AT_FULLAUTH_ID_REQ を送った後にまた再認証 ID が返ったら、拒否せずに AT_PERMANENT_ID_REQ を送る（TS 33.234 §6.4.2 の順。試験の道具が同じ ID を返す動きで分かった）。鍵のファイルは compose の secrets ではなくディレクトリのマウントにした（ファイルがなくても起動でき、前の版から入れ替えても設定を変えなければ今までどおり動く）。文脈のある IMSI を数えるために索引 `reauth:index` を足した。ノードの上のコマンド `reauth clear` を足した（管理API の文脈を消す口と同じ働き。aka-provisioner がその口を中継しないあいだ、運用ではこれを使う）。鍵のファイルの読み直しの誤りは、起動のときと同じ `PSEUDONYM_KEYS_LOAD_ERR` で出す（`*_RELOAD_ERR` の名前は作らない）。
- aka-vecgen の側だけで止めた加入者は、高速再認証が取得先を呼ばないので、文脈が残るあいだ（期限と回数の上限まで）通る。止めるときは aka-radius の側を止める（aka-ossbss の「両方を止める」は、aka-radius の側を先に止める）。
- 仮名の期限・再認証の回数と期限・`RADIUS_IDENTITY_ISSUE` の既定の値は、2026-12-06 に実機での確かめの後に決めた（PR13・PR16・PR17。変えたのは仮名の期限の既定だけ）。
- 実機での確かめ（2026-12-06。実機 2 種で、別の EAP サーバー hostapd 2.12 を相手に端末の素の動きを取った）で分かったこと: 端末は、渡した仮名（realm なし）に自分で realm を付けて出し、再認証 ID は渡したものをそのまま出す。AT_FULLAUTH_ID_REQ には仮名、AT_PERMANENT_ID_REQ には永続 ID で答える（既定の設定の 2 種とも）。ある OS には永続 ID を返さない設定があり、オンにした端末は仮名を読めないと AKA-Client-Error を返して、自分では戻れない（§8.5）。端末によっては再起動をまたいで再認証 ID と文脈を保つ。AP は Accounting の User-Name に EAP-Response/Identity の値をそのまま入れる。ほかの EAP サーバーの仮名を持ったままの端末が来ることがある。Wi-Fi の入れ直しだけでは EAP は起きない。
- aka-radius を相手にした実機での確かめ（2026-12-07〜09。同じ実機 2 種、どちらも EAP-AKA。MVP セットの VPS で、RadSec のエッジ 2 台と業者の AP を通した。台本と細かい結果は aka-mvpset の `verify/reauth/vps/`）で分かったこと: aka-radius の仮名（大文字と `-`・`_` を含む 23 文字）を、2 種とも realm を付けて文字を変えずに返す。realm つきで渡した再認証 ID もそのまま返し、高速再認証が通る（カウンターが 1 ずつ進み、取得先は呼ばれない）。文脈を消すと、次は AT_FULLAUTH_ID_REQ に仮名で答えてフル認証になる。加入者を止めると次の認証し直しで拒否され、戻した後は仮名から始まる。1 時間ごとの認証し直しで 23 回続けて高速再認証が通り、フル認証から 24 時間を過ぎた最初の回は `no_context` でフル認証になった（その 24 時間に取得先を呼んだのはフル認証の 1 回だけ）。32 回の上限の後は、端末は仮名から始めた。AP が別のエッジへ切り替わった先でも、高速再認証が続いた（2 種とも）。Accounting の IMSI が決まり、利用の集計の `authOk`・`reauthOk` がログの回数と合った。この確かめで W1（上の表）を見つけて直し、同じ端末で通ることを確かめた。確かめていないもの: ほかの種類の端末、EAP-AKA' の実機での高速再認証。
- 規模と復旧（2026-12-06〜07。aka-mvpset の確認事項 SR1〜SR8、概要 §20.7）: 文脈 1 件は、Hash が 676 バイト（EAP-AKA）・753 バイト（EAP-AKA'）、IMSI から引くキーが 80 バイト、索引が 1 要素あたり約 77 バイト。20 万件で `used_memory` が 168 MiB 増える（1 件あたり約 880 バイト。包んだ鍵の項目が長く、Hash が Valkey の小さい作りにならないため、項目の長さからの机上の概算 100〜140 MB より大きい）。加入者 20 万とセッションの分に足しても、`maxmemory` 1 GB の 4 割ほどに収まる。Valkey を戻すと、使い終えた再認証 ID の文脈が戻る（§8.6。SR8 で、製品は変えずに文書に書くと決めた）。
- go-eapaka を v0.3.0 に上げた（AT_ENCR_DATA の暗号化、再認証の鍵の導出、追加のデータつきの AT_MAC）。
- 試験: `internal/pseudonym`（符号化、鍵の世代、包む・開ける）、`internal/reauth`（置く・取り出す・消す・数える、鍵の入れ替え）、`internal/subscriber`（変更で文脈が消える）、`internal/auth/engine`（仮名の発行と利用、ID の要求の順、高速再認証、フル認証に落とす条件、応答の誤り、Identifier）、`internal/acct/processor`（仮名の User-Name）、`internal/admin/api`（文脈を消す口、数、`reauthOk`）。高速再認証の検査は、1 つずつ外すと試験が落ちることを確かめた。
- 手元の通し（aka-mvpset の `verify/reauth`）: 試験の道具の仮名と再認証のケースが、規則を既定のまま通る。別のエッジで高速再認証、別のテナントのエッジではフル認証、加入者の停止とルールの変更で文脈が消える、鍵の世代の入れ替え、発行の設定の切り替え、仮名の User-Name の Accounting。

**Chargeable-User-Identity で決めたこと（2026-12-30。MVP セットの v1.6.0。作りは §8.7）**

きっかけは、ローミングの連合（OpenRoaming）で ID を出す側に求められることの整理。外との調整が要るものは入れず、aka-radius の中で閉じるもの（CUI と Operator-Name）に絞った。

| # | 決めたこと |
|---|---|
| CX1・CY1 | 範囲は、aka-radius の CUI と Operator-Name、加入者ごとの設定、管理API（2.2.0）。入れない: 連合の PKI の受け口、連合の属性、3GPP の realm の DNS、プロファイルの配布、拡張した Reply-Message、公開鍵で暗号化した永続 ID（今までどおり拒否）、Acct-Session-Id のない要求の拒否。aka-provisioner は値から加入者を引く口を中継し、aka-ossbss は画面を足す |
| CX2 | 返す条件は `RADIUS_CUI`（`off`・`requested`・`always`）。既定は `requested`（求められたら返す） |
| CY2 | 回転か固定かは加入者ごと（`cui.mode`。既定は `rotate`、設定のない加入者も `rotate`）。ノード全体の切り替えは持たない。変更は次の認証（高速再認証を含む）から効き、高速再認証の文脈は消さない |
| CX4 | 回転の値は対応表を持たず、鍵で作る（同じ加入者・同じ範囲・同じ期間で同じ値）。期間は `RADIUS_CUI_PERIOD`（既定 24 時間、2 時間〜31 日） |
| CX5・CY6 | 回転の値の範囲は、刻印のテナントと Operator-Name の組。固定の値は、その加入者のテナントの AP からの認証に返す（Operator-Name が付いていても同じ値）。後でほかの経路を足すときは、その経路には回転の値を返す |
| CY3 | 固定の値は、テナントの管理者が決める（1〜64 文字。英数字と `.` `_` `-` `@`）。回転の値は、固定の値に使えない文字 `~` で始めて見分ける。値は AP と Accounting に流れるので、秘密を入れない |
| CY4 | 同じ固定の値を、複数の加入者に付けられる（テナントの中でも、またいでも断らない） |
| CX6・CY7 | 自社は、値から加入者を引ける（回転の値は鍵で戻す。固定の値は索引）。口は管理API の `GET /cui/lookup` と、ノードの上のコマンド `cui decode`。値を作る向き（IMSI と日時から値）の口は作らない（加入者の今の値は `GET /subscribers/{imsi}` の `cui.current`） |
| CY8 | 鍵は CUI 専用のファイル（仮名の鍵と別）。鍵がなくても起動し、回転の加入者に CUI を返さない。固定の値は鍵なしで返す |
| CY9 | さかのぼれる期間は §8.7 の表。回転の値は、鍵の行を 13 か月は消さない運用で保証する |
| CX9 | Accounting の IMSI の決め方に CUI を足す（Class のセッション → 前回の記録 → CUI → User-Name）。回転の値は範囲が合うものだけ、固定の値は刻印のテナントの加入者の 1 人に決まるときだけ使う。ログとセッションと管理API に、返した CUI と Operator-Name を出す |

- 確認事項にないこと・作るときに決めたこと:
  - 期間の長さは 1 時間の倍数に限り、区切りを日本時間にそろえた（24 時間なら日本時間の 0 時。利用の集計の日と同じ）。期間の始まりと長さを値に入れた（設定を変えた後も、前の値の期間を戻せる）。
  - 鍵のファイルの鍵をそのまま使わず、HKDF-SHA256 で導いた鍵を使う（仮名の鍵と同じファイルを置かれても、仮名と CUI が同じ鍵にならない）。
  - CUI を求める印は、1 回の認証の最初か最後の Access-Request のどちらかにあればよい（最初の要求の印と Operator-Name を、会話の状態 `eap:{traceId}` に持つ）。
  - Operator-Name は、印字できる ASCII（空白なし）のものだけを使い、そうでなければ、ないものとして扱う。
  - 登録（`POST /subscribers`）では CUI の設定を受けない（`rotate` で始まり、`PATCH` で決める）。
  - 管理API の `cui.current` は、Operator-Name のない要求に返す値で、ルールのテナントが 1 つに決まるときだけ出す。admin も `RADIUS_CUI_PERIOD` を読む（auth と同じ値を渡す）。
  - 逆引きの口は読み出し（`GET`）にした（中継する aka-provisioner は、書き込みにだけ `Idempotency-Key` を求める）。監査ログは、呼び出した側（aka-ossbss）が残す。ノードの上のコマンド `cui decode` は、操作者と理由を必須にして監査ログに残す。
  - 逆引きの範囲の確かめは、加入者のルールのテナントと、要求で渡された Operator-Name の組で行う（加入者を削除した後と、ルールのテナントを変えた後は、IMSI と期間は戻せるが、範囲は確かめられない）。
  - 鍵がないときのログは、起動のときの WARN（`CUI_KEYS_NONE`）にとどめ、認証ごとには DEBUG（`CUI_SKIPPED`）にした（認証のたびに WARN を出さない）。
  - Accounting では、固定の値も刻印のテナントの中でだけ使う（ルールに刻印のテナントを持つ加入者に絞る。ほかのテナントの AP が、ある加入者の固定の値を Accounting に付けても、その加入者の利用に数えない）。範囲の合わない回転の値の WARN は、その CUI で IMSI を決めようとしたとき（Class のセッションがないとき）に限った（Access-Request と Accounting で Operator-Name の付け方が違う NAS で、Accounting のたびに WARN を出さない）。
  - 鍵が 1 行もない鍵のファイルは、鍵がないのと同じに扱う（起動する）。仮名の鍵のファイル（次の ID を渡す設定で鍵がなければ起動しない）とは扱いが違う。
  - 固定の値の索引は、読むときに加入者の今の設定で確かめる（索引を知らない前の版に戻している間の削除などで、索引に残った IMSI を返さない）。
  - `RADIUS_LOG_MASK_IMSI` を `true` にしても、ログの `cui`・`operator_name` はマスクしない（AP に返している値で、回転の値は鍵がなければ IMSI に戻せない。固定の値はテナントの管理者が決めた文字列）。
  - 手元の確かめ（2026-12-30。aka-mvpset の `verify/reauth/cui.sh`。本物の Valkey・aka-vecgen・エッジの代わりの radsecproxy）で、29 項目が通った。エッジの代わりの radsecproxy は、属性 89・126 を要求も応答もそのまま通す。実機の AP と本物のエッジ（RadSec）では、まだ確かめていない。
  - 仮名の鍵のファイルの読み方と値の符号（鍵の印 ‖ ブロックを 22 文字にする）を、仮名と CUI で共通の関数に分けた（仮名の動きは変えていない）。

### 17.2 D-文書の扱い（S4。段階 2-6 の M2 で改めた）

段階 2-6 で、残す文書を改版し、要らなくなった文書を廃止した（ファイルを消し、ドキュメント一覧の「廃止した文書」に記録した）。今の版はドキュメント一覧にある。

| 区分 | 文書 | 中身 |
|---|---|---|
| 改版 | D-01 設計仕様書（「aka-radius 設計仕様書」に改題）、D-02 Valkey データ設計仕様書 | ほぼ全面。本書の §1〜§6・§14 を骨にした |
| 改版 | D-04 ログ仕様設計書 | `event_id` の一覧をコードと照合した。vector-gateway・vector-api・Admin-TUI の章を削り、管理API とコマンドの章を作り直した |
| 改版 | D-06 エラーハンドリング詳細設計書 | auth・acct・admin・コマンドの 4 つに組み直し、管理API の章（ProblemDetails と `cause`）を足した。遮断器の表をコードに合わせた |
| 改版 | D-08 インフラ設定・運用設計書 | compose と `.env` の全文の写しをやめ、構成を設計として書いた。D-12 の配置の話を取り込んだ |
| 改版 | D-09 Auth Server詳細設計書 | 縮約。取得先のクライアント（D-12 から）と認可を作り直し、EAP の状態機械（D-03 から）を取り込んだ。コードの写しを削った |
| 改版 | D-10 Acct Server詳細設計書 | Accounting の処理（1 つの Lua）を作り直し、コードの写しを要約にした |
| 改版 | D-13 | 番号を残して「管理API 詳細設計書」に作り直した（口の詳細は OpenAPI を正にする） |
| 改版 | E-01、E-02、T-01、O-05、S-01、ドキュメント一覧 | 今の作りに合わせて縮めた。一覧は「aka-radius ドキュメント一覧」に改題し、「廃止した文書」の節を作った |
| 廃止（運用ガイドに統合） | O-01 操作ガイド、O-02 ポリシー設定ガイド、O-03 障害対応手順書、O-04 バックアップ・リストア手順書 | 運用ガイドの 4〜6・10・12 章 |
| 廃止（ほかの D-文書へ） | D-03（状態機械は D-09 へ、ベクターの取得の口は契約へ）、D-12（D-09 と D-08 へ）、E-03（D-01・D-09・D-10・E-02 へ） | — |
| 廃止 | D-05・D-07（Admin-TUI）、D-11（vector-api）、T-02〜T-04（試験は Go のコードと CI、E2E は aka-mvpset）、B-01〜B-03（配置は aka-mvpset の段階 5 の文書）、`docs/openapi/provisioning-api.yaml`（管理API 2.0.0 の `admin-api.yaml` に置き換えた） | — |

- 段階 0 の進め方 S4 で「改版する」に入れていた E-03、O-01〜O-04、T-02〜T-04、B-02・B-03 は、M2 で廃止に改めた（運用ガイドとコード・CI に移したため）。
- 本書は決定事項と段階の記録として残す。今の作りの細部は、コード・OpenAPI・運用ガイド・改版した D-文書を正とする（M4）。

## 18. 確認事項（2026-10-25 に出し、2026-10-26 にすべて推奨案で合意。§3.2 の決定事項 1〜13）

| # | 事項 | 推奨 | 理由 |
|---|---|---|---|
| C1 | 名前と作り（段階 1・2-1） | module `github.com/oyaguma3/aka-radius`、コマンド `aka-radius` 1 つにサブコマンド `auth`・`acct`・`admin`、別々のコンテナ。環境変数の接頭辞 `RADIUS_` | 7 つのモジュールと Dockerfile の重複をなくす。プロセスを分けたままにして、Accounting の負荷や管理API の不具合が認証に及ばないようにする |
| C2 | vector-gateway（概要 §19 で未決だったもの） | auth に取り込む。取得先ごとに接続と遮断器を持つ | 独立させた理由（auth を変えずに差し込む、vector-api をそのまま使う）は MVP でなくなる。IMSI ごとの取得先を引くには Valkey が要るが、gateway は Valkey を持たない。HTTP の 1 往復と 1 つのプロセスが減り、遮断器を取得先ごとに分けられる（本PoC は 1 つの遮断器で、外部の取得先の障害が他の取得先の認証も止めた） |
| C3 | 取得先の登録簿とネットワーク名 | 登録簿はファイルで `SIGHUP` で読み直し、管理API は読み出しだけ。使用中の取得先を消す読み直しは受け付けない。ネットワーク名は全体で 1 つ（`RADIUS_EAP_AKA_PRIME_NETWORK_NAME`、既定 `WLAN`）。EAP-AKA と EAP-AKA' の切り替え（NAK）は扱わない（方式は Identity の先頭の文字で決める。本PoC と同じ） | 取得先は鍵（クライアント証明書の鍵）を伴う設定で、変えるのはまれ。aka-vecgen の AV クライアントと同じく管理面から変えられないようにする。ネットワーク名は接続網（WLAN）で決まり、取得先によらない |
| C4 | 判定の順 | 状態・刻印・認可ポリシーを、ベクターを取る前（最初の要求）に確かめる。Accept の前に状態だけもう一度確かめる（§8.1） | 拒否する IMSI で取得先を呼ばず、取得先の SQN を進めない。未登録の IMSI を総当たりされても取得先に負荷がかからない |
| C5 | ルールに一致しないとき | 本PoC の `default`（allow / deny）をなくし、拒否する | ルールごとにテナントが必須なので、`allow` の既定はテナントの判定を飛ばしてしまう |
| C6 | RADIUS クライアントの管理 | コマンドで行い、管理API は読み出しだけ（共有シークレットは返さない） | RADIUS クライアントはエッジだけで、足すのはエッジを足すとき（WireGuard のピアの設定で SSH が要る）。共有シークレットを管理面に通さずに済む |
| C7 | 重複応答のキャッシュの置き場所 | auth と acct のプロセスのメモリー。30 秒（§9） | プロセスは 1 つずつで、Valkey に置くと 1 回の要求あたりの往復が増える。再起動で消えても害は小さい |
| C8 | Identity の取り方 | RADIUS の User-Name ではなく、EAP の Identity（EAP-Response/Identity と AT_IDENTITY）から IMSI を取る | 本PoC は User-Name を使い、永続 ID を求めた後の応答でも AT_IDENTITY を見ないので、外側の名前を変えない端末で失敗しうる。EAP-AKA の正本は EAP の中の Identity |
| C9 | 再同期の回数の上限（契約の決定事項 9） | 1 回 | SQN_MS に置き換えた後のベクターは受け入れられるはずで、2 回目の同期の失敗は設定の誤り（取得先の食い違いなど）を示す。何度も取り直すと取得先の SQN を無駄に進める |
| C10 | ログの経路（概要 §19 で未決だったもの） | Docker の `fluentd` のログドライバーと Fluent Bit を残し、アプリごとのファイルを日ごとに圧縮して 2 週間持つ。データ面の aka-vecgen も同じ Fluent Bit に送る。監査ログは Stream と JSONL（Fluent Bit を通さない） | 本PoC で動いている経路で、ファイルに書くので監視用の PC が rsync で取りに行きやすい。監査ログは経路の障害（`fluentd-async` のバッファーあふれ）で落ちないよう、アプリが直接書く |
| C11 | 利用の集計の作り | 累計をセッションに持ち、増分の計算と足し込みを 1 つの Lua で行う。テナントのないパケットはテナント `0` として集計する。キーは日・テナント・IMSI ごと（§10.2） | 再送や重複した Interim で数え直さない。Gigawords を扱い、4 GiB で折り返さない。取りこぼしを集計の上で見えるようにする |
| C12 | セッションの索引 | IMSI とテナントの索引を Sorted Set（スコアは期限）にし、読むときと 1 時間ごとに期限切れを消す | 本PoC の索引は TTL も掃除もなく、Stop が届かなかった分が残り続けた（掃除は Admin-TUI が読むときだけだった） |
| C13 | healthcheck | 各コンテナのループバックに healthcheck の口（Valkey に届くか）を置く | UDP と mTLS のため、本PoC は `pgrep` でしか確かめられなかった |
