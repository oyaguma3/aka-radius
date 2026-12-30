package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/envconf"
	"github.com/oyaguma3/aka-radius/internal/radiussrv"
)

// テナントの刻印の既定（概要の決定事項 29）
const (
	DefaultStampVendorID   = envconf.DefaultStampVendorID
	DefaultStampVendorType = envconf.DefaultStampVendorType
)

// Config はアプリケーション設定を保持する
type Config struct {
	// Valkey とログの設定（auth・acct・admin で共通）
	envconf.Common

	// SourcesFile は取得先の登録簿のファイル（RADIUS_SOURCES_FILE、既定 /etc/aka-radius/sources/sources.json。MVP の設計概要 §7.1）
	SourcesFile string

	// RADIUS設定
	// FallbackSecret は予備の共有シークレット（RADIUS_FALLBACK_SECRET）。空ならクライアント登録のない送信元を捨てる
	FallbackSecret string
	// ListenAddr は待ち受けアドレス（RADIUS_AUTH_LISTEN_ADDR、既定 :1812）
	ListenAddr string

	// NetworkName は EAP-AKA' のネットワーク名（RADIUS_EAP_AKA_PRIME_NETWORK_NAME、既定 WLAN）
	NetworkName string

	// StampVendorID・StampVendorType はテナントの刻印の Vendor-Specific の Vendor-Id と Vendor-Type
	// （RADIUS_STAMP_VENDOR_ID 既定 32473、RADIUS_STAMP_VENDOR_TYPE 既定 1。MVP の設計概要 §8.3）
	StampVendorID   uint32
	StampVendorType byte

	// Guard は要求の期限と同時に処理する上限（RADIUS_REQUEST_TIMEOUT、RADIUS_MAX_INFLIGHT）
	Guard radiussrv.GuardConfig

	// IdentityIssue は、フル認証の Challenge で端末に渡す次の ID（RADIUS_IDENTITY_ISSUE。none・pseudonym・reauth・both、既定 none）
	IdentityIssue IdentityIssue
	// PseudonymKeysFile は仮名の鍵のファイル（RADIUS_PSEUDONYM_KEYS_FILE、既定 /etc/aka-radius/pseudonym/keys）。
	// なければ仮名を読まない（発行する設定でなければ起動する）
	PseudonymKeysFile string
	// PseudonymMaxAge は仮名の期限（RADIUS_PSEUDONYM_MAX_AGE、既定 0 = 期限なし。鍵で戻せる仮名は発行からの時間によらず受ける）
	PseudonymMaxAge time.Duration
	// ReauthMaxCount は、1 回のフル認証の後に続けて行える高速再認証の回数（RADIUS_REAUTH_MAX_COUNT、既定 32）
	ReauthMaxCount int
	// ReauthMaxAge は、フル認証から高速再認証を受ける期限（RADIUS_REAUTH_MAX_AGE、既定 24h）
	ReauthMaxAge time.Duration

	// CUI は、Access-Accept に Chargeable-User-Identity を返す条件（RADIUS_CUI。off・requested・always、既定 requested。
	// MVP の設計概要 §8.7）。回転か固定かは加入者ごとの設定で決まる
	CUI CUIPolicy
	// CUIPeriod は回転の CUI の期間（RADIUS_CUI_PERIOD、既定 24h。2h〜744h で 1 時間の倍数）
	CUIPeriod time.Duration
	// CUIKeysFile は CUI の鍵のファイル（RADIUS_CUI_KEYS_FILE、既定 /etc/aka-radius/cui/keys）。
	// なくても起動する（回転の加入者に CUI を返さない。固定の加入者には返す）
	CUIKeysFile string
}

// CUIPolicy は、CUI を返す条件。
type CUIPolicy string

const (
	// CUIOff は返さない
	CUIOff CUIPolicy = "off"
	// CUIRequested は、Access-Request に CUI が付いていたときだけ返す（RFC 4372 の求め方）
	CUIRequested CUIPolicy = "requested"
	// CUIAlways は、求められていなくても返す
	CUIAlways CUIPolicy = "always"
)

// DefaultCUIPeriod は回転の CUI の期間の既定。
const DefaultCUIPeriod = 24 * time.Hour

// IdentityIssue は、端末に渡す次の ID の種類。
type IdentityIssue string

const (
	IssueNone      IdentityIssue = "none"
	IssuePseudonym IdentityIssue = "pseudonym"
	IssueReauth    IdentityIssue = "reauth"
	IssueBoth      IdentityIssue = "both"
)

// Pseudonym は仮名を渡すか、Reauth は再認証 ID を渡すかを返す。
func (i IdentityIssue) Pseudonym() bool { return i == IssuePseudonym || i == IssueBoth }
func (i IdentityIssue) Reauth() bool    { return i == IssueReauth || i == IssueBoth }

// Load は環境変数から設定を読み込む
func Load() (*Config, error) {
	common, err := envconf.LoadCommon()
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}
	cfg := Config{
		Common:         common,
		FallbackSecret: envconf.String("RADIUS_FALLBACK_SECRET", ""),
		ListenAddr:     envconf.String("RADIUS_AUTH_LISTEN_ADDR", ":1812"),
		NetworkName:    envconf.String("RADIUS_EAP_AKA_PRIME_NETWORK_NAME", "WLAN"),
		SourcesFile:    envconf.String("RADIUS_SOURCES_FILE", "/etc/aka-radius/sources/sources.json"),

		IdentityIssue:     IdentityIssue(envconf.String("RADIUS_IDENTITY_ISSUE", string(IssueNone))),
		PseudonymKeysFile: envconf.String("RADIUS_PSEUDONYM_KEYS_FILE", "/etc/aka-radius/pseudonym/keys"),

		CUI:         CUIPolicy(envconf.String("RADIUS_CUI", string(CUIRequested))),
		CUIKeysFile: envconf.String("RADIUS_CUI_KEYS_FILE", "/etc/aka-radius/cui/keys"),
	}
	if cfg.CUIPeriod, err = envconf.Duration("RADIUS_CUI_PERIOD", DefaultCUIPeriod, cui.MinPeriod, cui.MaxPeriod); err != nil {
		return nil, err
	}
	if cfg.PseudonymMaxAge, err = envconf.Duration("RADIUS_PSEUDONYM_MAX_AGE", 0, 0, 87600*time.Hour); err != nil {
		return nil, err
	}
	if cfg.StampVendorID, cfg.StampVendorType, err = envconf.StampVendor(); err != nil {
		return nil, err
	}
	if cfg.Guard, err = radiussrv.LoadGuardConfig(); err != nil {
		return nil, err
	}
	maxCount, err := envconf.PositiveInt("RADIUS_REAUTH_MAX_COUNT", 32)
	if err != nil {
		return nil, err
	}
	if maxCount > 65535 {
		return nil, errors.New("RADIUS_REAUTH_MAX_COUNT: must be 65535 or less")
	}
	cfg.ReauthMaxCount = int(maxCount)
	if cfg.ReauthMaxAge, err = envconf.Duration("RADIUS_REAUTH_MAX_AGE", 24*time.Hour, time.Minute, 720*time.Hour); err != nil {
		return nil, err
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}
	return &cfg, nil
}

// validate は設定値のバリデーションを行う
func (c *Config) validate() error {
	if strings.TrimSpace(c.NetworkName) == "" {
		return errors.New("RADIUS_EAP_AKA_PRIME_NETWORK_NAME must not be empty")
	}
	switch c.IdentityIssue {
	case "", IssueNone, IssuePseudonym, IssueReauth, IssueBoth: // 空（Config をコードで作ったとき）は none と同じ
	default:
		return errors.New("RADIUS_IDENTITY_ISSUE must be none, pseudonym, reauth or both")
	}
	switch c.CUI {
	case "", CUIOff, CUIRequested, CUIAlways: // 空（Config をコードで作ったとき）は off と同じ
	default:
		return errors.New("RADIUS_CUI must be off, requested or always")
	}
	if c.CUIPeriod != 0 && !cui.ValidPeriod(c.CUIPeriod) {
		return errors.New("RADIUS_CUI_PERIOD must be 2h to 744h in whole hours")
	}
	return nil
}
