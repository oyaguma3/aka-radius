# D-09 Auth Server詳細設計書 (r28)

## ■セクション1: 概要

### 1.1 目的

本書は、aka-radius の認証サーバー（サブコマンド `auth`。以下「auth」）の実装レベルの設計を定義する。

- 正はコード（`internal/auth/` と、auth が使う共有のパッケージ）である。本書はコードの写しを持たず、何をどうしているか・なぜそうしたかを表と短い説明で書く。型や関数の細部はコードを見る。
- MVP で決めたこと（決定事項と段階の記録）は設計概要（`docs/design-overview.md`）にある。運用の手順は運用ガイド（`docs/operation-guide.md`）にある。
- auth は、本PoC（eapaka-radius-server-poc）の auth-server に、vector-gateway（認証ベクターの取得）を取り込んだものである（設計概要の決定事項 2）。

### 1.2 スコープ

| 範囲 | 内容 | 節 |
|------|------|----|
| 設定と起動 | 環境変数、起動の順、`SIGHUP` の読み直し（取得先の登録簿、仮名の鍵のファイル、CUI の鍵のファイル）、停止、healthcheck | §3 |
| UDP の受け口 | 共有シークレットの解決、重複応答のキャッシュ、要求の期限、同時処理の上限、パニックの回復（auth と acct に共通の `internal/radiussrv`） | §4 |
| RADIUS 処理 | Message-Authenticator の検証、属性の取り出し、応答の組み立て、Proxy-State、Status-Server | §5 |
| EAP-AKA / EAP-AKA' | Identity の取り方、ID の要求（AKA-Identity）、状態機械、鍵の導出、Challenge の検証、再同期 | §6 |
| 仮名と高速再認証 | 仮名の発行と読み取り（鍵のファイルと世代、期限）、再認証 ID の発行、高速再認証の文脈・流れ・応答の検証、フル認証へ落とす条件 | §6.12・§6.13 |
| 認証ベクターの取得 | 取得先の登録簿、取得先ごとの mTLS の接続と遮断器、契約に合わせた要求と応答の確かめ | §7 |
| 認可 | ベクターを取る前の判定（加入者の有無・状態・テナントの刻印・ルール）、Access-Accept の属性 | §8 |
| Chargeable-User-Identity | Access-Request の Chargeable-User-Identity の有無と Operator-Name の読み取り、Access-Accept に返す条件と値（加入者ごとの回転・固定）、CUI の鍵のファイル | §8.8 |
| セッションと利用の集計 | EAP の会話の状態、セッションと索引の作成、利用の集計の `auth_ok`（フル認証）と `reauth_ok`（高速再認証） | §9 |

### 1.3 関連ドキュメント

| 文書 | 参照内容 |
|------|---------|
| 設計概要（`docs/design-overview.md`） | 決定事項、データの一覧（§6）、取得先（§7）、認可（§8）、仮名（§8.5）、高速再認証（§8.6）、Chargeable-User-Identity（§8.7）、重複応答のキャッシュ（§9） |
| 運用ガイド（`docs/operation-guide.md`） | 取得先とつなぐ手順、RADIUS クライアント、証明書、仮名の鍵のファイルの作り方と入れ替え、障害時の確かめ |
| 認証ベクターAPI の契約（aka-mvpset の `docs/av-api-contract.md`） | 取得先との要求と応答、結果の分類（§9.3）、aka-radius の改修 R1〜R7（§16.2） |
| D-01 aka-radius 設計仕様書 | システムの構成、コンテナ、パッケージ |
| D-02 Valkey データ設計仕様書 | キーと項目 |
| D-04 ログ仕様設計書 | `event_id` の一覧、ログの形、IMSI のマスク |
| D-06 エラーハンドリング詳細設計書 | 誤りの分類、タイムアウト、遮断器 |
| D-08 インフラ設定・運用設計書 | compose、環境変数、ネットワーク |
| D-10 Acct Server詳細設計書 | セッションの更新と削除、Accounting の利用の集計 |
| D-13 管理API 詳細設計書 | 加入者の登録（状態・取得先・ルール）、`/sources`・`/status` |
| E-02 コーディング規約（簡易版） | 書き方 |
| T-01 テスト戦略書 | 試験の層と CI |

### 1.4 対象外

| 機能 | RFC | 扱い |
|------|-----|------|
| 公開鍵で暗号化された永続 ID（IMSI Privacy Protection） | — | 対応しない。Identity の先頭が NUL なら見分けて拒否する（`EAP_IDENTITY_ENCRYPTED`。§6.3） |
| 保護された成功の通知（AT_RESULT_IND） | RFC 4187 | 送らない。端末が付けてきても使わない |
| EAP-Key-Name | — | Access-Accept に付けない |
| 方式をまたぐ高速再認証 | — | EAP-AKA のフル認証の文脈は EAP-AKA の再認証 ID でだけ、EAP-AKA' は EAP-AKA' でだけ使う。方式が違えばフル認証にする（§6.13） |
| テナント・加入者ごとの仮名と高速再認証の切り替え | — | 何を渡すかはノード全体の設定 1 つ（`RADIUS_IDENTITY_ISSUE`。§3.1） |
| EAP-Notification | RFC 4187 | 使わない |
| RadSec | RFC 6614 | エッジ（radsecproxy）が受け、auth には RADIUS/UDP で届く |
| ローミングの連合に参加するための受け口と属性（連合の PKI で受ける RadSec、連合の Vendor-Specific、3GPP の realm の DNS） | — | 扱わない。Chargeable-User-Identity と Operator-Name は扱う（§8.8）が、作るのは aka-radius の中で閉じるものだけである（設計概要 §8.7） |
| Chargeable-User-Identity による認可、テナントごとの既定、期間の途中での値の切り替え | RFC 4372 | しない。CUI は返すだけで、判定（§8）には使わない。回転か固定かは加入者ごとの設定だけで決まり、値が変わるのは次の認証からである（§8.8） |
| AT_KDF の交渉 | RFC 5448 | KDF=1 だけ |
| EAP-SIM | RFC 4186 | Identity の先頭が `1`・`3`・`5` なら拒否する |
| EAP-AKA と EAP-AKA' の切り替え（EAP-Nak） | RFC 3748 | 方式は Identity の先頭の文字で決める（設計概要の決定事項 3）。EAP-Nak は扱わない |
| CoA / Disconnect、IPv6 の RADIUS クライアント | — | 扱わない（設計概要 §2） |

### 1.5 準拠規格

| 規格 | 対応範囲 |
|------|---------|
| RFC 2865 | Access-Request / Accept / Reject / Challenge、Proxy-State、Class、Session-Timeout、Vendor-Specific |
| RFC 2868 | Tunnel-Type・Tunnel-Medium-Type・Tunnel-Private-Group-Id（VLAN） |
| RFC 3579 | EAP-Message、Message-Authenticator（Access-Request に必須）、State |
| RFC 3748 | EAP の枠組み、EAP-Response/Identity、EAP-Success・EAP-Failure の Identifier（§4.2） |
| RFC 4372 | Chargeable-User-Identity（Access-Request の属性を「CUI を求める印」として読み、Access-Accept に値を返す） |
| RFC 5580 | Operator-Name（Access-Request から読み、回転の CUI の範囲に使う。位置の属性は扱わない） |
| RFC 4187 | EAP-AKA（フル認証、ID の要求（§4.1）、仮名と再認証 ID の受け渡し（AT_ENCR_DATA）、高速再認証（§5）） |
| RFC 5448 | EAP-AKA'（フル認証、KDF=1、高速再認証の鍵の導出（§3.3）。RFC 9048 で改められたが、使う範囲は同じ） |
| 3GPP TS 23.003 | Identity の先頭の文字（永続 ID・仮名・再認証 ID、EAP-AKA と EAP-AKA'） |
| 3GPP TS 33.234 §6.4 | 仮名の作り方の考え方（対応表を持たず、IMSI を鍵で暗号化する。形の違いは §6.12） |
| RFC 5080 §2.2.2 | 重複した要求の見分け方（重複応答のキャッシュのキー） |
| RFC 5997 | Status-Server |
| 3GPP TS 29.503 | 認証ベクターの取得（Nudm_UEAU の GenerateAv。契約が範囲と違いを決める） |

### 1.6 用語

| 用語 | 説明 |
|------|------|
| 取得先 | 認証ベクターを返すサーバー（契約の「取得先」。MVP では aka-vecgen）。加入者ごとに `source_id` で決まる |
| 取得先の登録簿 | 取得先の ID・URL・証明書を並べたファイル（`RADIUS_SOURCES_FILE`。§7.2） |
| 遮断器 | 取得先ごとに持つサーキットブレーカー（gobreaker。§7.7） |
| 刻印 | エッジが付けるテナントの印（Vendor-Specific。既定 Vendor-Id 32473、Vendor-Type 1。値はテナントの ID の 10 進） |
| 信頼の印 | RADIUS クライアント（`client:{ip}`）の `trust_stamp`。`1` のクライアントの刻印だけを使う |
| トレースID | EAP の会話ごとの UUID。ログの `trace_id`、RADIUS の State、`eap:` のキー、取得先への `X-Trace-ID` で同じ値を使う |
| セッションの UUID | Access-Accept の Class に入れる UUID（`sess:` のキー） |
| RAND・AUTN・XRES・CK・IK | 認証ベクターの要素。EAP-AKA' では CK・IK の代わりに CK'・IK'（取得先が導出したもの）を受ける |
| K_aut・MSK | EAP の鍵（AT_MAC の計算、MS-MPPE-Recv-Key / Send-Key の元） |
| K_encr | EAP の鍵（AT_ENCR_DATA の暗号化。次の仮名と再認証 ID、高速再認証のカウンターと NONCE_S を包む） |
| 永続 ID・仮名・再認証 ID | 端末が名乗る ID の 3 つの種類（RFC 4187 §4.1.1）。永続 ID は IMSI、仮名は IMSI を隠した ID（フル認証に使う）、再認証 ID は高速再認証に使う 1 回限りの ID |
| 鍵のファイル | 仮名の鍵（世代つき）を並べたファイル（`RADIUS_PSEUDONYM_KEYS_FILE`。§6.12）。高速再認証の文脈の鍵を包む鍵も、ここから導く |
| 高速再認証の文脈 | 前のフル認証から残す、再認証のためのデータ（`reauth:{再認証 ID}`。鍵・カウンター・回数など。§6.13） |
| CUI | Chargeable-User-Identity（RFC 4372）。訪問先のネットワークや AP の管理の仕組みが、IMSI を知らずに同じ利用者の利用をまとめるための値。加入者ごとに、期間ごとに変わる値（回転）か、決めた値（固定）を返す（§8.8） |
| 範囲 | 回転の CUI の値を分ける単位。刻印のテナントと Operator-Name（RFC 5580）の組（Operator-Name がなければテナントだけ） |
| CUI の鍵のファイル | 回転の CUI の値を作り、IMSI に戻すための鍵のファイル（`RADIUS_CUI_KEYS_FILE`。仮名の鍵のファイルとは別のファイルで、形は同じ。§8.8） |
| ネットワーク名（anId） | EAP-AKA' の Access Network Identity。取得先への `anId` と AT_KDF_INPUT に同じ値を使う |

### 1.7 本PoC からの主な変更

| 項目 | 本PoC | MVP |
|------|-------|-----|
| ベクターの取得 | 別のコンテナの vector-gateway に HTTP で頼み、その先の vector-api か外部の取得先が鍵を持つ | auth が取得先の登録簿から、加入者ごとの取得先に mTLS で直接要求する。取得先ごとに接続と遮断器を持つ（§7） |
| EAP-AKA' の CK'・IK' | auth-server が CK・IK から導出する | 取得先が導出して返す。auth は MK 以降だけを導出する（§6.8） |
| 認可の位置 | Challenge の検証の後（停止中・未登録でもベクターを取っていた） | ベクターを取る前。Accept の前に状態だけもう一度（§8） |
| テナント | NAS-Identifier の前方一致 | エッジの刻印（§8.4） |
| ルールに一致しないとき | 認可ポリシーの `default`（allow / deny） | 拒否する |
| IMSI の取り方 | RADIUS の User-Name | EAP の Identity（EAP-Response/Identity と AT_IDENTITY。§6.3） |
| 再同期の上限 | 32 回 | 1 回（§6.9） |
| 再送 | 新しい要求として処理する | 重複応答のキャッシュで前の応答を送り直す（§4.4） |
| 要求の期限・同時処理の上限 | なし | 既定 4 秒・256（§4.4） |
| healthcheck | `pgrep` | ループバックの HTTP の口（§3.6） |
| ログの IMSI | 既定でマスクする | 既定でマスクしない（設計概要 §3.1 の 7） |
| 仮名・再認証 ID | 受けたら永続 ID を求めてフル認証にする | 仮名を発行して読み、高速再認証を行う（設定で選ぶ。既定は渡さない。§6.12・§6.13） |
| EAP-Success・EAP-Failure の Identifier | 直前の EAP-Response の Identifier に 1 を足した値 | 直前の EAP-Response と同じ値（RFC 3748 §4.2。§5.6） |
| Chargeable-User-Identity | 扱わない | Access-Accept に返す（設定で選ぶ。既定は、Access-Request で求められたときだけ。§8.8） |

---

## ■セクション2: パッケージ構成

### 2.1 パッケージ

コマンドは 1 つ（`cmd/aka-radius`）で、サブコマンド `auth` が `internal/auth.Main` を呼ぶ。

| パッケージ | 責務 |
|-----------|------|
| `internal/auth` | 入口（`Main`）。設定の読み込み、登録簿・仮名の鍵のファイル・CUI の鍵のファイル・Valkey の準備、healthcheck、`SIGHUP`、遮断器の状態の報告、部品の組み立て、停止 |
| `internal/auth/config` | 環境変数（§3.1。端末に渡す次の ID の種類 `IdentityIssue` と、CUI を返す条件 `CUIPolicy` を含む）と定数（EAP の会話の TTL、再同期の上限、停止の待ち時間、Valkey のタイムアウト） |
| `internal/auth/server` | RADIUS のハンドラー。トレースID の決定、Message-Authenticator の検証、属性の取り出し、エンジンの結果から応答を作る、Status-Server（§5） |
| `internal/auth/radius` | RADIUS の属性の読み書き（Chargeable-User-Identity の有無と Operator-Name の読み取りを含む）と、Access-Accept / Challenge / Reject の組み立て |
| `internal/auth/eap` | EAP のパケット、Identity の解析（永続 ID・仮名・再認証 ID の見分け）、ID を求める AKA-Identity の組み立て、状態機械の遷移表、誤りの定義（§6） |
| `internal/auth/eap/aka`、`internal/auth/eap/akaprime` | EAP-AKA / EAP-AKA' の鍵の導出、Challenge の組み立て（AT_MAC の前に足す属性を受ける）と検証（go-eapaka の薄い包み） |
| `internal/auth/engine` | 認証エンジン。Identity の処理と ID の要求、仮名の発行と読み取り、ベクターを取る前の判定、ベクターの取得、Challenge の検証、再同期、高速再認証（`reauth.go`）、受理（Chargeable-User-Identity の決定、セッションの作成、利用の集計、文脈の保存）（§6・§8・§9） |
| `internal/auth/session` | EAP の会話の状態（`eap:{traceId}`）の読み書きと、セッションの UUID の採番 |
| `internal/auth/store` | Valkey のクライアントと、構造体と Hash の変換 |
| `internal/auth/source` | 取得先の登録簿、取得先のクライアント（mTLS・遮断器）、遮断器の状態の報告（§7） |
| `internal/auth/source/sourcetest` | 試験用の偽の取得先 |
| `internal/auth/mocks` | ハンドラーの試験のためのモック（mockgen） |

auth が使う共有のパッケージ:

| パッケージ | auth での使い方 |
|-----------|----------------|
| `internal/radiussrv` | UDP の受け口、共有シークレットの解決、`Guard`（重複応答のキャッシュ・要求の期限・同時処理の上限）、Message-Authenticator、Proxy-State、Status-Server、刻印の読み取り、Operator-Name の形の検査（`CleanOperatorName`）（§4・§5・§8.4・§8.8） |
| `internal/subscriber` | 加入者（`sub:{imsi}`）の読み出し、ルールの評価、取得先ごとの加入者の数（§8）。CUI の設定（`cui_mode`・`cui_value`）も加入者と一緒に読む（§8.8）。加入者を書き換える Lua は、同じ Lua の中で高速再認証の文脈を消す（書くのは admin。§6.13） |
| `internal/pseudonym` | 仮名の鍵のファイルの読み込み（世代つきの `Keyring` と、読み直しで差し替える入れ物 `Holder`）、仮名の発行（`Issue`）と読み取り（`Open`）、高速再認証の文脈の鍵を包む・開ける（`SealSecret`・`OpenSecret`）（§6.12）。acct も同じ鍵のファイルを読む（D-10）。鍵のファイルの形の読み取り、値の符号（鍵の印 ‖ ブロックを 22 文字にする）、IMSI の詰め方は `internal/cui` も使う |
| `internal/reauth` | 高速再認証の文脈（`reauth:{再認証 ID}`・`reauth:imsi:{imsi}`・`reauth:index`）を置く・取り出す・消す・数える、再認証 ID の採番（§6.13）。admin も消す口と数に使う（D-13） |
| `internal/cui` | CUI の鍵のファイルの読み込み（世代つきの `Keyring`、読み直しで差し替える入れ物 `Holder`、`LoadInto`）、回転の値を作る（`Rotating`）、固定の値と期間の形の検査（§8.8）。値を IMSI に戻す側（`Decode`）は、acct・admin・コマンドが使う（D-10、D-13） |
| `internal/sessions` | セッションと、IMSI・テナントの索引の作成（§9.3）。返した CUI と Operator-Name も、あるときだけ書く |
| `internal/usage` | 利用の集計の `auth_ok`・`reauth_ok`（§9.4） |
| `internal/clients` | RADIUS クライアントのキーの名前（`client:`） |
| `internal/health` | ループバックの healthcheck の口（§3.6） |
| `internal/envconf` | 共通の環境変数（Valkey、ログ、healthcheck、刻印） |
| `internal/logging` | IMSI のマスク、ログのレベル、RADIUS ライブラリのログの受け口 |
| `internal/valkey` | Valkey のクライアントの作成 |

### 2.2 依存の向き

```
auth（Main）
  ├─ server ──> eap（Request / Result）、radius、radiussrv
  ├─ engine ──> eap、eap/aka、eap/akaprime、session、source、subscriber、sessions、pseudonym、reauth、cui、radiussrv（刻印の読み取り）
  ├─ source（登録簿・クライアント・状態の報告）
  ├─ session ──> store ──> valkey
  ├─ pseudonym（鍵のファイルの読み込みと Holder）
  ├─ reauth ──> pseudonym（文脈の鍵を包む・開ける）
  ├─ cui（鍵のファイルの読み込みと Holder）──> pseudonym（鍵のファイルの形、値の符号、IMSI の詰め方）
  └─ radiussrv（受け口・Guard・共有シークレット）、health

subscriber ──> reauth（加入者を書き換える Lua に、文脈を消す断片 DropScript を足す）
```

- ハンドラー（`server`）はエンジンをインターフェース `eap.EAPProcessor` で受ける。エンジンは取得先を `source.Fetcher`、加入者・刻印の信頼の印・セッション・利用の集計・高速再認証の文脈（`ReauthStore`）をそれぞれ小さなインターフェースで受ける（試験でメモリーの偽物に差し替えるため）。
- 仮名の鍵（`pseudonym.Holder`）と文脈の保存先は、エンジンを作った後に `SetPseudonymKeys`・`SetReauthStore` で渡す。渡さなければ、仮名を読まず・発行せず、再認証 ID を渡さず、受けた再認証 ID はフル認証にする。
- CUI の鍵（`cui.Holder`）も、エンジンを作った後に `SetCUIKeys` で渡す。渡さなければ、回転の CUI を返さない（固定の CUI は返す。§8.8）。
- `internal/pseudonym` は Valkey にも EAP にも依らない（鍵のファイルと暗号だけ）。`internal/reauth` は `internal/pseudonym` と Valkey だけに依る。`internal/cui` も Valkey と EAP に依らず、`internal/pseudonym` だけに依る。
- 共有のパッケージどうしは依存しないのが決まり（E-02）だが、`internal/reauth` → `internal/pseudonym`、`internal/subscriber` → `internal/reauth`、`internal/cui` → `internal/pseudonym` の 3 つは依存している（文脈の鍵を仮名の鍵のファイルから導くため、加入者の書き換えと文脈の削除を 1 つの Lua にするため、CUI の鍵のファイルの形と値の符号を仮名と同じにするため）。

### 2.3 外部パッケージ

| パッケージ | 用途 |
|-----------|------|
| `layeh.com/radius` | RADIUS の受信・解析・応答（`PacketServer`）、RFC 2865 / 2868 / 2869 / 4372 / 5580 と Microsoft の属性 |
| `github.com/oyaguma3/go-eapaka`（v0.3.0） | EAP-AKA / EAP-AKA' のパケット、属性、AT_MAC（追加のデータつきを含む）、鍵の導出（フル認証と高速再認証）、AT_ENCR_DATA の暗号化と復号。仮名と高速再認証の部品は v0.3.0 から |
| `github.com/redis/go-redis/v9` | Valkey |
| `github.com/sony/gobreaker` | 取得先ごとの遮断器 |
| `github.com/google/uuid` | トレースID、セッションの UUID |

版は `go.mod` を正とする。取得先への HTTP は標準の `net/http`、ログは `log/slog`（JSON）。仮名の暗号（AES-256）と、文脈の鍵を包む暗号（HKDF-SHA256、AES-256-GCM）は標準ライブラリ（`crypto/aes`・`crypto/cipher`・`crypto/hkdf`）で、外部の依存は足していない。回転の CUI の暗号（HKDF-SHA256 で導いた鍵の AES-256）も標準ライブラリで、CUI と Operator-Name の属性は `layeh.com/radius` に入っているものを使う（外部の依存は足していない）。

### 2.4 イメージ

- イメージは 1 つ（`aka-radius`）で、auth・acct・admin はサブコマンドを変えて別々のコンテナで動かす（`Dockerfile`）。
- ランタイムは `gcr.io/distroless/static-debian13:nonroot`（UID 65532）。シェルも `pgrep` もないので、healthcheck はコマンド `aka-radius healthcheck` で行う（§3.6）。
- マウントする取得先の登録簿と鍵、仮名の鍵のファイル、CUI の鍵のファイルは UID 65532 で読めるようにする（登録簿と仮名の鍵のファイルは運用ガイドの 3 章・13.2）。

---

## ■セクション3: 設定・初期化

### 3.1 環境変数

| 変数 | 既定 | 内容 |
|------|------|------|
| `RADIUS_VALKEY_HOST`・`RADIUS_VALKEY_PORT` | `valkey`・`6379` | Valkey の宛先 |
| `RADIUS_VALKEY_PASSWORD` | （必須） | Valkey のパスワード |
| `RADIUS_LOG_LEVEL` | `INFO` | ログのレベル（`DEBUG` / `INFO` / `WARN` / `ERROR`） |
| `RADIUS_LOG_MASK_IMSI` | `false` | ログの IMSI をマスクするか（§3.7） |
| `RADIUS_HEALTH_ADDR` | `127.0.0.1:9090` | healthcheck の口（§3.6） |
| `RADIUS_AUTH_LISTEN_ADDR` | `:1812` | RADIUS 認証の待ち受け |
| `RADIUS_FALLBACK_SECRET` | 空 | 予備の共有シークレット。空なら登録していない送信元のパケットを捨てる（§4.2） |
| `RADIUS_SOURCES_FILE` | `/etc/aka-radius/sources/sources.json` | 取得先の登録簿（§7.2） |
| `RADIUS_EAP_AKA_PRIME_NETWORK_NAME` | `WLAN` | EAP-AKA' のネットワーク名（`anId` と AT_KDF_INPUT）。空は誤り |
| `RADIUS_STAMP_VENDOR_ID` | `32473` | 刻印の Vendor-Id（1〜4294967295） |
| `RADIUS_STAMP_VENDOR_TYPE` | `1` | 刻印の Vendor-Type（1〜255） |
| `RADIUS_REQUEST_TIMEOUT` | `4s` | 要求 1 つの処理の期限（500ms〜30s。§4.4） |
| `RADIUS_MAX_INFLIGHT` | `256` | 同時に処理する要求の上限（§4.4） |
| `RADIUS_IDENTITY_ISSUE` | `none` | フル認証の Challenge で端末に渡す次の ID。`none`（渡さない）・`pseudonym`（仮名だけ）・`reauth`（再認証 ID だけ）・`both`。ほかの値は誤り（§6.12・§6.13） |
| `RADIUS_PSEUDONYM_KEYS_FILE` | `/etc/aka-radius/pseudonym/keys` | 仮名の鍵のファイル（§6.12）。compose はこのパスに固定し、ディレクトリ `deployments/pseudonym/` を読み取り専用でマウントする |
| `RADIUS_PSEUDONYM_MAX_AGE` | `0` | 仮名の期限（発行からの時間。0〜87600h）。既定の `0` は期限なしで、鍵で戻せる仮名は発行からの時間によらず受ける（§6.12） |
| `RADIUS_REAUTH_MAX_COUNT` | `32` | 1 回のフル認証の後に続けて行える高速再認証の回数（1〜65535） |
| `RADIUS_REAUTH_MAX_AGE` | `24h` | フル認証から高速再認証を受ける期限（1m〜720h） |
| `RADIUS_CUI` | `requested` | Access-Accept に Chargeable-User-Identity を返す条件。`off`（返さない）・`requested`（Access-Request に付いていたときだけ返す）・`always`（いつも返す）。ほかの値は誤り（§8.8） |
| `RADIUS_CUI_PERIOD` | `24h` | 回転の CUI の値が変わる間隔（2h〜744h で、1 時間の倍数。ほかは誤り）。区切りは日本時間にそろえる（§8.8） |
| `RADIUS_CUI_KEYS_FILE` | `/etc/aka-radius/cui/keys` | CUI の鍵のファイル（§8.8）。compose はこのパスに固定し、ディレクトリ `deployments/cui/` を読み取り専用でマウントする。なくても起動する |

- compose が `.env` からこれらを組み立てて渡す（D-08）。値の形が違えば、ログの `error` に理由を出して終了する。
- `RADIUS_IDENTITY_ISSUE` の既定（`none`）、仮名の期限（`0` = 期限なし）、高速再認証の回数（`32`）と期限（`24h`）は、2026-12-06 に実機での確かめの後に決めた（設計概要 §17.1 の「仮名と高速再認証で決めたこと」の PR13・PR16・PR17。変えたのは仮名の期限だけで、前は `720h`）。`none` を既定にしたのは、前の版から入れ替えて `.env` を変えなければ今までどおり動き、鍵のファイルも要らないようにするため。
- `RADIUS_IDENTITY_ISSUE` はノード全体の設定で、テナントや加入者ごとには変えられない。値と鍵のファイルの組み合わせでの動きは次のとおり。

| `RADIUS_IDENTITY_ISSUE` | 鍵のファイル | 起動 | 仮名 | 再認証 ID |
|------|------|------|------|------|
| `none` | ない | する | 発行しない。受けたら永続 ID を求める | 渡さない。受けたらフル認証にする |
| `none` | ある | する | 発行しない。発行済みの仮名は読む | 同上 |
| `pseudonym` | ある | する | 発行し、読む | 渡さない。受けたらフル認証にする（発行済みの再認証 ID も） |
| `reauth` | ある | する | 発行しない。発行済みの仮名は読む | 渡し、高速再認証を行う |
| `both` | ある | する | 発行し、読む | 渡し、高速再認証を行う |
| `none` 以外 | ない・読めない | しない（`PSEUDONYM_KEYS_LOAD_ERR`） | — | — |

- 再認証 ID だけの設定（`reauth`）でも鍵のファイルが要るのは、高速再認証の文脈の鍵を、鍵のファイルの鍵から導いた鍵で包むためである（§6.13）。
- `RADIUS_CUI` もノード全体の設定である。回転の値を返すか固定の値を返すかは、ノードの設定ではなく、加入者ごとの設定（管理API で決める。D-13）で決まる。`RADIUS_CUI` と CUI の鍵のファイルの組み合わせでの動きは次のとおり（仮名の鍵と違い、鍵のファイルがなくても、置いただけで鍵が 1 行もなくても起動する）。

| `RADIUS_CUI` | CUI の鍵のファイル | 起動 | 回転の加入者 | 固定の加入者 |
|------|------|------|------|------|
| `off` | ある・ない・鍵が 1 行もない | する | 返さない | 返さない |
| `requested`・`always` | ある | する | 返す（`requested` は求められたときだけ） | 返す（同左） |
| `requested`・`always` | ない。あるが、鍵が 1 行もない（空、コメントだけ） | する（`CUI_KEYS_NONE` を WARN で出す） | 返さない（Access-Accept は返す） | 返す（同上） |
| どれでも | 形が違う・読めない | しない（`CUI_KEYS_LOAD_ERR`） | — | — |

- `RADIUS_CUI` の既定（`requested`）と、回転か固定かを加入者ごとに決めることは、2026-12-30 に決めた（設計概要 §17.1 の「Chargeable-User-Identity で決めたこと」）。

### 3.2 起動の順

`internal/auth/run.go` の `Main`:

1. 環境変数を読む（§3.1）。誤りなら終了。
2. JSON のロガーを作る（項目 `app` は `auth`）。起動のログに、ビルドの版・待ち受け・登録簿のパス・ネットワーク名・予備の共有シークレットの有無・刻印の Vendor-Id と Vendor-Type・要求の期限・同時処理の上限・端末に渡す次の ID の設定（`identity_issue`）・鍵のファイルのパス・仮名の期限・高速再認証の回数と期限・CUI を返す条件（`cui`）・回転の CUI の期間（`cui_period`）・CUI の鍵のファイルのパス（`cui_keys_file`）を出す（刻印の値はエッジの設定と突き合わせるため）。予備の共有シークレットがあれば WARN を出す。
3. 取得先の登録簿を読む（§7.2）。読めない・形が違う・証明書と鍵が読めないなら `SOURCES_LOAD_ERR` で終了する。読めたら `SOURCES_LOADED`（取得先ごとの ID・名前・URL・タイムアウト・クライアント証明書の期限。鍵のパスは出さない）。取得先が 1 つもなければ WARN（すべての認証を拒否する）。
4. 仮名の鍵のファイルを読む（§6.12）。読めたら `PSEUDONYM_KEYS_LOADED`（鍵の数と発行に使う鍵の印。鍵の値は出さない）。ファイルがなく、次の ID を渡さない設定（`none`）なら `PSEUDONYM_KEYS_NONE` を出して続ける（仮名を読まずに動く）。次の ID を渡す設定（`none` 以外）でファイルがないときと、ファイルはあるのに読めない（形が違う、鍵が 1 つもない）ときは `PSEUDONYM_KEYS_LOAD_ERR` で終了する。
5. CUI の鍵のファイルを読む（§8.8）。読めたら `CUI_KEYS_LOADED`（鍵の数と値を作るのに使う鍵の印。鍵の値は出さない）。ファイルがないとき、あっても鍵が 1 行もない（空、コメントだけ）ときは、鍵なしとして `CUI_KEYS_NONE` を出して続ける（CUI を返す設定（`requested`・`always`）なら WARN、`off` なら INFO。回転の加入者に CUI を返さないだけで、認証は変わらない）。ファイルの形が違う・読めないときだけ `CUI_KEYS_LOAD_ERR` で終了する。
6. Valkey につなぐ（PING で確かめる）。つながらなければ `VALKEY_CONN_ERR` で終了。
7. healthcheck の口を開く（§3.6）。開けなければ `SYS_LISTEN_ERR` で終了。
8. 部品を組み立てる（取得先の `Service`、エンジン（仮名の鍵の入れ物、高速再認証の文脈の保存先、CUI の鍵の入れ物を渡す）、共有シークレットの解決、`Guard`、ハンドラー、サーバー）。
9. `SIGHUP` の受け手を動かす（§3.4）。
10. 遮断器の状態の報告を動かす（§7.7）。
11. RADIUS の待ち受けを始める。始められない（ポートが使われているなど）なら `SYS_LISTEN_ERR` で終了する。
12. `SIGTERM`・`SIGINT` で停止する（§3.5）。

- 終了したら、compose の `restart: always` が起動し直す。起動の失敗の直し方は運用ガイドの 2 章。

### 3.3 定数

| 定数 | 値 | 内容 |
|------|----|------|
| EAP の会話の TTL | 60 秒 | `eap:{traceId}` の期限。書くたびに延ばす（§6.6） |
| セッションの TTL | 24 時間 | `sess:` の期限（`internal/sessions`。acct が Start・Interim で延ばす） |
| 再同期の上限 | 1 回 | 1 回の EAP の会話で（§6.9） |
| 停止の待ち時間 | 5 秒 | 処理中のパケットを待つ上限（§3.5） |
| Valkey | 接続 3 秒、コマンド 2 秒、プール 10、最小のアイドル 2 | `internal/auth/config`・`internal/auth/store` |

### 3.4 `SIGHUP` の読み直し

- `SIGHUP` で、取得先の登録簿、仮名の鍵のファイル、CUI の鍵のファイルを、この順に読み直す（`docker compose kill -s HUP auth`。同じファイルをほかのコンテナも読むので、変えたものに合わせて送る: 登録簿は `auth admin`、仮名の鍵のファイルは `auth acct`、CUI の鍵のファイルは `auth acct admin`）。どれかの読み直しが失敗しても、ほかは読み直す。
- 登録簿の読み直しの規則は §7.2。成功すれば `SOURCES_RELOADED`、失敗すれば `SOURCES_RELOAD_ERR` で、前の登録簿のまま続ける。
- 鍵のファイルの読み直しは、成功すれば `PSEUDONYM_KEYS_RELOADED`（鍵の数と発行に使う鍵の印）で、鍵の組をまるごと差し替える（処理中の要求は、取り出した時点の鍵の組で終わる）。失敗（形が違う、鍵が 1 つもない、次の ID を渡す設定なのにファイルがない）なら `PSEUDONYM_KEYS_LOAD_ERR` で、前の鍵のまま続ける。次の ID を渡さない設定でファイルがなくなっていたときは `PSEUDONYM_KEYS_NONE`（`keeps_previous` に、前の鍵を持ち続けているかを出す）で、このときも前に読んだ鍵は捨てない。鍵を使えなくするには、ファイルを直して読み直すか、auth を起動し直す。
- 鍵のファイルの中身は、読み直しの前にコマンド `aka-radius pseudonym-key check` で確かめられる（§6.12）。
- CUI の鍵のファイルの読み直しは、成功すれば `CUI_KEYS_RELOADED`（鍵の数と値を作るのに使う鍵の印）で、鍵の組をまるごと差し替える。失敗（形が違う、読めない）なら `CUI_KEYS_LOAD_ERR` で、前の鍵のまま続ける。ファイルがなくなっていたとき、鍵が 1 行もなくなっていたときは `CUI_KEYS_NONE`（`keeps_previous`）で、このときも前に読んだ鍵は捨てない。中身は、読み直しの前にコマンド `aka-radius cui-key check` で確かめられる（§8.8）。
- auth が `SIGHUP` で読み直すのは、この 3 つだけである（RADIUS クライアントと加入者は Valkey をパケットごとに引くので、読み直しは要らない。加入者の CUI の設定も、受理のたびに読む。`RADIUS_IDENTITY_ISSUE`・`RADIUS_CUI`・`RADIUS_CUI_PERIOD` などの環境変数は、起動し直さないと変わらない）。

### 3.5 停止

- `SIGTERM`・`SIGINT` を受けたら、新しいパケットを受けるのをやめ、処理中のパケットが応答を送り終えるのを待ってから待ち受けを閉じる（最大 5 秒。§4.6）。
- 停止の間に届いたパケットは捨てる（エッジが送り直す。重複応答のキャッシュはプロセスとともに消える）。

### 3.6 healthcheck

- `internal/health` が `RADIUS_HEALTH_ADDR`（既定 `127.0.0.1:9090`）で HTTP の `GET /healthz` を待ち受け、Valkey の PING（1 秒まで）の結果を返す（200 `{"status":"ok",…}` か 503）。失敗は `HEALTH_VALKEY_ERR`。
- compose の healthcheck はコマンド `aka-radius healthcheck` で、同じコンテナのループバックの口を叩く（設計概要の決定事項 13）。
- 口はコンテナのループバックだけで、外には出さない。

### 3.7 IMSI のマスク

- `RADIUS_LOG_MASK_IMSI` が `true` のとき、ログの IMSI を先頭 6 桁と末尾 1 桁を残してマスクする（`internal/logging.MaskIMSI`）。Identity の形（種別の 1 文字 + IMSI + realm）は `MaskUserName` で IMSI の部分だけをマスクする。
- 既定は `false`（調査のトレーサビリティを優先する。設計概要 §3.1 の 7、運用ガイドの 9 章）。
- マスクするとき、仮名と再認証 ID（数字だけの 16 文字・15 文字でないもの）は、`MaskUserName` が先頭 7 文字と末尾 1 文字を残してマスクする。発行のログ（`PSEUDONYM_ISSUED` の `next_pseudonym`、`REAUTH_ISSUED` の `next_reauth_id`）も同じようにマスクする（`@` より前の 23 文字なので、先頭 7 文字と末尾 1 文字が残る）。マスクする設定では、ログだけで仮名と IMSI を突き合わせることはできない（運用ガイドの 13.8）。
- 返した CUI の値（`AUTH_SUCCESS`・`REAUTH_SUCCESS` の `cui`）と Operator-Name（`operator_name`）は、`RADIUS_LOG_MASK_IMSI` によらず、そのまま出す（マスクの対象は、IMSI と、端末が名乗る ID（永続 ID・仮名・再認証 ID）だけである）。
- 認証ベクター（RAND・AUTN・XRES・CK・IK）、K_encr、K_aut、MK・K_re、MSK、NONCE_S、仮名の鍵、CUI の鍵、共有シークレットは、設定によらずログに出さない。

---

## ■セクション4: UDP の受け口（`internal/radiussrv`）

### 4.1 構成

auth と acct は同じ受け口を使う。1 つのパケットは次の順に通る。

```
UDP 1812
  └─ layeh.com/radius の PacketServer（共有シークレットの解決: DynamicSecretSource）
       └─ dispatch（goroutine に渡してすぐ戻る。停止の待ちのために数える）
            └─ recoverHandler（パニックの回復）
                 └─ Guard（重複応答のキャッシュ、同時処理の上限、要求の期限）
                      └─ server.Handler（§5）
                           └─ engine（§6〜§9）
```

- `PacketServer` のパケットの認証は使わない（`InsecureSkipVerify`）。Message-Authenticator はハンドラーで確かめ、失敗したら送信元の IP つきのログを出して捨てる（§5.3）。ライブラリに任せると、素のテキストのログだけで捨てられるため。
- ライブラリが出すエラー（パケットの解析の失敗など）は JSON のログ `RADIUS_LIB_ERR` に流す。共有シークレットが決まらずに捨てたときは、アプリが `RADIUS_NO_SECRET` を出すので DEBUG にする。

### 4.2 共有シークレットの解決

送信元の IP で `client:{ip}` の `secret` を引く（RADIUS クライアントはコマンド `aka-radius client` で登録する。設計概要 §12）。

| 状況 | 予備の共有シークレットがない | ある |
|------|---------------------------|------|
| 登録あり | 登録の値 | 登録の値 |
| 登録なし | 捨てる（`RADIUS_NO_SECRET`） | 予備の値 |
| Valkey に届かない | 捨てる（`RADIUS_SECRET_ERR`） | 予備の値（`RADIUS_SECRET_ERR`） |
| 送信元の IP が取れない | 捨てる（`RADIUS_IP_EXTRACT_ERR`） | 予備の値 |

- 予備の共有シークレット（`RADIUS_FALLBACK_SECRET`）は既定で空にする（運用ガイドの 8 章）。予備の値で受けた送信元には `client:` がないので、刻印の信頼の印もない（§8.4）。
- パケットのたびに Valkey を引くので、RADIUS クライアントの変更はすぐに効く。

### 4.3 goroutine への受け渡し（dispatch）

- `PacketServer` は、同じ送信元と Identifier の要求を、ハンドラーが戻るまで黙って捨てる。ハンドラーは応答を送った後もログや後片付けで少し戻らないので、その間に届いた再送が `Guard` に届かず、前の応答を送り直せなかった（段階 2-6 の確認事項 M11。設計概要 §17.1 の K16）。
- そこで一番外のハンドラー（`dispatch`）は、処理を goroutine に渡してすぐにライブラリへ戻る。重複の判定はライブラリに任せず、`Guard` だけで行う。
- 渡した処理は `WaitGroup` で数え、停止のときに待つ（§4.6）。同時に処理する数の上限は `Guard` が持つ。

### 4.4 Guard

`radiussrv.Guard` は、auth と acct のハンドラーの前で次の 3 つを受け持つ（設計概要 §9、段階 2-3 の G7・G8）。

**重複応答のキャッシュ**

| 項目 | 内容 |
|------|------|
| キー | 送信元の IP とポート、Identifier、Request Authenticator（RFC 5080 §2.2.2） |
| 値 | 送った応答のパケット |
| 持つ時間 | 30 秒（エッジの再送の窓 5 秒 × 2 回より長く） |
| 件数の上限 | 50,000（見込みの約 5,000 件の 10 倍）。超えたら古いものから消す |
| キャッシュに当たった | 前の応答をそのまま送り直す（`AUTH_DUPLICATE_REPLAYED`） |
| 処理中の重複 | 捨てる（`AUTH_DUPLICATE_DROPPED`、DEBUG）。最初の要求の応答がキャッシュに入れば、次の再送に返る |
| 応えなかった要求 | 捨てた・パニックした要求は印を残さない（次の再送を新しい要求として処理する） |

- 応答は**キャッシュに入れてから送る**（送ってから入れると、その間に届いた再送を処理中として捨ててしまう。K16 の直し）。
- プロセスを再起動するとキャッシュは消える。その間の再送は新しい要求として処理される（害は、取得先の SQN が 1 つ進むことと、Accept の後の再送が EAP の会話の状態がなくて拒否になること）。
- これで、本PoC で起きていた「Accept の後に最後の要求の再送が届いて Reject になる」「Identity の再送でベクターをもう 1 つ取って SQN を進める」がなくなる。

**同時処理の上限**

- `RADIUS_MAX_INFLIGHT`（既定 256）を超えた要求は、応えずに捨てる（まだ何もしていないので、エッジの再送を待っても害がない）。ログ `RADIUS_OVERLOAD` は 1 秒に 1 回に間引き、その間に捨てた数を `dropped` に出す。

**要求の期限**

- 処理には `RADIUS_REQUEST_TIMEOUT`（既定 4 秒）の期限つきの context を渡す。取得先のタイムアウト（既定 3 秒）より長く、エッジの再送の間隔（5 秒）より短くする（設計概要 §4）。期限を過ぎた Valkey や取得先の呼び出しは誤りで返り、エンジンは拒否で終える。
- 本PoC は期限も上限もなく、取得先が遅いと goroutine が積み上がった。

### 4.5 パニックの回復

- パケットの処理中のパニックは `recoverHandler` が回復し、`SYS_PANIC`（送信元、Code、スタック）を出す。そのパケットには応答しない（NAS が送り直す）。回復しないと 1 つのパケットでプロセスごと落ちる。

### 4.6 停止の順

1. 停止の印を立て、それ以後に届いたパケットを捨てる。
2. 渡した処理が応答を送り終えるのを待つ（停止の待ち時間まで）。
3. `PacketServer` を閉じる（先に閉じると、処理中のパケットが応答を送れないため）。

### 4.7 ログ

| `event_id` | レベル | 内容 |
|-----------|--------|------|
| `RADIUS_NO_SECRET` | WARN | 登録していない送信元のパケットを捨てた（`src_ip`） |
| `RADIUS_SECRET_ERR` | WARN | 共有シークレットを Valkey から引けない |
| `RADIUS_IP_EXTRACT_ERR` | WARN | 送信元の IP が取れない |
| `RADIUS_LIB_ERR` | WARN / DEBUG | RADIUS ライブラリのエラー |
| `AUTH_DUPLICATE_REPLAYED` | INFO | 重複した要求に前の応答を送り直した |
| `AUTH_DUPLICATE_DROPPED` | DEBUG | 処理中の要求の重複を捨てた |
| `RADIUS_OVERLOAD` | WARN | 同時処理の上限を超えて捨てた（`server`、`max_in_flight`、`dropped`） |
| `SYS_PANIC` | ERROR | パニックを回復した |

---

## ■セクション5: RADIUS 処理層（`internal/auth/server`・`internal/auth/radius`）

### 5.1 流れ

1. トレースID を決める（§5.2）。受信のログ `PKT_RECV`（`src_ip`、`code`。Access-Request は `nas_identifier` も。Status-Server は DEBUG）。
2. Code で分ける。Access-Request は 3 へ、Status-Server は §5.7、ほかは `PKT_UNKNOWN_CODE` を出して応えない。
3. Message-Authenticator を確かめる（§5.3）。
4. EAP-Message を取り出す。なければ `PKT_NO_EAP` を出して応えない。
5. 属性を取り出してエンジンに渡す（§5.4）。context は `Guard` の期限つき。
6. エンジンの結果（Accept / Challenge / Reject / Drop）から応答を作って送る（§5.6）。Drop は `PKT_DROP` を出して応えない。送れなければ `PKT_SEND_ERR`。

- エンジンは中の誤りをログに出して Reject に変えるので、ハンドラーは常に結果を受け取る。
- auth は EAP-Request/Identity を送らない。最初の Access-Request には EAP-Response/Identity が入っている前提である（EAP-Start は NAS が受け持つ）。

### 5.2 トレースID

- 2 回目以降の Access-Request（Access-Challenge への応答）は、State の値（最初に採番したトレースID）が UUID の形なら、その文字列をそのままトレースID にする。1 回の認証のログを同じ `trace_id` でたどれるようにするため。
- State がない、UUID の形でない場合は、新しい UUID を採番する。
- 同じ値を、Access-Challenge の State、`eap:{traceId}` のキー、取得先への `X-Trace-ID`（§7.8）に使う。

### 5.3 Message-Authenticator

- Access-Request には Message-Authenticator が必須（RFC 3579）。ない・合わないときは `PKT_MA_INVALID`（`src_ip`）を出して応えない。
- 検証は、属性の値を 16 バイトのゼロにしてパケット全体の HMAC-MD5（鍵は共有シークレット）を計算し、定数時間で比べる。
- 応答（Accept / Challenge / Reject、Status-Server の応答）にも、Request Authenticator を使って計算した Message-Authenticator を付ける。

### 5.4 取り出す属性

| 属性 | 使い方 |
|------|--------|
| EAP-Message | すべてを受け取った順につないで 1 つの EAP パケットにする（RFC 3579） |
| State | 2 回目以降の要求でトレースID（EAP の会話のキー） |
| NAS-Identifier | ルールの評価（§8.5）、ログ、セッション |
| Called-Station-Id | SSID を取り出してルールの評価に使う（§8.5） |
| User-Name | 判定には使わない。EAP の Identity と違えばログに出す（`EAP_IDENTITY_MISMATCH`。§6.3）。仮名・再認証 ID で認証する端末では、AP が EAP の Identity を写すので、User-Name も仮名・再認証 ID になる |
| Vendor-Specific（刻印） | `RADIUS_STAMP_VENDOR_ID`・`RADIUS_STAMP_VENDOR_TYPE` の値をすべて取り出す（信頼の印の確かめはエンジン。§8.4） |
| Chargeable-User-Identity（89） | 付いているかだけを見る（値は読まない）。NAS が CUI を求める印（RFC 4372。値が NUL 1 オクテットか、前に受け取った値）として、返す条件の判定に使う（§8.8） |
| Operator-Name（126） | 印字できる ASCII（0x21〜0x7E。空白なし）の 1〜253 オクテットならその値を、そうでなければないものとして扱う。回転の CUI の範囲と、ログ、セッションに使う（§8.8） |
| Proxy-State | 順を保って応答に写す（§5.5） |
| 送信元の IP | 刻印の信頼の印、セッションの `nas_ip`（エッジのトンネルの IP） |

### 5.5 Proxy-State

- 要求のすべての Proxy-State を順に覚え、Accept / Challenge / Reject と Status-Server の応答に同じ順で付ける（RFC 2865。エッジの radsecproxy が使う）。

### 5.6 応答

| 応答 | 付ける属性 |
|------|-----------|
| Access-Challenge | EAP-Message（AKA-Identity・AKA-Challenge・AKA-Reauthentication のどれか。253 バイトごとに分ける）、State（トレースID）、Proxy-State、Message-Authenticator |
| Access-Accept | EAP-Message（EAP-Success）、MS-MPPE-Recv-Key・MS-MPPE-Send-Key、Class、Tunnel-Type・Tunnel-Medium-Type・Tunnel-Private-Group-Id（ルールに VLAN があるとき）、Session-Timeout（ルールにあるとき）、Chargeable-User-Identity（返す条件に合うとき。§8.8）、Proxy-State、Message-Authenticator（§8.7） |
| Access-Reject | EAP-Message（EAP-Failure）、Proxy-State、Message-Authenticator |

- どの拒否でも EAP-Failure の Access-Reject を返す（応えずに再送を待つことはしない。設計概要 §7.2）。応えないのは、パケットそのものを受け付けないとき（共有シークレット不明、Message-Authenticator の不一致、EAP-Message なし、最初の要求が Identity でない）と、`Guard` が捨てたときだけである。
- Access-Accept の属性は、フル認証でも高速再認証でも同じである（§8.7。高速再認証では MSK が再認証で導出した新しい値になり、Class も新しいセッションの UUID になる）。
- EAP の Identifier は、次のとおりにする。

| 送る EAP | Identifier | 理由 |
|---------|-----------|------|
| EAP-Request（AKA-Identity・AKA-Challenge・AKA-Reauthentication） | 直前に受けた EAP-Response の Identifier に 1 を足した値 | 新しい要求は、前の要求と違う Identifier にする |
| EAP-Success・EAP-Failure | 直前に受けた EAP-Response の Identifier と同じ値 | RFC 3748 §4.2（Success・Failure の Identifier は、応える EAP-Response と一致させる） |

- 本PoC からの作りは EAP-Success・EAP-Failure も 1 を足した値で、実機の端末は受けていたが、RFC に合わせて直した（設計概要 §17.1 の PR1。試験の道具 eapaka_test は、一致しないと不合格にする）。
- EAP のパケットを解析できないときと、EAP の会話の状態がないとき（`EAP_CTX_NOT_FOUND`）の EAP-Failure も、受けた EAP の頭の 2 バイト目から Identifier を読んで同じ値にする。

### 5.7 Status-Server

- Status-Server（RFC 5997）には、Message-Authenticator を確かめて Access-Accept を返す（EAP-Message なし、Proxy-State を写す）。合わなければ `RADIUS_STATUS_AUTH_FAIL`（WARN）を出して応えない。
- エッジから定期的に届くので、受信と応答のログ（`PKT_RECV`・`RADIUS_STATUS_OK`）は DEBUG にする。
- Status-Server も `Guard` を通る（重複応答のキャッシュの対象）。

### 5.8 ログ

| `event_id` | レベル | 内容 |
|-----------|--------|------|
| `PKT_RECV` | INFO / DEBUG | パケットを受けた |
| `PKT_UNKNOWN_CODE` | WARN | 扱わない Code |
| `PKT_MA_INVALID` | WARN | Message-Authenticator がない・合わない |
| `PKT_NO_EAP` | WARN | EAP-Message がない |
| `PKT_DROP` | INFO | エンジンが Drop を返した |
| `PKT_SEND_ERR` | ERROR | 応答を送れない |
| `RADIUS_STATUS_OK`・`RADIUS_STATUS_AUTH_FAIL` | DEBUG・WARN | Status-Server |

---

## ■セクション6: EAP 処理層（`internal/auth/eap`・`internal/auth/engine`）

### 6.1 概要

- エンジン（`engine.EngineImpl.Process`）が 1 つの Access-Request の EAP を処理し、結果（Accept / Reject / Challenge / Drop と、応答の EAP、State、Accept のときの MSK・VLAN・Session-Timeout・セッションの UUID）を返す。
- State がなければ新しい会話（§6.3）、あれば `eap:{traceId}` を読んで続きを処理する（§6.5）。`eap:` がない（期限切れ、知らない State）なら `EAP_CTX_NOT_FOUND` で拒否する。
- EAP-AKA / EAP-AKA' のパケットは go-eapaka で解析・組み立てる。EAP-Response/Identity（Type 1）は go-eapaka で解析できないので、バイト列から読む。
- 1 つの会話は、端末が最初に名乗った ID の種類で 3 つの道に分かれる。どの道でも、受理の処理（§6.13 の「受理の共通化」）は同じである。

| 最初の ID | 道 | ベクター |
|----------|----|---------|
| 永続 ID、読める仮名 | フル認証（判定 → ベクターの取得 → AKA-Challenge） | 取る |
| 読めない仮名、高速再認証をしない再認証 ID | ID の要求（AKA-Identity。§6.4）の後にフル認証 | 取る |
| 再認証 ID（文脈があり、条件を満たす） | 高速再認証（判定 → AKA-Reauthentication。§6.13） | 取らない |

### 6.2 EAP のパケット

| 項目 | 内容 |
|------|------|
| Code | 1 Request、2 Response、3 Success、4 Failure |
| Type | 1 Identity、23 EAP-AKA、50 EAP-AKA' |
| Subtype（AKA） | 1 Challenge、2 Authentication-Reject、4 Synchronization-Failure、5 Identity、13 Reauthentication、14 Client-Error |

- EAP-Success / EAP-Failure は 4 バイト（Code・Identifier・Length）で作る。Identifier は直前に受けた EAP-Response と同じ値（§5.6）。
- 属性の取り出しは型で探す（`eap.GetAttribute`）。値の長さなどの形の検査は go-eapaka の解析に任せる。

### 6.3 Identity の取り方と形

IMSI と方式は、RADIUS の User-Name ではなく EAP の Identity から取る（設計概要の決定事項 8）。

| 最初の要求の EAP | Identity |
|-----------------|----------|
| EAP-Response/Identity（Type 1） | Type-Data（RFC 3748 §5.1） |
| EAP-Response/AKA-Identity（Type 23・50、Subtype 5） | AT_IDENTITY（RFC 4187 §9.2）。なければ拒否 |
| Subtype が Identity でない AKA のパケット | `EAP_NOT_IDENTITY` を出して応えない（Drop） |
| 解析できない | 拒否（`EAP_PARSE_ERR`） |

Identity は `<種別の 1 文字><IMSI など>@<realm>` の形で、先頭の文字で種別を決める。

| 先頭 | 種別 | 方式 | 扱い |
|------|------|------|------|
| `0` | 永続 ID | EAP-AKA | 判定（§8）へ進む |
| `6` | 永続 ID | EAP-AKA' | 同上 |
| `2` | 仮名 | EAP-AKA | 鍵で IMSI に戻せれば（§6.12）、永続 ID と同じく判定（§8）へ進む。戻せなければ永続 ID を求める（§6.4） |
| `7` | 仮名 | EAP-AKA' | 同上 |
| `4` | 再認証 ID | EAP-AKA | 文脈があり条件を満たせば高速再認証（§6.13）。そうでなければ仮名か永続 ID を求める（§6.4） |
| `8` | 再認証 ID | EAP-AKA' | 同上 |
| `1`・`3`・`5` | EAP-SIM | — | 拒否（`EAP_UNSUPPORTED_TYPE`） |
| NUL（0x00） | 公開鍵で暗号化された永続 ID | — | 拒否（`EAP_IDENTITY_ENCRYPTED`。対応していないので見分けるだけ。中身はログに出さず、長さだけを出す） |
| ほか、空、realm がない永続 ID、`@` の前が空 | 不正 | — | 拒否（`EAP_IDENTITY_INVALID`） |

- 先頭の文字の割り当ては 3GPP TS 23.003 による。見分ける順は、空 → 先頭が NUL → `@` の有無 → `@` の前が空 → 先頭の文字、である（`eap.ParseIdentity`）。
- realm のない仮名と再認証 ID（先頭が `2`・`4`・`7`・`8` で `@` がない）は、不正とせずに表の扱いへ進める。再認証 ID は渡されたまま返す決まり（RFC 4187 §4.1.1.7）なので、realm を付けずに渡すほかの EAP サーバーの ID を持ったままの端末は、realm なしで出してくる（実機で確かめた）。文脈がないので仮名か永続 ID を求め（§6.4）、フル認証になる。realm のない永続 ID は今までどおり拒否する。realm のない ID で始まった認証では、渡す次の再認証 ID にも realm を付けない（`ParsedIdentity.WithRealm`。仮名か永続 ID を求めた後は、その応答の ID の realm を使う）。
- 永続 ID の IMSI は、先頭の 1 文字を除いた `@` の前の部分である。形（15 桁の数字）はここでは確かめず、`sub:{imsi}` がなければ未登録として拒否する（加入者は管理API で 15 桁の数字を確かめて登録する）。仮名から戻した IMSI は、戻すときに 15 桁の数字であることを確かめてある。
- User-Name と EAP の Identity が違えば `EAP_IDENTITY_MISMATCH`（INFO）を出し、EAP の側を使う。外側の名前を変えない端末でも通るようにするため（本PoC は User-Name を使い、AT_IDENTITY を見なかった）。
- 鍵の導出に使う Identity（RFC 4187 §7）は、最後に受けた EAP の Identity（端末が送ったままの文字列。realm を含む）である。仮名で始まった認証では仮名、再認証 ID で始まった高速再認証では再認証 ID を、IMSI に置き換えずにそのまま使う。`eap:` の `identity` に残し、再同期と高速再認証の鍵の導出でも使う。
- 方式（EAP-AKA か EAP-AKA'）は、受けた ID の先頭の文字で決める。ID を求めた後（§6.4）は、新しく受けた ID の先頭の文字で決め直す。

### 6.4 ID の要求（AKA-Identity）

受けた ID のままでは認証を進められないとき、EAP-Request/AKA-Identity で端末に別の ID を求める（RFC 4187 §4.1.4・§4.1.5）。本PoC と段階 2 の作りは「仮名・再認証 ID を受けたら、いつも永続 ID を求める」だったが、仮名を読み、高速再認証を行うようにしたので、求めるのは次の場合だけになった。

**求める属性**

| 属性 | 求めるもの | 送る場合 | ログ |
|------|-----------|---------|------|
| AT_FULLAUTH_ID_REQ | 仮名か永続 ID（再認証 ID は返さない） | 再認証 ID で始まったが、高速再認証をしない（§6.13 の「フル認証へ落とす条件」） | `EAP_FULLAUTH_ID_REQUESTED` |
| AT_PERMANENT_ID_REQ | 永続 ID | 仮名を読めない（鍵がない、形が違う。時間の期限を設定したときは、期限切れも。§6.12）。または、AT_FULLAUTH_ID_REQ の応答がまた再認証 ID だった | `EAP_PERMANENT_ID_REQUESTED` |

- AT_ANY_ID_REQ は送らない。
- 1 つの AKA-Identity に入れる属性は 1 つだけ。Identifier は、受けた EAP-Response の Identifier に 1 を足した値。

**受けた ID と次の動き**（`engine.routeIdentity`。最初の要求でも、AKA-Identity の応答でも、同じ関数で振り分ける）

| 受けた ID | 最初の要求 | AT_FULLAUTH_ID_REQ の応答 | AT_PERMANENT_ID_REQ の応答 |
|----------|-----------|--------------------------|---------------------------|
| 永続 ID | 判定（§8）とフル認証 | 同左 | 同左 |
| 仮名（読める） | IMSI に戻して、判定とフル認証 | 同左 | 同左 |
| 仮名（読めない） | AT_PERMANENT_ID_REQ を送る | AT_PERMANENT_ID_REQ を送る | 拒否 |
| 再認証 ID | 高速再認証を試みる（§6.13）。しないなら AT_FULLAUTH_ID_REQ を送る | AT_PERMANENT_ID_REQ を送る | 拒否 |

- ID を求めるのは、1 つの会話で多くても 2 回である（AT_FULLAUTH_ID_REQ → AT_PERMANENT_ID_REQ の順。逆の順には送らない）。
- AT_FULLAUTH_ID_REQ の応答がまた再認証 ID でも、すぐには拒否せずに AT_PERMANENT_ID_REQ を送る（3GPP TS 33.234 §6.4.2 の順。同じ ID を返す端末の作りがあるため。設計概要 §17.1）。
- AKA-Identity の応答で再認証 ID を受けても、高速再認証は始めない（高速再認証は、最初の要求の再認証 ID だけで始める）。

**手順**（`engine.requestIdentity`）

1. `eap:` を作る（最初の要求のとき）か書き足す（2 回目の要求のとき）。`stage` は `WAITING_IDENTITY`、`eap_type` は受けた ID の方式、求めた種類の印（`fullauth_id_requested` か `permanent_id_requested`）を立てる。あわせて、求める直前に端末が出していた Identity を `asked_identity` に、それが期限を過ぎた仮名で鍵で戻せたときの IMSI を `asked_imsi` に書く（そうでなければ空。端末が求めに応じなかったときのログに出すだけで、判定には使わない）。
2. EAP-Request/AKA-Identity を Access-Challenge で送る（State はトレースID）。
3. 端末の EAP-Response/AKA-Identity の AT_IDENTITY を読み（`EAP_IDENTITY_RECEIVED`。`identity_type` に `permanent`・`pseudonym`・`reauth`）、上の表で振り分ける。

**拒否の条件**（どれも EAP-Failure の Access-Reject を返す。`eap:` は、断りのないかぎり消す）

| 条件 | ログ |
|------|------|
| AKA-Identity の応答に AT_IDENTITY がない | `EAP_IDENTITY_INVALID` |
| 応答の ID が不正・EAP-SIM・公開鍵で暗号化された永続 ID | `EAP_IDENTITY_INVALID`・`EAP_UNSUPPORTED_TYPE`・`EAP_IDENTITY_ENCRYPTED`（§6.3） |
| 永続 ID を求めたのに、読めない仮名か再認証 ID が返った | `EAP_IDENTITY_INVALID`（`identity_type` に返った種類） |
| `WAITING_IDENTITY` でないときに AKA-Identity の応答が届いた | `EAP_UNEXPECTED_IDENTITY`（`eap:` は消さない。§6.5） |
| 端末が Client-Error で答えた（永続 ID の要求に応じない端末。RFC 4187 §4.1.6） | `EAP_CLIENT_ERROR`（`requested` が `permanent_id` か `fullauth_id`） |

- 永続 ID の要求に応じない端末は、仮名を読めなくなると認証できなくなる。仮名の対応表を持たず鍵で読む作り（§6.12）にしたのは、Valkey を戻したときにこの締め出しを起こさないためである。
- 実機 2 種での確かめ（2026-12-06。hostapd 2.12 を相手にした端末の素の動き）: 既定の設定の端末は、AT_FULLAUTH_ID_REQ には仮名、AT_PERMANENT_ID_REQ には永続 ID で答えた。端末の OS によっては、仮の ID を使えるときは実際の ID をサーバーに返さない設定があり（確かめた OS の既定はオフ）、オンにした端末は、仮名を読めないと AT_PERMANENT_ID_REQ に AKA-Client-Error（AT_CLIENT_ERROR_CODE 0）を返した。その端末は同じ仮名を出し続け（Wi-Fi のネットワークの設定を削除して登録し直しても変わらない）、その設定をオフに戻すと永続 ID を返した。サーバーの側では救えないので、ログで見つけられるようにしてある（下の「Client-Error のログ」。運用ガイド 13.7）。

**Client-Error のログ**（`engine.logClientError`。設計概要 §17.1 の PR15）

端末の AKA-Client-Error は、どの状態でも拒否して `eap:` を消す（§6.5）。ログ `EAP_CLIENT_ERROR`（WARN）に、次の項目を出す。

| 項目 | 内容 |
|------|------|
| `requested` | その前に端末へ何を求めていたか。`stage` が `WAITING_IDENTITY` で `permanent_id_requested` が立っていれば `permanent_id`、立っていなければ `fullauth_id`。`REAUTH_SENT` なら `reauthentication`。ほか（フル認証の Challenge の後）は `challenge` |
| `imsi` | `eap:` の `imsi`。空なら `asked_imsi`（ID を求めている段階。期限を過ぎた仮名から戻せたときだけ入っている）。それもなければ空 |
| `nas_identifier` | 要求の NAS-Identifier |
| `error_code` | AT_CLIENT_ERROR_CODE の値（属性があるときだけ） |
| `identity` | `asked_identity`（ID を求めたときだけ。`RADIUS_LOG_MASK_IMSI` が有効なら伏せる） |

- `requested` が `permanent_id` なら、永続 ID を返さない設定の端末が、読めない仮名のまま求めを断った、と読める。
- 方式は、応答の ID の先頭の文字で決め直す（§6.3）。

### 6.5 状態機械

`eap:{traceId}` の `stage` に状態を持つ（本PoC の状態機械を引き継いだ。もとは D-03 にあった）。

**状態**

| 状態 | 意味 | `stage` に書くか |
|------|------|-----------------|
| `NEW` | 会話の始まり（`eap:` を作る前） | 書かない |
| `WAITING_IDENTITY` | AKA-Identity（AT_FULLAUTH_ID_REQ か AT_PERMANENT_ID_REQ）を送り、ID を待っている。1 回目か 2 回目かは、`eap:` の `fullauth_id_requested`・`permanent_id_requested` で分かる（§6.4） | 書く |
| `IDENTITY_RECEIVED` | 永続 ID か読める仮名を受け、判定を通った。ベクターを取る前 | 書く |
| `WAITING_VECTOR` | 取得先に要求している | 書かない（1 つの要求の処理の中で終わる） |
| `CHALLENGE_SENT` | AKA-Challenge を送り、端末の応答を待っている | 書く |
| `RESYNC_SENT` | 再同期のベクターを要求している | 書かない（同上） |
| `REAUTH_SENT` | AKA-Reauthentication を送り、端末の応答を待っている（高速再認証。§6.13） | 書く |
| `SUCCESS`・`FAILURE` | 終わり | 書かない（`eap:` を消す） |

- 書かない状態は、遷移表（`eap.ValidateTransition`）の検査のためだけにある。状態の名前の一覧（`validStates`。`eap.IsValidState`）には、`REAUTH_SENT` を含めて上の状態をすべて入れてある。
- 遷移表（`internal/auth/eap/statemachine.go`）はフル認証の道だけを持ち、エンジンが遷移表で確かめるのは「判定を通った → ベクターを要求する」の 1 か所である。ID の要求の 2 回目と `REAUTH_SENT` の遷移は、エンジンが `stage` と受けた Subtype を直接比べて確かめる（下の「State ありの要求の振り分け」）。
- どの状態でも、`eap:` の TTL（60 秒）を過ぎれば会話は消え、次の要求は `EAP_CTX_NOT_FOUND` で拒否になる。

**遷移**

```
（State なし）
  ├─ 永続 ID（0・6）、読める仮名（2・7）
  │     ─> 判定（§8）─┬─ 通る ─> IDENTITY_RECEIVED ─> ベクター取得 ─┬─ 成功 ─> CHALLENGE_SENT
  │                   │                                            └─ 失敗 ─> FAILURE
  │                   └─ 当たる ─> FAILURE
  ├─ 読めない仮名（2・7）─> WAITING_IDENTITY（AT_PERMANENT_ID_REQ）
  ├─ 再認証 ID（4・8）
  │     ├─ 文脈があり、条件を満たす ─> 判定（§8）─┬─ 通り、テナントとルールが同じ ─> REAUTH_SENT
  │     │                                        ├─ 通るが、テナントかルールが違う ─> WAITING_IDENTITY（AT_FULLAUTH_ID_REQ）
  │     │                                        └─ 当たる ─> FAILURE
  │     └─ 文脈がない・条件を満たさない ─> WAITING_IDENTITY（AT_FULLAUTH_ID_REQ）
  └─ EAP-SIM・公開鍵で暗号化された永続 ID・不正 ─> FAILURE

WAITING_IDENTITY（AT_FULLAUTH_ID_REQ の後。ID の要求の 1 回目）
  ├─ 永続 ID、読める仮名 ─> 判定（§8）へ（上と同じ）
  ├─ 読めない仮名、再認証 ID ─> WAITING_IDENTITY（AT_PERMANENT_ID_REQ。ID の要求の 2 回目）
  └─ AT_IDENTITY なし・不正 ─> FAILURE

WAITING_IDENTITY（AT_PERMANENT_ID_REQ の後）
  ├─ 永続 ID、読める仮名 ─> 判定（§8）へ（上と同じ）
  └─ 読めない仮名、再認証 ID、AT_IDENTITY なし・不正 ─> FAILURE

CHALLENGE_SENT
  ├─ AKA-Challenge ─┬─ AT_MAC・AT_RES が正しく、状態がまだ active ─> SUCCESS（Access-Accept）
  │                 └─ それ以外 ─> FAILURE
  ├─ Synchronization-Failure ─┬─ 再同期がまだ 0 回 ─ 取り直し ─┬─ 成功 ─> CHALLENGE_SENT（新しい Challenge）
  │                           │                              └─ 失敗 ─> FAILURE
  │                           └─ 1 回済み ─> FAILURE（AUTH_RESYNC_LIMIT）
  ├─ Authentication-Reject ─> FAILURE
  └─ Client-Error ─> FAILURE

REAUTH_SENT
  ├─ AKA-Reauthentication ─┬─ AT_MAC とカウンターが正しく、状態がまだ active ─> SUCCESS（Access-Accept）
  │                        ├─ AT_MAC とカウンターは正しいが AT_COUNTER_TOO_SMALL つき
  │                        │     ─> ベクター取得 ─┬─ 成功 ─> CHALLENGE_SENT（同じ会話でフル認証）
  │                        │                     └─ 失敗 ─> FAILURE
  │                        └─ それ以外 ─> FAILURE（REAUTH_FAILED）
  ├─ Authentication-Reject ─> FAILURE
  └─ Client-Error ─> FAILURE
```

**State ありの要求の振り分け**

| 受けた Subtype | 期待する状態 | 処理 | 状態が違うとき |
|---------------|-------------|------|---------------|
| Challenge | `CHALLENGE_SENT` | §6.7・§6.8 の検証 | 拒否（`EAP_STATE_ERR`） |
| Synchronization-Failure | `CHALLENGE_SENT` | §6.9 の再同期 | 拒否（`EAP_STATE_ERR`） |
| Identity | `WAITING_IDENTITY` | §6.4 の振り分け | 拒否（`EAP_UNEXPECTED_IDENTITY`） |
| Reauthentication | `REAUTH_SENT` | §6.13 の応答の検証 | 拒否（`EAP_STATE_ERR`） |
| Authentication-Reject | どれでも | 拒否し `eap:` を消す（`EAP_AUTH_REJECT`） | — |
| Client-Error | どれでも | 拒否し `eap:` を消す（`EAP_CLIENT_ERROR`。その前に何を求めていたかを `requested` に出す。§6.4） | — |
| ほか | — | 拒否（`EAP_UNKNOWN_SUBTYPE`） | — |
| 解析できない | — | 拒否（`EAP_PARSE_ERR`） | — |

- 遷移表の内部の検査に失敗したときも `EAP_STATE_ERR`（ERROR）で拒否する。
- 状態が違うときの拒否では `eap:` を消さない（TTL に任せる）。`REAUTH_SENT` で AKA-Challenge や Synchronization-Failure の応答が届いたとき、`CHALLENGE_SENT` で AKA-Reauthentication の応答が届いたときも、この拒否になる。

### 6.6 EAP の会話の状態（`eap:{traceId}`）

| 項目 | 内容 | 書く時 |
|------|------|--------|
| `stage` | 状態（§6.5） | 毎回 |
| `eap_type` | 23（EAP-AKA）か 50（EAP-AKA'） | 作るとき |
| `fullauth_id_requested`、`permanent_id_requested` | AT_FULLAUTH_ID_REQ・AT_PERMANENT_ID_REQ で ID を求めたか（§6.4） | ID を求めたとき |
| `asked_identity`、`asked_imsi` | ID を求める直前に端末が出していた Identity（送ったまま）と、それが期限を過ぎた仮名だったときに鍵で戻せた IMSI（そうでなければ空）。`EAP_CLIENT_ERROR` のログに出すだけで、判定と認証には使わない（§6.4） | ID を求めたとき |
| `imsi`、`identity` | IMSI（仮名は戻した値、高速再認証は文脈の値）と、鍵の導出に使う Identity（端末が送ったまま。§6.3） | 判定を通ったとき |
| `source_id` | 取得先の ID（再同期で同じ取得先に要求する） | 判定を通ったとき、ベクターを取ったとき |
| `tenant_id`、`rule_index` | 刻印のテナントと、採ったルールの番号 | 判定を通ったとき |
| `vlan_id`、`session_timeout` | 採ったルールの値（0 なら Accept に付けない） | 判定を通ったとき |
| `cui_requested`、`operator_name` | 最初の Access-Request（この会話を作った要求）に Chargeable-User-Identity が付いていたかと、その Operator-Name（なければ空）。受理のときに、最後の Access-Request に付いていない場合に使う（§8.8） | 作るとき |
| `rand`、`autn`、`xres`、`k_aut`、`msk` | ベクターと導出した鍵（16 進）。高速再認証の会話では、`k_aut` に文脈の K_aut を入れ、`rand`・`autn`・`xres`・`msk` は使わない（MSK は応答を確かめた後に導出する） | ベクターを取ったとき（高速再認証は要求を送るとき） |
| `resync_count` | 再同期の回数 | 再同期のとき |
| `next_reauth_id` | この会話で端末に渡した次の再認証 ID（`@` より前）。渡していなければ空。受理のときに、この ID で文脈を置く（§6.13） | Challenge・AKA-Reauthentication を送るとき |
| `k_encr`、`reauth_key` | 文脈に置く鍵（16 進）。`reauth_key` は EAP-AKA では MK、EAP-AKA' では K_re。フル認証の会話では、再認証 ID を渡したときだけ入れる（渡していなければ空） | 同上 |
| `counter`、`nonce_s` | 進行中の高速再認証で送った AT_COUNTER と AT_NONCE_S（応答の検証と MSK の導出に使う） | AKA-Reauthentication を送るとき |
| `reauth_count`、`full_auth_at` | 文脈から引き継いだ、フル認証の後に済んだ高速再認証の回数と、フル認証の時刻（Unix 秒）。次の文脈に引き継ぐ | 同上 |

- 作るときと書き足すたびに TTL を 60 秒に延ばす。Accept・拒否で消す（一部の拒否では消さずに TTL に任せる）。
- K_encr・K_aut・MK・K_re・MSK・XRES を Valkey に置くので、Valkey はホストの外に出さない（D-08）。`eap:` の中の鍵は包まない（60 秒で消える）。期限の長い高速再認証の文脈（`reauth:`）の鍵は包んで持つ（§6.13）。
- 項目の一覧と型は D-02、構造体は `internal/auth/session/context.go`。

### 6.7 EAP-AKA

| 手順 | 内容 |
|------|------|
| 鍵の導出 | MK = SHA1(Identity ‖ IK ‖ CK)（20 バイト）から FIPS 186-2 の PRF で K_encr（16 バイト）・K_aut（16 バイト）・MSK（64 バイト）・EMSK（RFC 4187 §7。go-eapaka）。高速再認証のために残す鍵は MK・K_encr・K_aut（§6.13） |
| Challenge | AT_RAND、AT_AUTN、（次の ID を渡すとき）AT_IV・AT_ENCR_DATA、AT_MAC（K_aut で HMAC-SHA1-128） |
| 応答の検証 | AT_MAC → AT_RES の長さ → AT_RES の値（定数時間で比べる） |

**次の ID の受け渡し（AT_IV・AT_ENCR_DATA）**: `RADIUS_IDENTITY_ISSUE` が `none` でなければ、フル認証の Challenge と再同期の後の Challenge に、次の仮名（AT_NEXT_PSEUDONYM）と次の再認証 ID（AT_NEXT_REAUTH_ID）を載せる（`engine.nextIdentities`。EAP-AKA' も同じ）。

| 項目 | 内容 |
|------|------|
| 載せるもの | 設定に従い、AT_NEXT_PSEUDONYM（§6.12）と AT_NEXT_REAUTH_ID（§6.13）の片方か両方。どちらも作れなかったときは、AT_IV・AT_ENCR_DATA ごと付けない |
| 暗号化 | AT_ENCR_DATA の中身を K_encr で暗号化する（AES-128 の CBC。RFC 4187 §10.12。go-eapaka）。平文では送らない |
| AT_IV | 16 バイトの乱数。Challenge のたびに新しく作る（再同期の後の Challenge でも作り直す） |
| 置く場所 | AT_MAC の前（AT_MAC は AT_IV・AT_ENCR_DATA を含むパケット全体にかかる） |
| realm | 仮名には付けない（端末が付ける）。再認証 ID には、端末が名乗った ID の realm を付ける（端末は受けた値をそのまま使う。RFC 4187 §4.1.1.7・§5.3） |
| 作れないとき | 仮名は `PSEUDONYM_ISSUE_ERR`、再認証 ID は `REAUTH_ISSUE_ERR`（どちらも WARN）を出し、渡さずに認証を続ける。乱数や暗号化の失敗は `PSEUDONYM_ISSUE_ERR` |
| 確定の時点 | 仮名は、Challenge に載せた時点で有効である（対応表がなく、鍵で読めるため）。再認証 ID は、この認証が受理された時点で文脈を置いて有効になる（§6.13）。認証が失敗すれば、渡した再認証 ID は使えない |

- 端末の応答（EAP-Response/AKA-Challenge）の AT_IV・AT_ENCR_DATA は読まない。

### 6.8 EAP-AKA'

| 手順 | 内容 |
|------|------|
| CK'・IK' | **取得先が導出して返す**（`EAP_AKA_PRIME` で要求し、`anId` にネットワーク名を入れる。契約 §6.4）。auth は導出しない |
| 鍵の導出 | MK = PRF'(IK' ‖ CK', "EAP-AKA'" ‖ Identity) から K_encr（16 バイト）・K_aut（32 バイト）・K_re（32 バイト）・MSK・EMSK（RFC 5448 §3.3。go-eapaka）。高速再認証のために残す鍵は K_re・K_encr・K_aut（§6.13） |
| Challenge | AT_RAND、AT_AUTN、AT_KDF_INPUT（ネットワーク名。`anId` と同じ値）、AT_KDF（1）、（次の ID を渡すとき）AT_IV・AT_ENCR_DATA（§6.7 と同じ。K_encr で暗号化）、AT_MAC（K_aut で HMAC-SHA-256-128） |
| 応答の検証 | AT_KDF（ないか、1 つで値が 1 なら受ける。ほかは拒否）→ AT_MAC → AT_RES の長さ → AT_RES の値 |

- ネットワーク名は全体で 1 つ（`RADIUS_EAP_AKA_PRIME_NETWORK_NAME`、既定 `WLAN`。設計概要の決定事項 3）。取得先が許していない `anId` なら、取得先は 400 か 403 を返す（§7.6）。
- 本PoC は auth-server が CK・IK・AUTN とネットワーク名から CK'・IK' を導出していた（契約 R2 で改めた）。

### 6.9 再同期

1. `CHALLENGE_SENT` で Synchronization-Failure を受けたら、`resync_count` を見る。1 以上なら `AUTH_RESYNC_LIMIT` で拒否する（1 回の EAP の会話で 1 回まで。設計概要の決定事項 9）。
2. AT_AUTS を取り出す（なければ `EAP_PARSE_ERR` で拒否）。
3. 直前の Challenge の RAND（`eap:` の `rand`）と AUTS で、同じ取得先（`eap:` の `source_id`）からベクターを取り直す（契約 §8）。
4. 新しいベクターで鍵を導出し（Identity は `eap:` の `identity`）、`eap:` を更新して（`resync_count` を 1 足す）、新しい Challenge を送る（`EAP_RESYNC_CHALLENGE`）。

- 再同期の後の Challenge では、鍵（K_encr）が変わるので、次の仮名と再認証 ID も新しく作り直して載せる（§6.7。`eap:` の `next_reauth_id`・`k_encr`・`reauth_key` も新しい値で置き換える）。前の Challenge に載せた仮名は、端末が復号していれば期限まで読める。前の Challenge に載せた再認証 ID は、文脈を置かないので使えない。再認証 ID に付ける realm は、最初の Challenge と同じく端末が名乗った ID の realm で、`eap:` の `identity` を解析し直して取る（解析できなければ `EAP_CTX_INVALID` で拒否する）。
- 高速再認証（`REAUTH_SENT`）で Synchronization-Failure は受けない（ベクターを使わないので起きない。届けば `EAP_STATE_ERR` で拒否する）。AT_COUNTER_TOO_SMALL からフル認証に落ちた後の Challenge（`CHALLENGE_SENT`）では、ふつうのフル認証と同じく再同期を受ける。
- 上限を 1 回にしたのは、SQN_MS に合わせた後のベクターは受け入れられるはずで、2 回目の同期の失敗は設定の誤り（取得先の食い違いなど）を示すため。何度も取り直すと取得先の SQN を無駄に進める（本PoC は 32 回）。
- 再同期でも、取得先の拒否・誤りは §7.6 のとおり拒否する。

### 6.10 ログ

| `event_id` | レベル | 内容 |
|-----------|--------|------|
| `EAP_IDENTITY_RECEIVED` | INFO | EAP-Response/Identity を受けた。AKA-Identity の応答で AT_IDENTITY を受けた（`identity`、`identity_type`） |
| `EAP_IDENTITY_MISMATCH` | INFO | EAP の Identity と User-Name が違う |
| `EAP_IDENTITY_INVALID`・`EAP_UNSUPPORTED_TYPE` | WARN | Identity が不正・EAP-SIM。永続 ID を求めたのに読めない仮名・再認証 ID が返った |
| `EAP_IDENTITY_ENCRYPTED` | WARN | 公開鍵で暗号化された永続 ID を受けた（対応していない。`length` だけを出す） |
| `EAP_NOT_IDENTITY` | WARN | 最初の要求が Identity でない（Drop） |
| `EAP_FULLAUTH_ID_REQUESTED`・`EAP_PERMANENT_ID_REQUESTED` | INFO | AKA-Identity で、仮名か永続 ID・永続 ID を求めた（`identity_type` は受けた ID の種類、`eap_type`） |
| `PSEUDONYM_ACCEPTED` | INFO | 仮名を IMSI に戻した（IMSI、`identity`、`key_indicator`、`issued_at`） |
| `PSEUDONYM_UNREADABLE` | INFO | 仮名を読めないので永続 ID を求める（`reason` は `no_keys`・`expired`・`unknown_key`・`invalid`・`format`。§6.12）。`expired` のときだけ、鍵で戻せた `imsi`・`key_indicator`・`issued_at` も出す |
| `PSEUDONYM_ISSUED` | INFO | 次の仮名を Challenge に載せた（IMSI、`next_pseudonym`、`key_indicator`） |
| `PSEUDONYM_ISSUE_ERR`・`REAUTH_ISSUE_ERR` | WARN | 次の仮名・再認証 ID を作れない（渡さずに続ける）。`REAUTH_ISSUE_ERR` は、フル認証の Challenge でも高速再認証の要求でも出る |
| `EAP_CHALLENGE_SENT`・`EAP_RESYNC_CHALLENGE` | INFO | Challenge・再同期の Challenge を送った（`source_id`） |
| `AUTH_SUCCESS` | INFO | フル認証の Access-Accept（IMSI、`tenant_id`、`rule_index`、`nas_identifier`、`session_id`、`cui_kind`。CUI を返したら `cui`、Operator-Name があれば `operator_name`。§8.8） |
| `REAUTH_STARTED` | INFO | AKA-Reauthentication を送った（IMSI、`eap_type`、`identity`、`counter`、`reauth_count`） |
| `REAUTH_SUCCESS` | INFO | 高速再認証の Access-Accept（項目は `AUTH_SUCCESS` と同じ） |
| `REAUTH_ISSUED` | INFO | 受理のときに、渡した再認証 ID の文脈を置いた（IMSI、`next_reauth_id`、`counter`、`reauth_count`）。文脈を置かなかったとき（置けない、期限まで残りが 1 秒に満たない）は出ない |
| `REAUTH_FALLBACK` | INFO | 高速再認証をせず、フル認証にする（`reason`。§6.13） |
| `REAUTH_FAILED` | WARN | 高速再認証の応答の検証の失敗（`reason`。§6.13） |
| `REAUTH_STORE_ERR` | ERROR / WARN | 文脈を読めない（ERROR。フル認証にする）・置けない（WARN。Accept は返し、次はフル認証になる） |
| `AUTH_MAC_INVALID`・`AUTH_RES_MISMATCH`・`AUTH_VERIFY_FAIL` | WARN | Challenge の応答の検証の失敗 |
| `AUTH_RESYNC_LIMIT` | WARN | 再同期の上限を超えた |
| `EAP_AUTH_REJECT`・`EAP_CLIENT_ERROR` | WARN | 端末が Authentication-Reject・Client-Error を返した。`EAP_CLIENT_ERROR` には `requested`・`nas_identifier`・`error_code`・`identity` を出す（§6.4） |
| `EAP_STATE_ERR`・`EAP_UNEXPECTED_IDENTITY`・`EAP_UNKNOWN_SUBTYPE`・`EAP_PARSE_ERR` | WARN / ERROR | 状態の違う要求、解析の失敗 |
| `EAP_CTX_NOT_FOUND` | WARN | `eap:` がない |
| `EAP_CTX_CREATE_ERR`・`EAP_CTX_UPDATE_ERR`・`EAP_CTX_DECODE_ERR`・`EAP_CTX_INVALID`・`EAP_BUILD_ERR` | ERROR | `eap:` の読み書き・パケットの組み立ての失敗 |

- 鍵のファイルの読み込みのログ（`PSEUDONYM_KEYS_LOADED`・`PSEUDONYM_KEYS_RELOADED`・`PSEUDONYM_KEYS_NONE`・`PSEUDONYM_KEYS_LOAD_ERR`）は §6.12。
- CUI のログ（受理のときの `CUI_SKIPPED`・`CUI_ISSUE_ERR`、CUI の鍵のファイルの読み込みの `CUI_KEYS_LOADED`・`CUI_KEYS_RELOADED`・`CUI_KEYS_NONE`・`CUI_KEYS_LOAD_ERR`）は §8.8。
- `event_id` の一覧と項目の正は D-04。調べ方は O-05。

### 6.11 RFC の参照

| RFC | 節 | 内容 |
|-----|----|------|
| RFC 3748 | §4.2 | EAP-Success・EAP-Failure の Identifier（応える EAP-Response と一致させる） |
| RFC 3748 | §5.1 | EAP-Response/Identity |
| RFC 4187 | §4.1.1 | 永続 ID・仮名・再認証 ID、realm の扱い（§4.1.1.7 は仮名と再認証 ID の作り方） |
| RFC 4187 | §4.1.4・§4.1.5 | 会話の始めのサーバーの動き、AKA-Identity の要求（AT_PERMANENT_ID_REQ・AT_FULLAUTH_ID_REQ）と端末の応じ方 |
| RFC 4187 | §4.1.6 | 永続 ID の要求に応じない端末 |
| RFC 4187 | §5 | 高速再認証（§5.1 カウンター、§5.3 再認証 ID、§5.4 手順、§5.5 カウンターが小さすぎるとき） |
| RFC 4187 | §6.3.1 | 再同期（AT_AUTS） |
| RFC 4187 | §7 | EAP-AKA の鍵の導出（フル認証と高速再認証） |
| RFC 4187 | §9.2 | AKA-Identity と AT_IDENTITY |
| RFC 4187 | §9.7・§9.8 | AKA-Reauthentication の要求と応答 |
| RFC 4187 | §10.10〜§10.12 | AT_NEXT_PSEUDONYM、AT_NEXT_REAUTH_ID、AT_IV・AT_ENCR_DATA・AT_PADDING |
| RFC 4187 | §10.15〜§10.18 | AT_MAC（AKA-Reauthentication の応答は NONCE_S を足して計算する）、AT_COUNTER、AT_COUNTER_TOO_SMALL、AT_NONCE_S |
| RFC 5448 | §3.1〜§3.4 | AT_KDF_INPUT、AT_KDF、PRF'、EAP-AKA' の鍵の導出（§3.3 に高速再認証の鍵の導出） |
| RFC 9048 | §3.3 | RFC 5448 を改めた版の、EAP-AKA' の鍵の導出（使う範囲は RFC 5448 と同じ） |
| 3GPP TS 23.003 | — | Identity の先頭の文字の割り当て |
| 3GPP TS 33.234 | §6.4 | 仮名の作り方の考え方（§6.4.2 は ID を求める順） |

### 6.12 仮名（`internal/pseudonym`）

無線の区間に IMSI（永続 ID）が流れる回数を減らすために、フル認証のたびに次の仮名を端末に渡し、次の認証では仮名を受ける（設計概要 §8.5）。

**考え方**

- 「仮名 → IMSI」の対応表を持たない。IMSI をサーバーの鍵で暗号化したものを仮名にする（3GPP TS 33.234 §6.4 と同じ考え方）。
- 対応表がないので、Valkey を戻しても・消しても、発行済みの仮名は読める。永続 ID の要求に応じない端末（§6.4）が、表の巻き戻りで締め出されることがない。代わりに、鍵のファイルを失うと、発行済みの仮名はすべて読めなくなる。
- 仮名は認証の材料ではない（この後に EAP-AKA の認証がある）。でたらめな値と改ざんは、戻した平文の形で見分けて「読めない」として扱う。読めなくても拒否はせず、永続 ID を求める。

**形**

| 項目 | 内容 |
|------|------|
| 長さ | 23 文字（`@` より前）: 先頭の 1 文字 ＋ base64url（詰め物なし）の 22 文字 |
| 先頭の 1 文字 | EAP-AKA は `2`、EAP-AKA' は `7`（3GPP TS 23.003）。暗号化の中には含めない |
| 22 文字の中身 | 鍵の印 4 ビット ‖ AES-256 で暗号化した 1 ブロック（128 ビット）の 132 ビット |
| ブロックの平文（16 バイト） | IMSI 8 バイト（1 桁 4 ビット。15 桁の前の 4 ビットは 1 で埋める）‖ 発行の時刻 3 バイト（Unix 時間を「時」に切り捨てた値）‖ 乱数 5 バイト |
| realm | 付けずに渡す（端末が付ける） |
| TS 33.234 との違い | 鍵は AES-256、発行の時刻を入れる（ログで見える。時間の期限を設定したときの判定にも使う）、文字は base64url |

- 乱数を含むので、同じ IMSI でも発行のたびに違う値になる。鍵で戻せるかぎり、前に発行した仮名も通る（1 つの IMSI に有効な仮名を 1 つに絞れない。使った仮名を無効にすることもできない）。
- IMSI は 15 桁の数字に限る（加入者の登録の決まりと同じ）。

**発行**（`Keyring.Issue`。エンジンの `nextIdentities`）

- `RADIUS_IDENTITY_ISSUE` が `pseudonym` か `both` のとき、フル認証の Challenge と再同期の後の Challenge で発行し、AT_NEXT_PSEUDONYM として AT_ENCR_DATA に載せる（§6.7）。高速再認証の要求（AKA-Reauthentication）には仮名を載せない。
- 鍵のファイルの最後の行の鍵（発行に使う鍵）で暗号化し、その鍵の印を先頭の 4 ビットに入れる。
- 仮名で始まった認証でも、永続 ID で始まった認証でも、同じように次の仮名を発行する。
- 発行できなくても認証は続ける（`PSEUDONYM_ISSUE_ERR`）。発行したら `PSEUDONYM_ISSUED`（`next_pseudonym` に発行した値）。

**読み取り**（`Keyring.Open`。エンジンの `openPseudonym`）

次の順に確かめ、どれかに当たれば「読めない」として永続 ID を求める（`PSEUDONYM_UNREADABLE`。§6.4）。

| 順 | 確かめること | `reason` |
|----|-------------|----------|
| 1 | 鍵の組がある（鍵のファイルを読めている） | `no_keys` |
| 2 | 23 文字で、先頭が `2` か `7`、残りが base64url として正しい | `format` |
| 3 | 鍵の印に当たる鍵がある | `unknown_key` |
| 4 | 復号した平文の IMSI の部分が、埋め（1111）と 15 桁の数字になっている | `invalid` |
| 5 | 発行の時刻が、今より 1 時間を超えて先でない | `invalid` |
| 6 | 発行の時刻から `RADIUS_PSEUDONYM_MAX_AGE` を過ぎていない（既定の `0` なら確かめない） | `expired` |

- 読めたら `PSEUDONYM_ACCEPTED`（戻した IMSI、鍵の印、発行の時刻）を出し、戻した IMSI で永続 ID と同じ判定（§8）をしてフル認証に進む。鍵の導出に使う Identity は、端末が送った仮名（realm つき）のままである（§6.3）。
- 読み取りは `RADIUS_IDENTITY_ISSUE` によらない。鍵のファイルがあれば、発行をやめた後（`none`・`reauth`）でも発行済みの仮名は読む。
- 違う鍵やでたらめな値を復号すると、埋めと 15 桁の数字（4 ビット × 16 の決まった形）にはほぼならないので、4 で外れる。まれに形が合っても、その IMSI が登録されていなければ判定で拒否になり、登録されていても、その加入者の鍵を持たない端末は EAP-AKA の認証を通れない。
- 5 の 1 時間は、発行の時刻を「時」に切り捨てていることと、時計のずれの分の余裕である。
- 6 で外れたとき（`expired`）、`Keyring.Open` は誤りと一緒に戻した結果（IMSI・発行の時刻・鍵の印）も返す。エンジンは `PSEUDONYM_UNREADABLE` にその `imsi`・`key_indicator`・`issued_at` を出し、ID を求めるときに `asked_imsi` に残す（誰の仮名だったかをログに残すため。認証には使わない）。ほかの理由では、`reason` と `identity` だけを出す。

**鍵のファイルと世代**（`RADIUS_PSEUDONYM_KEYS_FILE`。compose は `deployments/pseudonym/keys`）

| 項目 | 内容 |
|------|------|
| 形 | 1 行に 1 つ、`<鍵の印>=<鍵>`。鍵の印は 0〜15 の 10 進、鍵は 64 桁の 16 進（AES-256）。`#` で始まる行と空の行は読み飛ばす |
| 発行に使う鍵 | 最後の行の鍵。ほかの行の鍵は、読むだけに使う |
| 誤り | 形が違う行、範囲の外の鍵の印、同じ鍵の印が 2 回、鍵が 1 つもない。1 行でも誤りがあれば全体を誤りにする（誤りの文とログに、鍵の値は出さない） |
| 世代の数 | 鍵の印が 4 ビットなので、同時に置けるのは 16 まで |
| 読む時 | 起動のとき（§3.2）と `SIGHUP`（§3.4）。読み直しは鍵の組をまるごと差し替える |
| 置き方 | ディレクトリ `deployments/pseudonym/` を auth と acct に読み取り専用でマウントする（ファイルがなくても起動できるように、secrets ではなくディレクトリにした。D-08）。中身は git で管理しない |

- 鍵は定期には入れ替えない（漏えいの疑いなどのときだけ新しい鍵を足す。設計概要 §17.1 の PR14）。足すときは「新しい鍵を最後の行に足して `SIGHUP`（古い鍵は残す）→ 古い鍵の仮名が届かなくなったのを確かめてから、古い鍵の行を消して `SIGHUP`」の順で行う。確かめ方は `PSEUDONYM_ACCEPTED` の `key_indicator`（受けた仮名の鍵の印）。古い鍵の行を消すと、その鍵で発行した仮名が `unknown_key` で読めなくなり、永続 ID を求めることになる。永続 ID を返さない設定の端末は、そこから戻れなくなる（§6.4）。手順は運用ガイドの 13.3。
- 鍵の行はコマンド `aka-radius pseudonym-key gen -indicator <鍵の印>` で作る（標準出力に 1 行。鍵そのものなので、画面に出さずにファイルに直接足す）。ファイルの検査は `aka-radius pseudonym-key check`（鍵の数と、発行に使う鍵の印を出す。鍵の値は出さない）。
- 鍵のファイルは Valkey のバックアップに入れず、別の場所に保管する（Valkey のバックアップだけでは、仮名を IMSI に戻せず、高速再認証の文脈の鍵も取り出せないようにするため。§6.13。保管のしかたは運用ガイドの 13.4）。
- 同じ鍵のファイルを acct も読み、Accounting の User-Name の仮名を IMSI に戻す（D-10）。
- 鍵のファイルの鍵からは、高速再認証の文脈の鍵を包む鍵も導く（§6.13）。仮名の鍵そのものでは包まない。

**期限**

- 仮名は時間の期限で断らない。`RADIUS_PSEUDONYM_MAX_AGE` の既定は `0`（期限なし）で、鍵で戻せる仮名は発行からの時間によらず受ける（2026-12-06 に実機での確かめの後に決めた。設計概要 §17.1 の PR13。前の既定は 720 時間）。仮名が読めなくなるのは、運用者が鍵の行を消したとき（と鍵を失ったとき）だけである。
- 理由: 永続 ID を返さない設定の端末は、読めない仮名のまま自分では戻れない（§6.4）。仮名は認証の材料ではない（この後に EAP-AKA の認証がある）。もとの 3GPP TS 33.234 にも時間の期限はない。
- 0 以外の値（〜87600 時間）も設定できる。そのときは、期限を過ぎた仮名は `expired` で読めず、永続 ID を求める。端末が永続 ID で答えれば、その Challenge で新しい仮名を渡す。期限は「時」の単位で切り捨てた発行の時刻から数えるので、最大で 1 時間ほど短くなる。
- 発行の時刻は、期限を設定しなくても仮名の中に残り、ログ（`PSEUDONYM_ACCEPTED` の `issued_at`）で見える。

**ログ**

| `event_id` | レベル | 内容 |
|-----------|--------|------|
| `PSEUDONYM_KEYS_LOADED`・`PSEUDONYM_KEYS_RELOADED` | INFO | 鍵のファイルを読んだ・読み直した（`count`、`issuing_indicator`） |
| `PSEUDONYM_KEYS_NONE` | INFO | 鍵のファイルがない（鍵が要らない設定。仮名を読まない。`keeps_previous`） |
| `PSEUDONYM_KEYS_LOAD_ERR` | ERROR | 鍵のファイルを読めない。鍵が要る設定なのにファイルがない（起動のときは終了、読み直しは前の鍵のまま。`required`） |

認証の中のログ（`PSEUDONYM_ISSUED`・`PSEUDONYM_ACCEPTED`・`PSEUDONYM_UNREADABLE`・`PSEUDONYM_ISSUE_ERR`）は §6.10。

### 6.13 高速再認証（`internal/reauth`、`internal/auth/engine/reauth.go`）

ベクターを取らずに、前のフル認証の鍵で認証し直す（RFC 4187 §5。EAP-AKA' の鍵の導出は RFC 5448 §3.3。設計概要 §8.6）。取得先を呼ばないので、取得先の SQN は進まず、取得先が止まっていても通る。

**再認証 ID**

| 項目 | 内容 |
|------|------|
| 形 | 23 文字（`@` より前）: 先頭の 1 文字（EAP-AKA は `4`、EAP-AKA' は `8`）＋ 乱数 16 バイトの base64url 22 文字。仮名と違い、中身に意味はない（文脈を引くためのキー） |
| realm | 端末が名乗った ID の realm を付けて渡す（端末は受けた値をそのまま使う） |
| 渡す時 | `RADIUS_IDENTITY_ISSUE` が `reauth` か `both` のとき。フル認証の Challenge（§6.7）と、高速再認証の要求（下の流れの 4）の AT_ENCR_DATA に AT_NEXT_REAUTH_ID として載せる |
| 使える回数 | 1 回（文脈は取り出すと消える）。成功のたびに、次の再認証 ID を渡す |
| 作らない場合 | 文脈の保存先がない、鍵の組がない（文脈の鍵を包めない）、乱数を読めない。フル認証の Challenge でも高速再認証の要求でも、`REAUTH_ISSUE_ERR`（WARN）を出し、次の再認証 ID を渡さずに続ける（その認証は通し、その次はフル認証になる）。回数の上限に達する回は、作ろうとしないのでログも出ない |

**文脈**（Valkey。キーと項目の正は D-02）

| キー | 内容 |
|------|------|
| `reauth:{再認証 ID}`（Hash） | 文脈。IMSI、方式、包んだ鍵、次に使うカウンター、済んだ回数、フル認証のときのテナントと採ったルールの番号、フル認証の時刻 |
| `reauth:imsi:{imsi}`（String） | その IMSI の今の再認証 ID（文脈は IMSI ごとに 1 つ。新しい文脈を置くと、前の文脈を消す） |
| `reauth:index`（Sorted Set） | 文脈のある IMSI（スコアは期限。管理API の `/status` の数に使う） |

- 置く（`Store.Put`）・取り出して消す（`Store.Take`）・IMSI で消す（`Store.DeleteByIMSI`）は、それぞれ 1 つの Lua で行う。
- 期限は「フル認証の時刻 ＋ `RADIUS_REAUTH_MAX_AGE` − 今」で、高速再認証を重ねても延びない。残りが 1 秒に満たなければ置かず、`REAUTH_ISSUED` も出さない（Accept は返す。端末が渡された再認証 ID を次に名乗ると `no_context` でフル認証になる）。
- 文脈も鍵も、プロセスのメモリーだけには持たない。エッジの IP や台数は、文脈のキーにも条件にも使わないので、フル認証と高速再認証が別のエッジを通っても通る（テナントが同じなら）。

**文脈の鍵**

| 方式 | 持つ鍵 |
|------|--------|
| EAP-AKA | MK（20 バイト。再認証の MSK の導出に使う）、K_encr（16 バイト）、K_aut（16 バイト） |
| EAP-AKA' | K_re（32 バイト。同上）、K_encr（16 バイト）、K_aut（32 バイト） |

- 3 つの鍵をつないで、AES-256-GCM で包んで持つ（`Keyring.SealSecret`）。包む鍵は、鍵のファイルの発行に使う鍵から HKDF-SHA256 で導く（用途の印つき。仮名の鍵そのものは使わない）。付け足しのデータ（AAD）は再認証 ID と IMSI で、別の再認証 ID や IMSI の文脈に写しても開けない。包んだものの先頭に鍵の印を入れ、開けるときはその世代の鍵を使う。
- Ki・OPc ではないが、再認証の MSK を導出できる鍵なので、Valkey のバックアップだけでは取り出せないようにした。「aka-radius は加入者の長期の鍵（Ki・OPc）を持たない」という決まり（設計概要 §1）は変わらない。持つのは、1 回のフル認証から導いた鍵で、期限つきである。
- 鍵のファイルから、包んだときの世代の鍵を消すと、その文脈は開けなくなり、フル認証になる（`REAUTH_FALLBACK` の `unreadable`）。

**流れ**

```
端末 ── EAP-Response/Identity（再認証 ID）─────────────────────────────────> auth
          文脈を取り出す（ここで消える）→ 条件を確かめる → 判定（§8）→ テナントとルールを比べる
端末 <─ EAP-Request/AKA-Reauthentication ──────────────────────────────────── auth
          AT_IV、AT_ENCR_DATA{AT_COUNTER、AT_NONCE_S、AT_NEXT_REAUTH_ID}、AT_MAC
端末 ── EAP-Response/AKA-Reauthentication ─────────────────────────────────> auth
          AT_IV、AT_ENCR_DATA{AT_COUNTER}、AT_MAC（NONCE_S を足して計算）
          応答を確かめる → 新しい MSK を導出 → 受理（状態の再確認、セッション、集計、次の文脈）
端末 <─ EAP-Success（Access-Accept。新しい MSK と Class）───────────────────── auth
```

1. 最初の要求の ID が再認証 ID なら、`engine.startReauth` が文脈を取り出す（`REAUTH_SENT` に進むか、下の「フル認証へ落とす条件」で AT_FULLAUTH_ID_REQ を送るかを決める）。取り出した時点で文脈は消えるので、この後に失敗・拒否・フル認証への切り替えのどれになっても、同じ再認証 ID は 2 度と使えない。
2. フル認証と同じ判定（§8.2: 加入者の有無・状態・刻印・ルール）をする。通らなければ拒否する（フル認証には落とさない）。
3. 刻印のテナントか、採るルールの番号がフル認証のときと違えば、フル認証にする。
4. AKA-Reauthentication を送る。AT_ENCR_DATA（文脈の K_encr で暗号化）に、AT_COUNTER（文脈のカウンター）、AT_NONCE_S（16 バイトの乱数）、AT_NEXT_REAUTH_ID（次の再認証 ID。回数の上限に達する回には入れない）を入れる。AT_IV と AT_NONCE_S は毎回新しい乱数。AT_MAC は文脈の K_aut で計算する（要求には追加のデータを足さない）。`eap:` を作り（`stage` は `REAUTH_SENT`。§6.6）、`REAUTH_STARTED` を出す。
5. 応答を確かめる（下の「応答の検証」）。
6. 新しい MSK を導出し（下の「鍵の導出」）、受理する（下の「受理の共通化」）。

**フル認証へ落とす条件**（`REAUTH_FALLBACK` を INFO で出し、AT_FULLAUTH_ID_REQ で仮名か永続 ID を求める。§6.4）

| `reason` | 条件 | 文脈 |
|----------|------|------|
| `disabled` | 再認証 ID を渡さない設定（`RADIUS_IDENTITY_ISSUE` が `none`・`pseudonym`）。発行済みの再認証 ID もここに落ちる | 取り出さない（残る。期限で消える） |
| `no_context` | 文脈がない（使い切った、期限が切れた、消した、発行していない、でたらめな ID） | — |
| `unreadable` | 文脈はあったが読めない（包んだ鍵を開けない、項目の形が違う、鍵の組がない） | 消えている |
| `store_error` | 文脈を Valkey から読めない（`REAUTH_STORE_ERR` も出す） | — |
| `method` | 文脈の方式と、再認証 ID の先頭の文字の方式が違う（念のための検査。文脈のキーは先頭の文字を含むので、先頭の文字だけを変えた ID は、ふつう `no_context` になる） | 消えている |
| `max_count` | 済んだ回数が `RADIUS_REAUTH_MAX_COUNT` 以上（設定を下げたときに起きる） | 消えている |
| `expired` | フル認証から `RADIUS_REAUTH_MAX_AGE` を過ぎた（設定を短くしたときに起きる。ふつうは文脈が期限で消えて `no_context` になる） | 消えている |
| `tenant_changed` | 刻印のテナントが、フル認証のときと違う（別のテナントのエッジを通った） | 消えている |
| `rule_changed` | 採るルールの番号が、フル認証のときと違う（NAS-Identifier か SSID が違い、当たるルールが別になった） | 消えている |
| `random`・`build` | 乱数を読めない、要求を組み立てられない | 消えている |
| `counter_too_small` | 端末が AT_COUNTER_TOO_SMALL で答えた（下の「応答の検証」）。この場合だけ、ID を求めずに同じ会話でフル認証の Challenge を送る | 消えている |

- フル認証へ落とすのは「高速再認証の材料がそろわない・前提が変わった」場合で、端末の落ち度ではないので拒否しない。「加入者として通してよいか」（判定）に当たった場合は、フル認証と同じく拒否する。
- フル認証のときと条件（刻印のテナント、当たるルール）が変わったら、高速再認証で済ませずに、フル認証で判定し直す（設計概要 §17.1 の PR7）。高速再認証の Access-Accept の VLAN と Session-Timeout には、今のルールの値を使う（ルールを変えると文脈が消えるので、番号が同じで中身だけが違うことは、ふつう起きない）。
- ID を求めた後（AKA-Identity の応答）の再認証 ID では、高速再認証を始めない（§6.4）。

**応答の検証**（`engine.handleReauthResponse`。`stage` が `REAUTH_SENT` のときだけ受ける）

| 順 | 確かめること | 外れたとき |
|----|-------------|-----------|
| 1 | AT_MAC。パケットの後ろに、要求で送った NONCE_S（16 バイト）を足して、K_aut で計算する（RFC 4187 §10.15。ほかの EAP-AKA のメッセージは追加のデータを足さない） | 拒否（`REAUTH_FAILED` の `mac`） |
| 2 | AT_IV と AT_ENCR_DATA がある | 拒否（`no_encr_data`） |
| 3 | AT_ENCR_DATA を K_encr で復号できる | 拒否（`decrypt`） |
| 4 | 中の AT_COUNTER が、要求で送ったカウンターと同じ（AT_COUNTER がない場合も外れ） | 拒否（`counter`） |
| 5 | 中に AT_COUNTER_TOO_SMALL がない | フル認証へ（`REAUTH_FALLBACK` の `counter_too_small`） |

- AT_MAC を復号より先に確かめる（違う鍵での復号は、たまたま解析できてしまうことがあるため）。
- 拒否は EAP-Failure の Access-Reject で、`eap:` を消す。文脈は流れの 1 で取り出したときに消えているので、次の認証はフル認証になる（再認証 ID を名乗れば `no_context`）。
- `eap:` の鍵や NONCE_S を復元できないとき（`context`）、MSK を導出できないとき（`derive`）も `REAUTH_FAILED` で拒否する。
- AT_COUNTER_TOO_SMALL は、端末が「このカウンターは前に使った値以下だ」と知らせるものである（RFC 4187 §5.5）。AT_MAC とカウンターの一致を確かめた上で、同じ会話のまま取得先からベクターを取り、フル認証の Challenge を送る（判定は流れの 2 で済んでいるので、やり直さない）。このフル認証の鍵の導出に使う Identity は、この会話で端末が名乗った再認証 ID のままである。以後は §6.7〜§6.9 と同じで、受理は `AUTH_SUCCESS`（`auth_ok`）になる。

**カウンター**

- フル認証の後の最初の高速再認証は 1。高速再認証が成功するたびに 1 足して、次の文脈に置く（RFC 4187 §5.1）。
- カウンターは 16 ビットなので、`RADIUS_REAUTH_MAX_COUNT` は 65535 までに限っている。
- 文脈は 1 回で使い切りで、成功のたびに新しい再認証 ID とカウンターで置き直すので、同じカウンターを 2 度送ることはない。

**鍵の導出**（go-eapaka。応答を確かめた後に行う）

| 方式 | 導出 |
|------|------|
| EAP-AKA | XKEY' = SHA1(Identity ‖ counter ‖ NONCE_S ‖ MK) から FIPS 186-2 の PRF で MSK・EMSK（RFC 4187 §7） |
| EAP-AKA' | MK = PRF'(K_re, "EAP-AKA' re-auth" ‖ Identity ‖ counter ‖ NONCE_S) の前半が MSK、後半が EMSK（RFC 5448 §3.3） |

- Identity は、端末が名乗った再認証 ID（realm つき。`eap:` の `identity`）。counter と NONCE_S は、要求で送った値。
- K_encr と K_aut は、高速再認証では導出し直さない（フル認証のときの値を、次の文脈に引き継ぐ）。MK（EAP-AKA）・K_re（EAP-AKA'）も同じ。
- MSK は高速再認証のたびに変わる。Access-Accept には新しい MSK から作った MS-MPPE-Recv-Key・Send-Key を載せる（§8.7）。

**受理の共通化**（`engine.accept`）

AKA-Challenge の応答を確かめた後（フル認証）と、AKA-Reauthentication の応答を確かめた後（高速再認証）の処理を、1 つの関数にまとめた。違いは、利用の集計の項目とログの `event_id` だけである。

| 順 | 処理 | フル認証 | 高速再認証 |
|----|------|---------|-----------|
| 1 | 加入者をもう一度読み、状態が `active` でなければ拒否（§8.6） | 同じ | 同じ |
| 2 | Access-Accept に返す Chargeable-User-Identity を決める（1 で読んだ加入者の CUI の設定を使う。返さないこともある。§8.8） | 同じ | 同じ |
| 3 | 新しいセッションを作る（セッションの UUID を採番。返す CUI と Operator-Name も、あれば書く。§9.3） | 同じ | 同じ（前のセッションは引き継がない） |
| 4 | 利用の集計に 1 足す（§9.4） | `auth_ok` | `reauth_ok` |
| 5 | この会話で再認証 ID を渡していれば、その ID で文脈を置く（`REAUTH_ISSUED`） | カウンター 1、回数 0、フル認証の時刻は今 | カウンターと回数を 1 ずつ足し、フル認証の時刻は引き継ぐ |
| 6 | `eap:` を消し、EAP-Success の Access-Accept を返す（§8.7） | `AUTH_SUCCESS` | `REAUTH_SUCCESS` |

- 文脈を置けなくても Accept は返す（`REAUTH_STORE_ERR`。端末が渡された再認証 ID を次に名乗ると `no_context` でフル認証になる）。
- 高速再認証でも新しいセッションと Class を作るので、Accounting は新しいセッションとして届く（D-10）。

**上限と期限**

| 設定 | 既定 | 意味 |
|------|---------|------|
| `RADIUS_REAUTH_MAX_COUNT` | 32 | 1 回のフル認証の後に続けて行える高速再認証の回数。上限に達する回の要求には次の再認証 ID を入れないので、その次はフル認証になる |
| `RADIUS_REAUTH_MAX_AGE` | 24 時間 | フル認証から高速再認証を受ける期限。文脈の期限にもなる |

- どちらも、2026-12-06 に実機での確かめの後に、変えないと決めた（設計概要 §17.1 の PR16）。
- 上限と期限で、1 回のフル認証から導いた鍵を使い続ける長さ（＝取得先に確かめずに通す長さ）が決まる。

**文脈を消すきっかけ**

| きっかけ | 消す所 |
|---------|--------|
| 高速再認証の始まりに取り出す（1 回で使い切り） | `reauth.Store.Take`（auth） |
| 同じ IMSI の新しい文脈を置く（前の文脈を消す） | `reauth.Store.Put`（auth） |
| 期限（フル認証から `RADIUS_REAUTH_MAX_AGE`） | Valkey の TTL |
| 加入者の状態の変更（`active` ⇄ `inactive`、`terminated` へ、`terminated` からの戻し） | 加入者を書き換えるのと同じ Lua（`internal/subscriber`。書くのは admin） |
| 加入者のルール・取得先の変更（`PATCH`）、加入者の削除 | 同上 |
| 管理API の `DELETE /subscribers/{imsi}/reauth`、ノードの上のコマンド `aka-radius reauth clear -imsi <IMSI>` | `reauth.Store.DeleteByIMSI`（admin。D-13。コマンドは admin のコンテナで動かす。運用ガイドの 13.5） |

- 加入者の書き換えと文脈の削除を同じ Lua にしたのは、止めた加入者が、手元の鍵だけで（取得先に確かめずに）再認証を通る隙間を作らないためである。流れの 2 の判定（状態を毎回読む）とあわせた二重の守りにしている。
- 加入者の CUI の設定だけの変更（`PATCH` の `cui`）では、文脈を消さない。受理のたびに加入者を読み直すので、次の高速再認証から新しい設定の値を返す（§8.8）。
- 逆向きの切断（CoA / Disconnect）はないので、止めた加入者のつながっている端末が切れるのは、次の再認証か Session-Timeout のときである。
- auth の再起動、鍵のファイルの読み直しでは文脈は消えない（Valkey にあるため）。Valkey を戻すと、戻した時点の文脈に戻る（端末の持つ再認証 ID の文脈がなければ `no_context` でフル認証になる）。

---

## ■セクション7: 認証ベクターの取得（`internal/auth/source`）

### 7.1 概要

- auth は、加入者ごとに決めた取得先から、認証ベクターAPI の契約に従って 1 回の認証で 1 ベクターを取る（設計概要 §7）。鍵（Ki・OPc）と SQN は取得先が持つ。
- 本PoC の vector-gateway（別のコンテナ）は auth に取り込んだ（設計概要の決定事項 2）。IMSI ごとの取得先を引くには Valkey が要るが、vector-gateway は Valkey を持たなかった。取り込んで HTTP の 1 往復と 1 つのプロセスを減らし、遮断器を取得先ごとに分けた（本PoC は遮断器が 1 つで、ある取得先の障害がほかの取得先の認証も止めた）。

```
engine ── Fetch（IMSI、取得先の ID、方式、anId、再同期、トレースID）──> Service
  Service ── 登録簿から取得先のクライアントを引く ──> Client（取得先ごと）
     Client ── 遮断器 ──> mTLS の HTTP/1.1 ──> 取得先（POST …/generate-av）
```

- 取得先の ID は、判定（§8）で読んだ加入者の `source_id` をエンジンが渡す。空のとき `Service` が加入者から引き直す作りもあるが、ふだんは使わない。
- 取得先の ID が登録簿にない（加入者の `source_id` が古いなど）ときは、取得先を呼ばずに拒否する（`VECTOR_SOURCE_UNKNOWN`）。

### 7.2 取得先の登録簿

ファイル（`RADIUS_SOURCES_FILE`。JSON）に置き、`SIGHUP` で読み直す（設計概要の決定事項 3）。例は `deployments/sources/sources.example.json`、置き方は運用ガイドの 3 章。

| 項目 | 必須 | 内容 |
|------|------|------|
| `id` | 必須 | 取得先の ID（英小文字・数字・`-`、1〜32 文字、先頭は英小文字か数字）。加入者の `sourceId` が指す。重ならない |
| `name` | 任意 | 表示名（省くと `id`） |
| `baseUrl` | 必須 | `https://<ホスト>[:<ポート>]/…/nudm-ueau/v1`（契約 §5）。平文の HTTP、利用者情報・クエリ・フラグメントは誤り |
| `clientCertFile`・`clientKeyFile` | 必須 | aka-radius のクライアント証明書と鍵（PEM） |
| `serverCaFile` | 必須 | 取得先のサーバー証明書を確かめる CA（PEM、複数可。aka-vecgen では AV 用の自己署名のサーバー証明書そのもの） |
| `timeout` | 任意 | 要求 1 回のタイムアウト（Go の書き方。100ms〜30s、既定 `3s`） |

- 知らない項目は綴りの誤りとして拒否する。ファイルの中のパスが相対なら、登録簿のファイルのディレクトリから見る（compose は `deployments/sources/` をディレクトリごと読み取り専用でマウントする。D-08）。
- 読み込むときに、証明書と鍵の組とサーバーの CA を読み、取得先ごとのクライアントを作る。1 件でも誤りがあれば、全体を誤りにする。

| 時 | 誤りのとき |
|----|-----------|
| 起動 | 終了する（`SOURCES_LOAD_ERR`） |
| `SIGHUP` | 前の登録簿のまま続ける（`SOURCES_RELOAD_ERR`） |

- 読み直しで消える取得先があれば、取得先ごとの加入者の数（`cnt:src:{id}`）を読み、0 でない取得先を消す登録簿は断る（`SOURCES_RELOAD_ERR`。設計概要 §7.1）。数を読めないときも断る。先に加入者の `sourceId` を変えるか、加入者を消す。
- 読み直しが通ったら、全部の取得先のクライアントを作り直す（遮断器は閉じた状態から。古い接続は閉じる）。読み直しは 1 つずつ行い、処理中の要求は前のクライアントで終わる。
- admin も同じファイルを読み取り専用で読み、取得先の ID の確かめと `/sources` に使う（鍵は読まない。D-13）。

### 7.3 接続

| 項目 | 内容 | 理由 |
|------|------|------|
| 認証 | mTLS。登録簿のクライアント証明書を出す | 契約の決定事項（mTLS だけ） |
| サーバーの確かめ | 登録簿の CA のチェーンとホスト名（SAN）。システムの CA の束は使わない | 契約 §5 |
| TLS | 1.2 以上 | — |
| HTTP | HTTP/1.1（HTTP/2 は使わない）、keep-alive | 契約 §5（HTTP/2 は任意） |
| 何もしない接続 | 取得先ごとに 64 まで、50 秒で閉じる | 取得先は 60 秒は閉じない（契約 §5）ので、それより短くする |
| プロキシ | 使わない | 取得先へは直接つなぐ |
| タイムアウト | 取得先ごとの `timeout`（既定 3 秒）。接続と TLS のハンドシェイクを含む | 契約 §11.1 |
| 再試行 | しない | RADIUS の再送に任せる（契約 §11.1） |

- aka-vecgen とは、同じノードの共有の Docker ネットワーク（`aka-av`）で `https://aka-vecgen:8443/nudm-ueau/v1` につなぐ（`docker-compose.aka-av.yml`。D-08）。

### 7.4 要求

| 項目 | EAP-AKA | EAP-AKA' |
|------|---------|----------|
| パス | `POST {baseUrl}/imsi-{IMSI}/hss-security-information/eap-aka/generate-av` | `…/eap-aka-prime/generate-av` |
| `hssAuthType` | `EAP_AKA` | `EAP_AKA_PRIME` |
| `numOfRequestedVectors` | 1 | 1 |
| `anId` | 送らない | ネットワーク名 |
| `resynchronizationInfo` | 再同期のときだけ（`rand`、`auts`。16 進） | 同左 |

- ヘッダーは `Content-Type: application/json`、`Accept: application/json, application/problem+json`、`X-Trace-ID`（§7.8）。
- 1 回の認証で 1 ベクター、再同期のときにもう 1 回。先取りしない（契約 §7）。

### 7.5 応答の確かめ

200 の本文を次のとおり確かめ、合わなければ契約違反にする（契約 §6.3、R4）。

| 確かめること | 内容 |
|-------------|------|
| 大きさ | 64 KiB まで（ベクター 1 つの応答は 1 KiB に満たない） |
| 要素の数 | `hssAuthenticationVectors` がちょうど 1 つ |
| `avType` | 要求の `hssAuthType` と同じ |
| 値の長さ | `rand`・`autn` 16 バイト、`xres` 4〜16 バイト、`ck`・`ik`（EAP-AKA' は `ckPrime`・`ikPrime`）16 バイト。16 進（大文字も受ける） |

- 知らない項目は無視する。

### 7.6 結果の分類（契約 §9.3）

| 取得先の結果 | 分類（`source.Kind`） | ログ | 遮断器 |
|-------------|----------------------|------|--------|
| 200 で形が合う | 成功 | — | 成功 |
| 403（ProblemDetails つき） | 確定した拒否 | `VECTOR_REJECTED`（WARN） | 数えない |
| 400・501（ProblemDetails つき） | 確定した拒否 | `VECTOR_REJECTED`（ERROR。許していない `anId` などの設定の食い違い） | 数えない |
| 500・503、接続・TLS の失敗、タイムアウト | 一時的な誤り | `VECTOR_TEMPORARY_ERR` | 失敗 |
| 200 で形が合わない、本文（`cause`）のない 400・403・501、契約にないステータス | 契約違反 | `VECTOR_CONTRACT_VIOLATION` | 失敗 |
| 遮断器が開いている（半開きで枠を超えたときも） | — | `VECTOR_CIRCUIT_OPEN` | — |
| 加入者に取得先がない、登録簿にない取得先 | — | `VECTOR_SOURCE_UNKNOWN` | — |
| 加入者の取得先を読めない | — | `VECTOR_SOURCE_LOOKUP_ERR` | — |

- どの誤りでも、その認証は EAP-Failure の Access-Reject で拒否し、`eap:` を消す。応えずに再送を待つことはしない（設計概要 §7.2）。
- ログには取得先の ID（`source_id`）、`http_status`、ProblemDetails の `cause`、分類の理由（`reason`。例 `timeout`、`avType mismatch`）、`latency_ms` を出す。値（鍵、ベクター）は出さない。
- 本PoC の 404（`VECTOR_IMSI_NOT_FOUND`）の扱いはなくした。取得先は未登録・止めてある加入者にも 403 を返す（契約 R5）。

### 7.7 遮断器

取得先ごとに 1 つ持つ（gobreaker。設計概要 §7.2）。

| 設定 | 値 | 内容 |
|------|----|------|
| 開く条件 | 連続 5 回の失敗 | 一時的な誤りと契約違反を失敗に数える。確定した拒否は数えない（取得先の障害ではないため） |
| 閉じている間の数え直し | しない（`Interval` 0） | 連続の失敗の数は成功すればゼロに戻る。数え直すと、タイムアウトのように 1 回に数秒かかる失敗が間隔の中で 5 回に届かず、いつまでも開かない（段階 2-2 で分かった） |
| 半開きにするまで | 30 秒 | — |
| 半開きで通す数 | 3 | 3 回続けて成功すれば閉じる。1 回でも失敗すれば開き直す。枠を超えた要求は `VECTOR_CIRCUIT_OPEN` で拒否する |

- 状態が変わると `CB_OPEN`（WARN）・`CB_HALF_OPEN`・`CB_CLOSE`（`source_id`、`from`、`to`）を出す。
- auth は遮断器の状態を Valkey の `stat:sources`（JSON。取得先ごとの `state`・`since` と報告の時刻 `reportedAt`）に、状態が変わったときと 30 秒ごとに書く。admin が `/status` と `/sources` に出す（遮断器は auth のプロセスの中にあるため。段階 2-5 の K4）。書けなければ `SOURCES_STATUS_WRITE_ERR` を最初の 1 回だけ出す。報告は丸ごと置き換えるので、登録簿から消えた取得先は報告からも消える。

### 7.8 トレースID

- 取得先への要求の `X-Trace-ID` に、認証のトレースID（§5.2。UUID の 36 文字）をそのまま入れる（契約 §11.2）。aka-vecgen はこの値をログの `trace_id` に残すので、auth と取得先のログを同じ値でたどれる（運用ガイドの 9.3）。

### 7.9 接続の確かめ（`sources check`）

- コマンド `aka-radius sources check`（auth のコンテナで `docker compose run --rm --no-deps auth sources check`）は、登録簿を起動と同じ規則で読み、取得先ごとに証明書の期限（30 日より近ければ警告）とクライアント証明書のフィンガープリントを出し、接続を確かめる（設計概要 §12、段階 2-5 の K6）。
- 接続の確かめは、遮断器を通さずに基底の URL へ GET を 1 回送り、HTTP の応答が返るかを見る（応答の状態は問わない）。TLS 1.3 では、取得先がクライアント証明書を断ったことはハンドシェイクの後でしか分からないため、ハンドシェイクだけでは足りない。

### 7.10 契約の改修（R1〜R7）との対応

| # | 契約 §16.2 の改修 | auth の作り |
|---|-----------------|------------|
| R1 | EAP-AKA' は `EAP_AKA_PRIME` と `anId` | §7.4 |
| R2 | CK'・IK' を受け取り、MK 以降を導出。AT_KDF_INPUT は `anId` と同じ値 | §6.8 |
| R3 | ネットワーク名の置き場所、方式の切り替え | 全体で 1 つ（`RADIUS_EAP_AKA_PRIME_NETWORK_NAME`）。NAK による切り替えは扱わない（§1.4） |
| R4 | 応答の要素の数・`avType`・値の長さ | §7.5 |
| R5 | 結果の分類を §9.3 に | §7.6 |
| R6 | 再同期の上限 | 1 回（§6.9） |
| R7 | 登録簿にタイムアウト、mTLS に限る | §7.2・§7.3 |

### 7.11 ログ

| `event_id` | レベル | 内容 |
|-----------|--------|------|
| `SOURCES_LOADED`・`SOURCES_RELOADED` | INFO（空なら WARN） | 登録簿を読んだ・読み直した |
| `SOURCES_LOAD_ERR`・`SOURCES_RELOAD_ERR` | ERROR | 登録簿の誤り |
| `SOURCES_STATUS_WRITE_ERR` | WARN | 遮断器の状態を報告できない |
| `VECTOR_REJECTED`・`VECTOR_TEMPORARY_ERR`・`VECTOR_CONTRACT_VIOLATION`・`VECTOR_CIRCUIT_OPEN`・`VECTOR_SOURCE_UNKNOWN`・`VECTOR_SOURCE_LOOKUP_ERR`・`VECTOR_UNKNOWN_ERR` | WARN / ERROR | ベクターの取得の誤り（§7.6） |
| `CB_OPEN`・`CB_HALF_OPEN`・`CB_CLOSE` | WARN・INFO | 遮断器の状態の変化 |

---

## ■セクション8: 認可

### 8.1 判定の位置

- 加入者の有無・状態・テナントの刻印・認可ポリシーのルールを、**ベクターを取る前**（IMSI が分かった最初の要求）に確かめる（設計概要の決定事項 4）。どれかに当たれば、取得先を呼ばずに EAP-Failure の Access-Reject を返す。
- IMSI が分かるのは、永続 ID を受けたとき、仮名を鍵で戻したとき（§6.12）、高速再認証の文脈を取り出したとき（§6.13）の 3 つで、どの場合も同じ判定（`engine.authorize`）を通す。高速再認証はベクターを取らないが、判定は省かない（AKA-Reauthentication を送る前に行う）。
- 拒否する IMSI で取得先を呼ばないので、取得先の SQN を進めない。未登録の IMSI を総当たりされても取得先に負荷がかからない。本PoC は Challenge の検証の後に評価していたので、停止中・未登録でもベクターを取っていた。
- Access-Accept の前に、状態だけもう一度確かめる（§8.6）。

### 8.2 判定の順

| 順 | 確かめること | 当たったとき（`event_id`） |
|----|-------------|--------------------------|
| 1 | `sub:{imsi}` がある | `AUTH_SUBSCRIBER_NOT_FOUND`（WARN） |
| 1' | `sub:` の形が正しい（`state`・`source_id`・`rules` が読める） | `AUTH_SUBSCRIBER_INVALID`（ERROR） |
| 1'' | Valkey から読める | `AUTH_SUBSCRIBER_LOOKUP_ERR`（ERROR） |
| 2 | `state` が `active` | `AUTH_SUBSCRIBER_INACTIVE`・`AUTH_SUBSCRIBER_TERMINATED`（WARN） |
| 3 | 信頼する刻印が 1 つだけあり、値が 10 進の 1 以上の数（§8.4） | `AUTH_STAMP_MISSING`・`AUTH_STAMP_MULTIPLE`・`AUTH_STAMP_INVALID`（WARN）、`AUTH_STAMP_LOOKUP_ERR`（ERROR） |
| 4 | テナント・NAS-Identifier・SSID がすべて一致するルールがある（§8.5） | `AUTH_POLICY_DENIED`（WARN。`tenant_id`、`nas_identifier`、`ssid`） |

- 通ったら、取得先の ID・テナント・ルールの番号・VLAN・Session-Timeout を `eap:` に書き（§6.6）、ベクターを取る（§7）。
- ID を求めた会話（§6.4）では、AT_IDENTITY で永続 ID か読める仮名を受けた時点で判定する。
- 高速再認証では、通った後にさらに、テナントとルールの番号をフル認証のとき（文脈の値）と比べる。違えば拒否ではなくフル認証にする（§6.13）。同じなら、ベクターを取らずに AKA-Reauthentication を送る。

### 8.3 加入者のデータ

`sub:{imsi}`（Hash。D-02）のうち、auth が使う項目:

| 項目 | 内容 |
|------|------|
| `state` | `active` / `inactive` / `terminated`（規則は aka-vecgen と同じ。設計概要 §6.2） |
| `source_id` | 取得先の登録簿の ID |
| `rules` | 認可ポリシーのルールの配列（JSON。1〜32 件） |
| `cui_mode`、`cui_value` | CUI の設定。`cui_mode` が `fixed` で `cui_value` があれば固定（その値を返す）。項目がなければ回転（§8.8）。判定には使わない |

- 加入者は管理API（aka-provisioner から）で登録・変更する（D-13）。auth は読むだけ。
- 本PoC の形の `sub:`（鍵と SQN）は移し替えない。`state` や `source_id` のない `sub:` は、ベクターを取らずに拒否する（段階 2-3 の G2）。

### 8.4 刻印

| 手順 | 内容 |
|------|------|
| 取り出し | Vendor-Specific（26）のうち Vendor-Id が `RADIUS_STAMP_VENDOR_ID` のものから、Vendor-Type が `RADIUS_STAMP_VENDOR_TYPE` の属性の値をすべて取り出す（RFC 2865 §5.26 の形。1 つの Vendor-Specific に複数あってもよい。形の壊れた Vendor-Specific は、その後ろを読まない） |
| 信頼の印 | 刻印があれば、送信元の `client:{ip}` の `trust_stamp` を読む。`1` でなければ（登録のない送信元を含む）刻印はないものとして扱う（`AUTH_STAMP_UNTRUSTED`、DEBUG）。読めなければ拒否（`AUTH_STAMP_LOOKUP_ERR`） |
| 数 | 0 なら拒否（`AUTH_STAMP_MISSING`。ルールはどれもテナントを持つため）、2 つ以上なら拒否（`AUTH_STAMP_MULTIPLE`） |
| 値 | 10 進の数字だけで 1 以上（`int64`）。違えば拒否（`AUTH_STAMP_INVALID`） |

- 刻印はエッジ（radsecproxy）が付ける（設計概要の決定事項 4）。RADIUS クライアントはエッジのトンネルの IP だけで、`trust_stamp` はコマンド `client add -trust-stamp true` で付ける（運用ガイドの 4 章）。
- Vendor-Id・Vendor-Type はエッジの設定と同じにする。起動のログと `/status` で確かめられる。
- acct も同じ部品（`radiussrv.VendorAttributes`・`ParseTenantStamp`）で刻印を読む（D-10）。

### 8.5 ルールの評価

`subscriber.Match` が、ルールの配列を順に見て、次がすべて一致した最初のルールを採る。一致しなければ拒否する（本PoC の `default` はなくした。設計概要の決定事項 5）。

| ルールの項目 | 一致の条件 |
|-------------|-----------|
| `tenantId` | 刻印のテナントの ID と等しい |
| `nasId` | `*` か、NAS-Identifier と完全一致（大文字と小文字を区別する） |
| `ssids` | `*` を含むか、SSID のどれかと一致（大文字と小文字を区別しない） |

- SSID は Called-Station-Id の最初の `:` より後ろ（`:` がなければ全体。本PoC と同じ）。
- ルールの値の範囲（NAS-Identifier 253 バイト、SSID 32 バイト・32 個、VLAN 1〜4094、Session-Timeout 1〜86400 秒、`*` はほかの SSID と混ぜない）は登録のときに管理API が確かめる（D-13、設計概要 §17.1 の「段階 2-3 で決めたこと」）。
- ルールのテナントを台帳の所属のテナントに限るのは aka-ossbss の役目で、auth はルールのとおりに評価する。

### 8.6 Accept の前の再確認

- Challenge の応答の AT_MAC・AT_RES（高速再認証では AKA-Reauthentication の応答の AT_MAC とカウンター）が正しかったら、Access-Accept の前に `sub:{imsi}` をもう一度読み、`active` でなければ拒否する（§8.2 の 1〜2 と同じログ）。判定から応答までの数秒の間に止めた場合のため（設計概要 §8.1 の 6）。フル認証と高速再認証で同じ処理である（§6.13 の「受理の共通化」）。
- このとき読んだ加入者の CUI の設定を、返す Chargeable-User-Identity の決定に使う（§8.8）。
- 刻印とルールはもう一度は評価しない（判定のときの値を `eap:` から使う）。

### 8.7 Access-Accept の属性

| 属性 | 値 |
|------|----|
| EAP-Message | EAP-Success（Identifier は直前の EAP-Response と同じ。§5.6） |
| MS-MPPE-Recv-Key | MSK の先頭 32 バイト（RFC 2548 の形で暗号化。Request Authenticator を使う） |
| MS-MPPE-Send-Key | MSK の次の 32 バイト |
| Class | セッションの UUID（acct が Accounting でセッションを引く） |
| Tunnel-Type・Tunnel-Medium-Type・Tunnel-Private-Group-Id | 13（VLAN）・6（IEEE 802）・ルールの `vlanId`（タグ 0）。ルールに VLAN があるときだけ |
| Session-Timeout | ルールの `sessionTimeout`。あるときだけ |
| Chargeable-User-Identity | 加入者の設定で決めた値（回転か固定）。返す条件に合うときだけ（§8.8） |
| Proxy-State、Message-Authenticator | §5.5・§5.3 |

- 高速再認証の Access-Accept も同じ属性である。MSK は高速再認証で導出した新しい値（§6.13）、Class は新しく作ったセッションの UUID、VLAN と Session-Timeout は高速再認証の判定で採ったルール（フル認証のときと同じ番号）の今の値になる。Chargeable-User-Identity も、フル認証と同じ決め方で返す（§8.8）。
- 次の仮名と再認証 ID は EAP の中（AT_ENCR_DATA）で渡す。RADIUS の属性には載せない（User-Name も返さない）。EAP-Key-Name は付けない（§1.4）。
- Session-Timeout を、高速再認証の期限（`RADIUS_REAUTH_MAX_AGE`）や回数に合わせて自動で決めることはしない。端末が認証し直す間隔は、ルールの `sessionTimeout` と AP・端末の動きで決まる。

### 8.8 Chargeable-User-Identity（`internal/cui`）

Access-Accept に Chargeable-User-Identity（RFC 4372。以下 CUI）を返す。あわせて Access-Request の Operator-Name（RFC 5580）を読む。値の形の細部、さかのぼれる期間、入れなかったものは設計概要 §8.7 にあり、ここには auth の動きを書く。

**読み取り**（ハンドラー。§5.4）

| 読むもの | 内容 |
|---------|------|
| CUI を求める印 | Access-Request に Chargeable-User-Identity の属性が付いているか。値（NUL 1 オクテットか、前に受け取った値）は読まない |
| Operator-Name | 印字できる ASCII（空白なし）の 1〜253 オクテットのものだけ。そうでなければ、ないものとして扱う |

- 1 回の認証は複数の Access-Request でできているので、最初の Access-Request の印と Operator-Name を `eap:` の `cui_requested`・`operator_name` に残す（§6.6）。受理のときは、最後の Access-Request（受理する要求）と合わせて見る。
  - 印は、最初か最後のどちらかに付いていれば「求められた」とする。
  - Operator-Name は、最後の要求の値を使い、付いていなければ最初の要求の値を使う。
- 高速再認証の会話でも同じである（最初の要求は、再認証 ID の EAP-Response/Identity を運ぶ Access-Request）。

**返す条件**（`RADIUS_CUI`。`engine.chargeableUserIdentity`）

| 値 | 動き |
|----|------|
| `off` | 返さない |
| `requested`（既定） | 求められたときだけ返す |
| `always` | 求められていなくても返す |

- 判定（§8.2）を通って受理する認証にだけ返す。Access-Challenge・Access-Reject には付けない。
- CUI は返すだけで、判定には使わない（§1.4）。

**値の決め方**（受理のときに読み直した加入者の設定で決まる。§8.6）

| 加入者の設定 | 返す値 | CUI の鍵 | ログの `cui_kind` |
|-------------|--------|---------|------------------|
| 回転（`rotate`。既定。設定のない加入者もこれ） | CUI の鍵で作る 23 文字（先頭は `~`）。IMSI・範囲・期間から決まり、乱数を含まない | 要る | `rotate` |
| 固定（`fixed`） | 管理API で決めた値（1〜64 文字。英数字と `.` `_` `-` `@`）をそのまま | 要らない | `fixed` |
| （返さなかった） | — | — | `none` |

- **範囲**: 回転の値は、判定で読んだ刻印のテナント（`eap:` の `tenant_id`）と Operator-Name の組ごとに、別の値になる（Operator-Name がなければテナントだけ）。テナントを範囲に入れるので、あるテナントの AP がほかの相手の Operator-Name を名乗っても、その相手に返している値は得られない。
- **期間**: 回転の値は、受理の時刻を含む期間で決まる。長さは `RADIUS_CUI_PERIOD`、区切りは日本時間にそろえる（24 時間なら日本時間の 0 時）。同じ加入者・同じ範囲・同じ期間なら、何度認証しても同じ値になる。値が変わるのは区切りの後の次の認証からで、区切りの時刻に認証をし直させることはしない。
- 固定の値は、範囲によらない（Operator-Name が付いていても同じ値を返す）。返す相手は、その加入者のルールに合ったテナントの AP だけである（認証が通るのがこの場合だけなので）。
- 加入者の設定の変更（管理API の `PATCH`。D-13）は、次の受理から効く。受理のたびに加入者を読むので、auth に知らせる必要はない。高速再認証の文脈は消えない（§6.13）。
- 高速再認証の Access-Accept にも、同じ決め方で返す（受理の処理 `engine.accept` が、フル認証と共通である。§6.13）。

**返さないとき**（どの場合も Access-Accept は返す。CUI のために認証を落とすことはない）

| 場合 | ログ |
|------|------|
| 設定が `off`。`requested` で、求められていない | 出さない（`AUTH_SUCCESS`・`REAUTH_SUCCESS` の `cui_kind` が `none`） |
| 回転の加入者で、CUI の鍵を読んでいない | `CUI_SKIPPED`（DEBUG。`reason` は `no_key`）。鍵がないことは起動のときに WARN で出しているので、認証ごとには DEBUG にとどめる |
| 回転の値を作れない | `CUI_ISSUE_ERR`（ERROR） |

**返した値の記録**

- ログ `AUTH_SUCCESS`・`REAUTH_SUCCESS` に、`cui_kind` と、返した値 `cui` を出す（§6.10）。
- セッション `sess:{uuid}` に、返した値を `cui` として書く（§9.3）。管理API のセッションの一覧に出る（D-13）。
- Operator-Name は、CUI を返さなかったときも、付いていればログ（`operator_name`）とセッション（`operator_name`）に残す。
- NAS は、受け取った CUI を Accounting に付ける。acct は、その値から IMSI を決めるのに使う（D-10）。

**CUI の鍵のファイル**（`RADIUS_CUI_KEYS_FILE`。compose は `deployments/cui/keys`）

| 項目 | 内容 |
|------|------|
| 形 | 仮名の鍵のファイルと同じ（§6.12）。1 行に 1 つ、`<鍵の印 0〜15>=<64 桁の 16 進>`。最後の行の鍵で値を作り、ほかの行の鍵は値を戻すだけに使う |
| 使う鍵 | ファイルの鍵そのものではなく、そこから HKDF-SHA256 で導いた鍵（仮名の鍵と同じファイルを置かれても、仮名と CUI が同じ鍵にならない） |
| 読む時 | 起動のとき（§3.2）と `SIGHUP`（§3.4）。読み直しは鍵の組をまるごと差し替える |
| ないとき | ファイルがなくても、鍵が 1 行もなくても（空、コメントだけ。置いただけのファイル）、鍵なしとして起動する。回転の加入者に CUI を返さず、固定の加入者には返す（§3.1 の表）。起動しないのは、形が違う・読めないときだけ |
| 置き方 | ディレクトリ `deployments/cui/` を auth・acct・admin に読み取り専用でマウントする（D-08）。中身は git で管理しない |

- auth は値を作るだけで、戻さない。値から加入者を引くのは、acct（Accounting の IMSI。D-10）、admin（管理API の `GET /cui/lookup`。D-13）、ノードの上のコマンド `aka-radius cui decode` である。
- 鍵を足す（最後の行に新しい鍵を書いて `SIGHUP`）と、その時から回転の値が全部変わる。前の鍵の行を残している間は、前の値も戻せる。
- 鍵の行はコマンド `aka-radius cui-key gen -indicator <鍵の印>` で作る（鍵そのものなので、画面に出さずにファイルに直接足す）。ファイルの検査は `aka-radius cui-key check`（鍵の数と、値を作るのに使う鍵の印を出す。鍵の値は出さない）。
- 鍵のファイルは Valkey のバックアップに入らないので、別に保管する。失うと、それまでの回転の値は戻せなくなる（固定の値には影響しない。新しい鍵で始めれば、CUI は返し続けられる。設計概要 §8.7）。

**ログ**

| `event_id` | レベル | 内容 |
|-----------|--------|------|
| `CUI_KEYS_LOADED`・`CUI_KEYS_RELOADED` | INFO | CUI の鍵のファイルを読んだ・読み直した（`cui_keys_file`、`count`、`issuing_indicator`） |
| `CUI_KEYS_NONE` | WARN / INFO | CUI の鍵がない（鍵のファイルがないか、鍵が 1 行もない）。CUI を返す設定（`requested`・`always`）で、前に読んだ鍵もなければ WARN、そうでなければ INFO（`keeps_previous`） |
| `CUI_KEYS_LOAD_ERR` | ERROR | CUI の鍵のファイルの形が違う・読めない（起動のときは終了、読み直しは前の鍵のまま） |
| `CUI_SKIPPED` | DEBUG | CUI の鍵がないので、回転の値を返さなかった（`trace_id`、`reason`） |
| `CUI_ISSUE_ERR` | ERROR | 回転の値を作れない（返さずに Accept は返す。`trace_id`） |

`event_id` と項目の正は D-04。

---

## ■セクション9: セッションと利用の集計

### 9.1 概要

| データ | auth がすること | 相手 |
|--------|----------------|------|
| EAP の会話（`eap:{traceId}`） | 作る・書き足す・消す（§6.6） | auth だけ |
| セッション（`sess:{uuid}`）と索引 | Accept で作る（§9.3。フル認証でも高速再認証でも） | acct が更新・削除、admin が読む |
| 利用の集計（`usage:`） | Accept で `auth_ok`（フル認証）か `reauth_ok`（高速再認証）を足す（§9.4） | acct が足す、admin が読む |
| 高速再認証の文脈（`reauth:`） | Accept で置く、再認証 ID を受けたら取り出して消す（§6.13） | admin が消す・数える。加入者の書き換えの Lua が消す |
| 加入者（`sub:`）、RADIUS クライアント（`client:`）、取得先ごとの数（`cnt:src:{id}`） | 読むだけ | admin とコマンドが書く |
| 遮断器の状態（`stat:sources`） | 書く（§7.7） | admin が読む |

キーと項目の詳細は D-02 と設計概要 §6.1。

### 9.2 Valkey のキー（auth が触るもの）

| キー | 型 | TTL | 読み書き |
|------|----|-----|---------|
| `client:{ip}` | Hash | なし | 読む（`secret`、`trust_stamp`） |
| `sub:{imsi}` | Hash | なし | 読む |
| `cnt:src:{id}` | String | なし | 読む（登録簿の読み直しのとき） |
| `eap:{traceId}` | Hash | 60 秒（書くたびに延ばす） | 読み書き |
| `sess:{uuid}` | Hash | 24 時間 | 作る |
| `idx:sess:imsi:{imsi}`・`idx:sess:tenant:{id}` | Sorted Set | なし（期限はスコア） | 足す |
| `usage:{yyyymmdd}:{tenantId}:{imsi}`・`usage:idx:{yyyymmdd}` | Hash・Sorted Set | その日の始まりから 8 日 | 足す |
| `reauth:{再認証 ID}`・`reauth:imsi:{imsi}` | Hash・String | フル認証からの残りの時間（`RADIUS_REAUTH_MAX_AGE` まで） | 置く、取り出して消す |
| `reauth:index` | Sorted Set | なし（期限はスコア） | 足す、外す |
| `stat:sources` | String（JSON） | なし | 書く |

- 仮名は Valkey に置かない（対応表を持たない。§6.12）。仮名の鍵は鍵のファイルにあり、Valkey には入れない。
- 回転の CUI も対応表を持たず、CUI の鍵は鍵のファイルにある（§8.8）。auth が CUI のために触るのは、`sub:{imsi}` の `cui_mode`・`cui_value`（読む）と、`sess:{uuid}` の `cui`・`operator_name`（作るときに書く）だけである。固定の値から加入者を引く索引（`cui:fixed:{値}`）は、加入者を書き換える Lua（admin）が保ち、auth は触らない。

### 9.3 セッションの作成

- Accept のときに、セッションの UUID を採番し、`internal/sessions` の `Create` で次を 1 つのトランザクション（MULTI）で書く（設計概要 §10.1）。
  - `sess:{uuid}` に `imsi`・`tenant_id`・`nas_ip`（送信元。エッジのトンネルの IP）・`nas_identifier`・`start_time`・`last_update` を書き、期限を 24 時間後にする。Access-Accept で返す CUI（`cui`）と、Access-Request の Operator-Name（`operator_name`）は、あるときだけ書く（§8.8）。
  - `idx:sess:imsi:{imsi}` と `idx:sess:tenant:{tenantId}` に、スコアを期限の時刻（Unix 秒）にして足す。
- Calling-Station-Id・Accounting の累計などは acct が Accounting で書き足す（D-10）。期限の延長、Stop での削除、期限切れの索引の掃除も acct が行う。
- セッションを作れなければ、Accept を返さずに拒否する（`SESSION_CREATE_ERR`）。Class で引けないセッションを NAS に渡さないため。
- 高速再認証の Accept でも、同じように新しいセッション（新しい UUID と Class）を作る。前のフル認証や高速再認証のセッションは引き継がず、消しもしない（acct が Stop で消すか、期限で消える）。`imsi` は文脈の IMSI、`tenant_id` は高速再認証の判定で読んだ刻印のテナントである。
- セッションの `imsi` は、仮名や再認証 ID で認証した端末でも IMSI である。AP が Accounting の User-Name に仮名・再認証 ID を写してきても、acct は Class のセッションで IMSI を決められる（D-10）。

### 9.4 利用の集計の `auth_ok` と `reauth_ok`

- Accept のときに、`usage:{日}:{テナント}:{IMSI}` の項目を 1 足し、その日の索引 `usage:idx:{日}` に足す（課金レコード §5.2、段階 2-4 の J7）。日は受け取った時刻の日本時間の日付。キーはその日の始まりから 8 日で消える。

| 受理の種類 | 足す項目 | 管理API の `/usage` |
|-----------|---------|---------------------|
| フル認証（AKA-Challenge の応答を確かめた。仮名で始まった認証と、AT_COUNTER_TOO_SMALL からフル認証に落ちた認証を含む） | `auth_ok` | `authOk` |
| 高速再認証（AKA-Reauthentication の応答を確かめた） | `reauth_ok` | `reauthOk` |

- `auth_ok` はフル認証の成功だけを数える（Access-Accept のたびではない）。課金レコードの「認証の成功」は `auth_ok` のままで、高速再認証は数えない（設計概要 §10.2）。高速再認証の回数は `reauth_ok` で別に見られる。
- 書けなくても Accept は返す（`USAGE_WRITE_ERR`）。利用者の認証を、集計の都合で止めないため。

### 9.5 Valkey に届かないとき

| 場面 | 動き |
|------|------|
| 共有シークレットを引く | 予備の共有シークレットがなければ捨てる（§4.2） |
| 加入者・信頼の印を読む | 拒否（`AUTH_SUBSCRIBER_LOOKUP_ERR`・`AUTH_STAMP_LOOKUP_ERR`） |
| `eap:` を読み書きする | 拒否（`EAP_CTX_*`） |
| セッションを作る | 拒否（`SESSION_CREATE_ERR`） |
| `auth_ok`・`reauth_ok` を足す | Accept は返す（`USAGE_WRITE_ERR`） |
| 高速再認証の文脈を取り出す | 高速再認証をせず、フル認証にする（`REAUTH_STORE_ERR`、`REAUTH_FALLBACK` の `store_error`。ただし、その先の `eap:` の読み書きも失敗すれば拒否になる） |
| 高速再認証の文脈を置く | Accept は返す（`REAUTH_STORE_ERR`。次はフル認証になる） |
| 遮断器の状態を報告する | 続ける（`SOURCES_STATUS_WRITE_ERR`） |
| healthcheck | 503（compose が unhealthy にする） |

- コマンドのタイムアウトは 2 秒で、要求の期限（§4.4）の中で終わる。go-redis の再接続に任せ、アプリは再試行しない（エッジの再送に任せる）。

### 9.6 ログ

| `event_id` | レベル | 内容 |
|-----------|--------|------|
| `SESSION_CREATE_ERR` | ERROR | セッションを作れない |
| `USAGE_WRITE_ERR` | ERROR | `auth_ok`・`reauth_ok` を足せない |
| `REAUTH_STORE_ERR` | ERROR / WARN | 高速再認証の文脈を読めない・置けない（§6.10） |
| `VALKEY_CONN_ERR` | ERROR | 起動のときに Valkey につながらない |
| `HEALTH_VALKEY_ERR`・`HEALTH_SERVE_ERR` | WARN・ERROR | healthcheck の口 |
| `SYS_LISTEN_ERR` | ERROR | 待ち受けを始められない |

---

## 改訂履歴

| 版数 | 日付 | 内容 |
|------|------|------|
| r1 | 2026-01-12 | 初版作成 |
| r2 | 2026-01-12 | D-03 r3との整合: 状態定義をNEW/WAITING_IDENTITY/IDENTITY_RECEIVED/WAITING_VECTOR/CHALLENGE_SENT/RESYNC_SENT/SUCCESS/FAILUREに変更、状態遷移図をD-03準拠に更新、Post-Auth Policy評価のデフォルトポリシー分岐を反映。AT_BIDDINGのPoC非サポートを明記（RFC 9048準拠）。CK/IK非保存方針（セキュリティ）を追記。セクション9.2.1のStage定数をセクション6.5.1の状態定義に統一。 |
| r3 | 2026-01-18 | IMSIマスキング設定追加: セクション3.1に環境変数LOG_MASK_IMSI追加、セクション3.2/10.3.1の設定構造体更新、セクション3.5新設（マスキング仕様・実装・適用箇所）、関連ドキュメント参照バージョン更新 |
| r4 | 2026-01-20 | UUID仕様明記: セクション1.6にSession UUID用語追加、セクション8.6.4にRFC 4122準拠フォーマット・生成パッケージ・Acct Server連携を追記 |
| r4 | 2026-01-20 | セッション管理セクション追加（セクション9新設）、UUID仕様明記（RFC 4122準拠、36文字）、IMSIマスキング対応 |
| r5 | 2026-01-21 | 互換性エイリアス削除: セクション9.2.1から旧仕様の互換性エイリアス（StageIdentity, StageChallenge）を削除。新規実装では新状態定数のみを使用する方針に統一。 |
| r6 | 2026-01-26 | インフラ基盤統一: セクション2.6新設（Dockerfile方針 - ベースイメージdebian:bookworm-slim、curl/ca-certificates導入）、環境変数RADIUS_SECRETの統一に関する注記追加。これに伴い、旧 2.6 ファイル別責務詳細 のセクション番号を 2.7 に移行。 |
| r7 | 2026-01-27 | API接続設計統一: VECTOR_API_URL環境変数の説明にD-03参照と設定例を追加、関連ドキュメント版数更新（D-03 r3→r4） |
| r8 | 2026-01-27 | ヘルスチェック整合性修正: セクション2.6.1 Dockerfileに`procps`パッケージ追加、セクション2.6.3必須パッケージに`procps`追記（pgrep用） |
| r9 | 2026-02-18 | ディレクトリ構造全面更新、ポリシー評価ロジック更新、関連ドキュメント版数更新 |
| r10 | 2026-10-04 | 既存記載の実装との不一致を修正: Vector Gateway 404時のevent_idを `AUTH_IMSI_NOT_FOUND` → `VECTOR_IMSI_NOT_FOUND` に修正（§3.5.4、§7.8.3）、§7.8.3の呼び出し元でのevent_id表を実装（engine.go `logVectorError`）に合わせて更新（`VECTOR_CONN_ERR` / `VECTOR_CB_OPEN` / `VECTOR_UNKNOWN_ERR` 追加、HTTPクライアント層との2行出力を注記）、§7.8.1に403/409を追加、§7.10のCBログ属性を実装に合わせて修正（`CB_CLOSE` の `recovery_time_ms` 削除、`failure_count` は常に0）、§7.4.2のエラー応答例（404）のdetailを実装の文言に修正、関連ドキュメント版数更新（D-01 r10、D-03 r6、D-04 r19、D-06 r7、D-08 r14、D-12 r5、E-02 r3）。D-04 r19 の event_id 全面整合に合わせて修正（§3.5.4 マスキング適用表・実装例の `AUTH_OK` を `AUTH_SUCCESS`（属性 `trace_id`, `imsi`, `session_id`）に修正し実装にない `SESSION_CREATED` を削除、imsi を出力する event_id を追加、§4.6 の `AUTH_OK` を `AUTH_SUCCESS` に修正、§5.2 Secret解決ログに `RADIUS_IP_EXTRACT_ERR` / `RADIUS_SECRET_ERR` を追加、§5.10 の `RADIUS_AUTH_ERR` / `RADIUS_UNKNOWN_CODE` を `PKT_MA_INVALID` / `PKT_UNKNOWN_CODE` に修正し `PKT_RECV` の属性を `code` に修正、`PKT_NO_EAP` / `PKT_DROP` / `PKT_SEND_ERR` / `EAP_ENGINE_ERR` / `RADIUS_STATUS_OK` / `RADIUS_STATUS_AUTH_FAIL` を追加、§6.5.3 の `EAP_INVALID_STATE` を `EAP_STATE_ERR` / `EAP_UNEXPECTED_IDENTITY` に修正、§6.10 の `EAP_PSEUDONYM_FALLBACK` を削除（専用ログなし）、§8.7〜§8.10 の `POLICY_PARSE_ERR` を `AUTH_POLICY_NOT_FOUND` に統合し `AUTH_POLICY_NOT_FOUND` / `AUTH_POLICY_DENIED` を WARN・実装の属性に修正、§9.5.3 の `EAP_CONTEXT_NOT_FOUND` / `ACCT_SESSION_EXPIRED` を `EAP_CTX_NOT_FOUND` / `ACCT_SESSION_NOT_FOUND` に修正、§9.8.2/§9.9 の `EAP_CONTEXT_NOT_FOUND` / `EAP_CONTEXT_INVALID` / 実行時 `VALKEY_CONN_ERR` / `SESSION_CREATED` / `VALKEY_CONN_RESTORED` を実装の event_id に修正、起動時 `VALKEY_CONN_ERR` の msg を実装に合わせ、`slog.With` による trace_id 付与の記述を D-04 §4.1 に合わせて修正） |
| r11 | 2026-10-04 | ログのIMSIマスク漏れ修正の反映: §3.5.2にUser-Name（EAP Identity）のマスク規則（pkg/logging.MaskUserName）を追記、§3.5.3の実装を pkg/logging の MaskIMSI / MaskUserName を使う認証エンジンのラッパーメソッド（maskIMSI / maskUserName）に更新、§3.5.4適用箇所にEAP_UNSUPPORTED_TYPE / EAP_IDENTITY_INVALIDの `user_name` を追加し「マスクせず出力」の注記を修正。関連ドキュメント参照版数更新（D-04 r19→r20、D-06 r7→r8）。あわせて、廃止済みの internal/logging（mask.go）のパッケージ構成記載を削除し、pkg/logging を使う旨に修正 |
| r12 | 2026-10-04 | §9.5 のセッションTTL超過時の Acct Server の挙動を、Interim 時も `ACCT_SESSION_NOT_FOUND` を出力し不在のキーを作らない実装に合わせて修正 |
| r13 | 2026-10-04 | ポリシーの `nas_id` で `"*"` を任意の NAS に一致させた実装修正の反映（セクション8）: 8.3.2/8.3.3 のルール構造・8.4.2 と 10.4.3 の `PolicyRule` 型・8.5 の評価入力・評価ロジック・注意点・8.6.1 の注記・8.8 の NAS-ID/SSID 不在時の扱い・8.11 を、実装の構造（`nas_id` / `allowed_ssids` / `vlan_id` / `session_timeout`）と評価（`nas_id` は `"*"` 単独で任意の NAS に一致・部分一致なし・それ以外は完全一致、`allowed_ssids` は `"*"` で全SSID・大文字小文字無視、両方に一致した最初のルールで許可、VLAN・Session-Timeout は一致したルールから付与）に修正。r9 で記載した `ssid` / `action` / `time_min` / `time_max` によるルール評価は実装に存在しないため削除。関連ドキュメントの D-02 参照版数を更新（r10→r15） |
| r14 | 2026-10-04 | trace_id の認証単位での引き継ぎ・LOG_LEVEL 対応の実装修正の反映: §4.2 / §4.3 / §4.4 / §5.3 / §5.9 の Trace ID 生成を「決定（`resolveTraceID`）」に修正し、§5.3 に決め方（2回目以降の Access-Request は UUID 形式の State 属性をそのまま Trace ID とし、State がない・UUID 形式でない場合と Access-Request 以外は新規 UUID を生成）と、ハンドラー層のログ・エンジンのログ・X-Trace-ID が1回の認証を通して同じ値になる旨を追記、§7.7.2 に再同期時も同じ Trace ID である旨を追記。EAPエンジンの `Process` が error を返さなくなったことに合わせ、§5.10 から `EAP_ENGINE_ERR` を削除して注記を追加、§10.5.6 に `eap.EAPProcessor`（`Process(ctx, req) *Result`）を追加、§2 の `types.go` / `engine.go` の主要型と §10.7.4 / §10.7.11 のエクスポート一覧を実装（`Request` / `Result` / `Action` / `EAPProcessor`、`EngineImpl` / `NewEngine()`）に合わせて修正。§3.1 環境変数一覧・§3.2 / §10.3.1 設定構造体に `LOG_LEVEL`（既定 INFO）を追加、§3.3 初期化シーケンス・§3.4 main.go のロガー初期化を `pkg/logging.ParseLevel(cfg.LogLevel)` と起動ログの `log_level` に修正、§3.8 にログレベルの説明を追加、§7.10 の `vector api success`（DEBUG）が `LOG_LEVEL=DEBUG` 時のみ出力される旨を追記。§1.3 参照版数更新（D-04 r20→r23） |
| r15 | 2026-10-04 | vector-gateway のバックエンド向けタイムアウトを auth-server より短くした実装修正の反映: §7.2 タイムアウト設定に、Vector Gateway 側のタイムアウト（既定 3秒）を `VectorRequestTimeout`（5秒）より短くしている理由と、Vector Gateway の定数 `authServerVectorTimeout` を `VectorRequestTimeout` と同じ値に保つ必要がある旨の注記を追加（Auth Server の実装は変更なし） |
| r16 | 2026-10-04 | インターネット公開（VPS 等）に向けた安全面の修正の反映: §3.1 環境変数一覧の `RADIUS_SECRET` を任意（既定は空）・空を推奨とし、フォールバックの意味（登録のない送信元IPのパケットも受け付ける。インターネットに公開するサーバーでは空にする。空なら `RADIUS_NO_SECRET` で破棄）の注記を追加。§3.2 / §10.3.1 設定構造体に `RadiusSecret` が任意で空ならフォールバック無効である旨を注記。§3.3 初期化シーケンス・§3.4 main.go に起動ログの `radius_secret_fallback` と `warnFallbackSecret`（`RADIUS_SECRET` 設定時の WARN）を追加。§3.8 起動ログの例に `radius_secret_fallback` を追加し、WARN の msg と公開サーバーでの確認方法を追記。§4.2 / §4.3 / §5.2 Shared Secret解決にフォールバックが空のときの動作（パケット破棄）とフォールバックの注意を追記。§1.3 参照版数更新（D-01 r10→r16、D-04 r23→r30、D-06 r8→r16、D-08 r14→r19） |
| r17 | 2026-10-04 | RADIUSパケットの検証をハンドラーに一本化し、RADIUSライブラリのログをJSONにした実装修正の反映: §4.3 に「PacketServerの設定（パケットの認証とライブラリのログ）」を新設（`InsecureSkipVerify: true` と `ErrorLog: logging.NewRADIUSLibraryLogger()`、`NewServer` のコード、方針と理由）。§4.2 / §5.9 の処理フローのライブラリ内部処理を「デコード（失敗時は `RADIUS_LIB_ERR`）、認証は行わない」に修正し、その他のCodeを `PKT_UNKNOWN_CODE` と明記。§5.3 Code別処理に、Accounting-Request や未知のCodeもハンドラーに届く旨の注記を追加。§4.6 / §5.10 のログ表に `RADIUS_LIB_ERR`（WARN、Secret不明で破棄したときはDEBUG）を追加し、`PKT_UNKNOWN_CODE` の条件を修正、§5.10 注記の「デコード失敗はログを出力しない」を修正。§2.7 / §4.7 の `server.go` の記述を更新。§1.3 参照版数更新（D-04 r30→r31、D-06 r16→r17） |
| r18 | 2026-10-04 | §3.4 の main.go の例で、RADIUS サーバーの生成を実装どおり `server.NewServer(cfg.ListenAddr, handler, secretSource)` に訂正（r17 までは `server.New(cfg.ListenAddr, secretSource, handler)` と、関数名と引数の順序が実装と異なっていた） |
| r19 | 2026-10-05 | Status-Server に正常に応答したときのログを DEBUG に下げた実装修正（D-04 r32）の反映: §4.6 / §5.10 の `PKT_RECV` を Status-Server のときだけ DEBUG、§5.10 の `RADIUS_STATUS_OK` を DEBUG に変更。§5.8 の注意点に、DEBUG とする理由（radsecproxy 等の複数のプロキシが定期的に送る構成で INFO ログが埋まる）と `PKT_SEND_ERR` を追記。検証失敗の `RADIUS_STATUS_AUTH_FAIL`（WARN）は変更なし |
| r20 | 2026-10-06 | NAS-Identifier を NAS の識別情報としてセッションとログに加えた実装修正（D-04 r33、D-02 r20）の反映（radsecproxy 等のプロキシ経由では送信元IPがプロキシのIPになり NAS を区別できないため）: §4.6 / §5.10 の `PKT_RECV` に `nas_identifier`（Access-Request のとき）、§8.10 の `AUTH_POLICY_NOT_FOUND`・`AUTH_POLICY_DENIED`、§3.5 の `AUTH_SUCCESS` の例に `nas_identifier` を追加。§9.3 / §9.7.3 / §10.4.2 のセッション構造体・初期値・作成処理に `nas_identifier`（ポリシー評価に使った NAS-Identifier）を追加 |
| r21 | 2026-10-10 | 加入者の停止の印（D-02 r25 の `policy:{IMSI}` の `status`）の反映: §8.2 の処理フロー、§8.3.1 のフィールド定義、§8.4.1 の取得（`status` の読み込み、不正値は `ErrPolicyInvalid`）、§8.4.2 の主要型（`Status`、`IsSuspended`）を更新し、§8.4.4（停止の判定。ポリシー取得の後・ルール評価の前に判定し、`suspended` なら `AUTH_SUBSCRIBER_SUSPENDED`（WARN）で EAP-Failure を含む Access-Reject。停止中も SQN は進む、次の認証から効く）を新設。§8.8 のエラー表、§8.9 の処理フロー図、§8.10 のログ出力仕様、§3.5.4 の IMSI マスキングの適用箇所の表に `AUTH_SUBSCRIBER_SUSPENDED` を追加 |
| r22 | 2026-10-12 | PoC セット（eapaka-pocset）の品質改善のステップ 3（Go 1.27.2 への更新とイメージの版の固定）の反映: Dockerfile 方針のベースイメージを実ファイルに同期（ビルド `golang:1.25-bookworm` → `golang:1.27.2-bookworm`（Go 1.27.2）、ランタイム `debian:bookworm-slim` → `debian:12.15-slim`（Debian 12 bookworm のポイントリリース）） |
| r23 | 2026-10-12 | PoC セット（eapaka-pocset）の品質改善のステップ 4（待ち受けの失敗での終了、パニックの回復、ビルドの版の埋め込み、使っていない定数の削除）の反映: §3.4 の main.go を実装に同期（`build`、起動ログの `build`、`runServer` に分けた起動・シグナル待機・停止、シグナルの前にサーバーが終わったら `SYS_LISTEN_ERR` を出して終了コード 1）し、注記を追加。§3.3 の初期化シーケンス、§3.9 のシャットダウン処理に待ち受けの失敗時の終了を追加。§4.3 の PacketServer の設定に `Handler: recoverHandler(handler)` を加えてコードを実装に同期し、「パニックの回復」（パケットの処理中のパニックを回復して `SYS_PANIC` を出し、そのパケットには応答しない）を新設。§4.4 の「パニックリカバリは `PacketServer` が処理」を訂正。§4.5・§4.6 に `recoverHandler`・`runServer`・`SYS_LISTEN_ERR`・`SYS_PANIC` を追加。§2.1 のディレクトリ構造に `main_test.go` を追加。§2.6.1 の Dockerfile に `ARG VERSION=dev` と `-X main.build=${VERSION}` を追加し、§2.6.3 の注記に待ち受けの失敗で終了するため `pgrep` が通り続けないことを追記。§3.8 の起動ログの例に `build` を追加。§7.2 のタイムアウト設定から「接続タイムアウト 2秒」を削除し（実装は要求全体の 5秒だけで、接続の確立も含む）、§3.2・§10.2.1 の定数と §10.7.1 のエクスポート一覧から使っていない `VectorConnectTimeout` を削除 |
| r24 | 2026-10-12 | PoC セット（eapaka-pocset）の品質改善のステップ 6（文書の整理）の反映: §1.3 の関連ドキュメントの表から、他の文書の版数を外した（11 か所。今の版はドキュメント一覧で分かるため、参照に版を書かない）。あわせて表の誤りを訂正（Acct Server詳細設計書の ID を D-05 → D-10 に、D-07 の名前を Admin TUI詳細設計書【後半】に、「E-03 テストガイドライン」を T-01 テスト戦略書に） |
| r25 | 2026-10-23 | PoC セット（eapaka-pocset）の pocset-v1.0.1（Go 1.27.3 への更新。crypto/x509 の CVE-2026-111943（GO-2026-6809）の修正）の反映: Dockerfile 方針のビルドのイメージを実ファイルに同期（§2.6.1 の Dockerfile の例と §2.6.2 のベースイメージ選定の表を `golang:1.27.2-bookworm` → `golang:1.27.3-bookworm`（Go 1.27.3）に） |
| r26 | 2026-10-29 | MVP の段階 2-6 で改版（設計概要 §17.2）: aka-radius のサブコマンド auth の設計に書き直した（コードを正にし、コードの写しを削った。4817 行 → 約 900 行）。§2 を 1 つのモジュールのパッケージ（`internal/auth/...` と共有の `internal/radiussrv`・`subscriber`・`sessions`・`usage` など）に、§3 を環境変数 `RADIUS_`・起動の順・`SIGHUP`・ループバックの healthcheck に、§4 を共通の受け口（goroutine への受け渡し、重複応答のキャッシュ・要求の期限・同時処理の上限（Guard）、パニックの回復、停止の順）に改めた。§6 に、本PoC の D-03 の状態機械（状態・遷移・振り分け）をコードに合わせて取り込み（§6.5）、IMSI を EAP の Identity から取ること、再同期を 1 回までにしたこと、EAP-AKA' の CK'・IK' を取得先から受けることを書いた。§7 を vector-gateway 連携から取得先のクライアントに作り直した（本PoC の D-12 の登録簿・mTLS・起動の検証・HTTP の状態の扱いを取り込み、契約 §6・§9.3・R1〜R7 との対応、取得先ごとの遮断器と `stat:sources` の報告、`VECTOR_*`、トレースID、`sources check`）。§8 をベクターを取る前の判定（有無 → 状態 → 刻印 → ルール、Accept の前に状態をもう一度）に作り直した。§9 にセッションと索引の作成、利用の集計の `auth_ok` を書いた。§10（Go 実装定義）と、各節のコードの写し（main.go、構造体、Dockerfile など）を削った |
| r27 | 2026-12-06 | 仮名と高速再認証（設計概要 §8.5・§8.6、§17.1 の「仮名と高速再認証で決めたこと」）の反映: §1.2・§1.5・§1.6・§1.7 に仮名と高速再認証を足し、§1.4 の対象外から「仮名による認証」「高速再認証」を外して、入れないもの（公開鍵で暗号化された永続 ID は見分けて拒否、AT_RESULT_IND、EAP-Key-Name、EAP-Nak、方式をまたぐ高速再認証、テナント・加入者ごとの切り替え）を書いた。§2 に `internal/pseudonym`・`internal/reauth` と依存の向き、go-eapaka v0.3.0 を足した。§3.1 に `RADIUS_IDENTITY_ISSUE`・`RADIUS_PSEUDONYM_KEYS_FILE`・`RADIUS_PSEUDONYM_MAX_AGE`・`RADIUS_REAUTH_MAX_COUNT`・`RADIUS_REAUTH_MAX_AGE` と、設定と鍵のファイルの組み合わせの表を、§3.2 の起動の順に鍵のファイルの読み込みを、§3.4 に `SIGHUP` での鍵のファイルの読み直しを、§3.7 に仮名・再認証 ID のマスクを足した。§5.6 の EAP の Identifier を直した（EAP-Request は直前の EAP-Response に 1 を足した値、EAP-Success・EAP-Failure は直前の EAP-Response と同じ値。RFC 3748 §4.2。r26 までは、どれも 1 を足した値と書いていた）。§6.3 の Identity の表を今の扱い（読める仮名はフル認証、再認証 ID は高速再認証、先頭が NUL は拒否）に直し、§6.4「フル認証への誘導」を「ID の要求（AKA-Identity）」に書き直した（AT_FULLAUTH_ID_REQ と AT_PERMANENT_ID_REQ、求める順、拒否の条件）。§6.5 の状態機械に `REAUTH_SENT` と ID の要求の 2 回目を足し、`NEW` を `stage` に書かないことに直した。§6.6 の `eap:` の項目を今の項目に、§6.7・§6.8 に Challenge の AT_IV・AT_ENCR_DATA（次の仮名と再認証 ID）と K_encr を、§6.9 に再同期の後の Challenge での作り直しを、§6.10 に `PSEUDONYM_*`・`REAUTH_*`・`EAP_FULLAUTH_ID_REQUESTED`・`EAP_PERMANENT_ID_REQUESTED`・`EAP_IDENTITY_ENCRYPTED` を、§6.11 に RFC の節を足した。§6.12「仮名」（形、発行、読み取り、鍵のファイルと世代、期限）と §6.13「高速再認証」（再認証 ID、文脈と鍵の包み方、流れ、フル認証へ落とす条件と `reason`、応答の検証、カウンター、鍵の導出、受理の共通化、上限と期限、文脈を消すきっかけ）を新しく作った。§8（判定は仮名・高速再認証でも同じ、Access-Accept の属性）と §9（高速再認証でも新しいセッション、`auth_ok` はフル認証だけで高速再認証は `reauth_ok`、`reauth:` のキー）を直した。同じ日に、実機での確かめの後に決めたこと（設計概要 §17.1 の PR13〜PR17）を反映した: §3.1 と §6.12 の仮名の期限の既定を `0`（期限なし）に、§6.4 に実機での端末の動きと `EAP_CLIENT_ERROR` の項目（`requested`・`nas_identifier`・`error_code`・`identity`）、§6.6 に `asked_identity`・`asked_imsi`、§6.10・§6.12 に `PSEUDONYM_UNREADABLE` の `expired` のときの項目、§6.12 の鍵の入れ替え、既定の注記。2026-12-08: §6.3 に realm のない仮名と再認証 ID の扱い（設計概要 §17.1 の W1） |
| r28 | 2026-12-30 | Chargeable-User-Identity（CUI）を足した（設計概要 §8.7、§17.1 の「Chargeable-User-Identity で決めたこと」）: §1.4 の対象外から「Chargeable-User-Identity」を外し、入れないもの（ローミングの連合の受け口と属性、CUI による認可、テナントごとの既定、期間の途中での値の切り替え）を書いた。§1.2・§1.3・§1.5（RFC 4372・RFC 5580）・§1.6・§1.7 に CUI と Operator-Name を足した。§2 に `internal/cui` と依存の向き（`internal/cui` → `internal/pseudonym`）を足した。§3.1 に `RADIUS_CUI`・`RADIUS_CUI_PERIOD`・`RADIUS_CUI_KEYS_FILE` と、設定と CUI の鍵のファイルの組み合わせの表を、§3.2 の起動の順に CUI の鍵のファイルの読み込み（ファイルがなくても、鍵が 1 行もなくても起動する）を、§3.4 に `SIGHUP` での読み直しを、§3.7 に `cui`・`operator_name` をマスクしないことを足した。§5.4 に Access-Request から読む属性（Chargeable-User-Identity の有無、Operator-Name）を、§5.6・§8.7 に Access-Accept の Chargeable-User-Identity を、§6.6 に `eap:` の `cui_requested`・`operator_name` を、§6.10 に `AUTH_SUCCESS`・`REAUTH_SUCCESS` の `cui_kind`・`cui`・`operator_name` を足した。§6.13 の「受理の共通化」に CUI を決める手順を足し、CUI の設定だけの変更では高速再認証の文脈を消さないことを書いた。§8.3・§8.6 に加入者の CUI の設定を足した。§8.8「Chargeable-User-Identity」（読み取り、返す条件、値の決め方（回転と固定、範囲、期間）、返さないとき、返した値の記録、CUI の鍵のファイル、ログ）を新しく作った。§9.2・§9.3 に、セッションの `cui`・`operator_name` と、auth が CUI のために触るキーを足した |
