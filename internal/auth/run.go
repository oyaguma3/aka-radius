// Package auth はサブコマンド auth（EAP-AKA/AKA' の RADIUS 認証サーバー）の入口。
package auth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/oyaguma3/aka-radius/internal/auth/config"
	"github.com/oyaguma3/aka-radius/internal/auth/engine"
	"github.com/oyaguma3/aka-radius/internal/auth/server"
	"github.com/oyaguma3/aka-radius/internal/auth/session"
	"github.com/oyaguma3/aka-radius/internal/auth/source"
	"github.com/oyaguma3/aka-radius/internal/auth/store"
	"github.com/oyaguma3/aka-radius/internal/health"
	"github.com/oyaguma3/aka-radius/internal/logging"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/radiussrv"
	"github.com/oyaguma3/aka-radius/internal/reauth"
	"github.com/oyaguma3/aka-radius/internal/sessions"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
	"github.com/oyaguma3/aka-radius/internal/usage"
)

// Main はサブコマンド auth を動かす。build はビルドの版（起動ログの build に出す）。
// 設定の誤り、取得先の登録簿の誤り、待ち受けの失敗では、終了コード 1 でプロセスを終える。
func Main(build string) {
	// 1. 環境変数読み込み
	cfg, err := config.Load()
	if err != nil {
		slog.Error("設定読み込み失敗", "error", err)
		os.Exit(1)
	}

	// 2. ロガー初期化（JSON形式、RADIUS_LOG_LEVEL 以上。既定 INFO）
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logging.ParseLevel(cfg.LogLevel),
	})).With("app", "auth")
	slog.SetDefault(logger)

	slog.Info("auth起動開始",
		"build", build,
		"listen_addr", cfg.ListenAddr,
		"log_level", cfg.LogLevel,
		"sources_file", cfg.SourcesFile,
		"network_name", cfg.NetworkName,
		"fallback_secret", cfg.FallbackSecret != "",
		// 刻印の Vendor-Id と Vendor-Type は、エッジの設定と合っているかを確かめられるように起動のときに出す（概要 §8.1）
		"stamp_vendor_id", cfg.StampVendorID,
		"stamp_vendor_type", cfg.StampVendorType,
		"request_timeout_ms", cfg.Guard.RequestTimeout.Milliseconds(),
		"max_in_flight", cfg.Guard.MaxInFlight,
		"identity_issue", string(cfg.IdentityIssue),
		"pseudonym_keys_file", cfg.PseudonymKeysFile,
		"pseudonym_max_age", cfg.PseudonymMaxAge.String(),
		"reauth_max_count", cfg.ReauthMaxCount,
		"reauth_max_age", cfg.ReauthMaxAge.String(),
	)
	radiussrv.WarnFallbackSecret(cfg.FallbackSecret)

	// 3. 取得先の登録簿（読めない・形が違うときは起動しない）
	registry, err := source.LoadRegistry(cfg.SourcesFile)
	if err != nil {
		slog.Error("取得先の登録簿の読み込み失敗",
			"event_id", "SOURCES_LOAD_ERR",
			"sources_file", cfg.SourcesFile,
			"error", err,
		)
		os.Exit(1)
	}
	logSources("取得先の登録簿を読み込んだ", "SOURCES_LOADED", registry)

	// 仮名の鍵（仮名を渡す設定なのに鍵がない・読めないときは起動しない）
	pseudonymKeys := &pseudonym.Holder{}
	if !loadPseudonymKeys(cfg, pseudonymKeys, "PSEUDONYM_KEYS_LOADED") {
		os.Exit(1)
	}

	// 4. Valkeyクライアント初期化
	valkeyClient, err := store.NewValkeyClient(cfg)
	if err != nil {
		slog.Error("Valkey接続失敗",
			"event_id", "VALKEY_CONN_ERR",
			"error", err,
		)
		os.Exit(1)
	}
	defer valkeyClient.Close()

	slog.Info("Valkey接続完了", "addr", cfg.ValkeyAddr())

	// healthcheck の口（ループバック。Valkey に届くかを返す。MVP の設計概要 §5）
	healthSrv, err := health.Start(cfg.HealthAddr, func(ctx context.Context) error {
		return valkeyClient.Client().Ping(ctx).Err()
	}, slog.Default())
	if err != nil {
		slog.Error("healthcheck の口の待ち受け失敗", "event_id", "SYS_LISTEN_ERR", "addr", cfg.HealthAddr, "error", err)
		os.Exit(1)
	}
	defer func() { _ = healthSrv.Close() }()

	// 5. RADIUS サーバー
	subs := subscriber.NewStore(valkeyClient.Client())
	srv := newServer(cfg, valkeyClient, registry, pseudonymKeys)

	// 6. SIGHUP で取得先の登録簿を読み直す（失敗したら前の登録簿のまま続ける）
	hupCh := make(chan os.Signal, 1)
	signal.Notify(hupCh, syscall.SIGHUP)
	go func() {
		for range hupCh {
			reloadSources(registry, subs)
			loadPseudonymKeys(cfg, pseudonymKeys, "PSEUDONYM_KEYS_RELOADED")
		}
	}()

	// 遮断器の状態を Valkey に報告する（admin が /status と /sources に出す。状態が変わったときと 30 秒ごと）
	stopReport := make(chan struct{})
	defer close(stopReport)
	go reportBreakers(registry, source.NewStatusStore(valkeyClient.Client()), breakerReportInterval, stopReport)

	// 7. サーバー起動、シグナル待機 → Graceful Shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	if err := radiussrv.Run(srv, cfg.ListenAddr, sigCh, config.ShutdownTimeout); err != nil {
		// 待ち受けを開始できない（ポートが使用中など）か、異常終了した。プロセスを終えて、compose の restart で
		// 起動し直させる
		slog.Error("サーバーエラー", "event_id", "SYS_LISTEN_ERR", "addr", cfg.ListenAddr, "error", err)
		os.Exit(1)
	}

	slog.Info("auth停止完了")
}

// breakerReportInterval は遮断器の状態を報告する間隔（状態が変わったときは、すぐに報告する）。
const breakerReportInterval = 30 * time.Second

// reportBreakers は遮断器の状態を Valkey（stat:sources）に書く。書けなくても続ける（次の機会に書く）。
func reportBreakers(registry *source.Registry, st *source.StatusStore, interval time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	failing := false
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := st.Write(ctx, source.Status{ReportedAt: time.Now().UTC(), Sources: registry.Breakers()})
		cancel()
		// 書けないあいだは、最初の 1 回だけ出す（Valkey が止まっていると 30 秒ごとに出てしまうため）
		if err != nil && !failing {
			slog.Warn("遮断器の状態の報告に失敗", "event_id", "SOURCES_STATUS_WRITE_ERR", "error", err)
		}
		failing = err != nil
		select {
		case <-stop:
			return
		case <-t.C:
		case <-registry.Changed():
		}
	}
}

// newServer は auth の RADIUS サーバーを組み立てる（試験でも使う）。
func newServer(cfg *config.Config, valkeyClient *store.ValkeyClient, registry *source.Registry, pseudonymKeys *pseudonym.Holder) *radiussrv.Server {
	subs := subscriber.NewStore(valkeyClient.Client())
	fetcher := source.NewService(sourceLookup{subs}, registry)
	eapEngine := engine.NewEngine(
		fetcher,
		session.NewContextStore(valkeyClient),
		sessions.NewStore(valkeyClient.Client()),
		usage.NewStore(valkeyClient.Client()),
		subs,
		radiussrv.NewStampTrust(valkeyClient.Client()),
		cfg,
	)
	eapEngine.SetPseudonymKeys(pseudonymKeys)
	eapEngine.SetReauthStore(reauth.NewStore(valkeyClient.Client(), pseudonymKeys))
	secretSource := radiussrv.NewSecretSource(radiussrv.NewClientStore(valkeyClient.Client()), cfg.FallbackSecret)
	handler := radiussrv.NewGuard("AUTH", cfg.Guard, server.NewHandler(eapEngine, cfg.StampVendorID, cfg.StampVendorType))
	return radiussrv.NewServer(cfg.ListenAddr, handler, secretSource)
}

// needsKeys は、鍵のファイルが要る設定かどうか。仮名は鍵で作り、再認証 ID の文脈の鍵は鍵のファイルの鍵で包む。
func needsKeys(cfg *config.Config) bool {
	return cfg.IdentityIssue.Pseudonym() || cfg.IdentityIssue.Reauth()
}

// loadPseudonymKeys は仮名の鍵のファイルを読み、keys に入れる（起動のときと SIGHUP のとき）。
// 読めなければ前の鍵のまま続ける（起動のときは鍵なし）。false を返すのは、次の ID を渡す設定なのに使える鍵がないときと、
// ファイルはあるのに読めないとき（起動のときは、呼び出し側が起動をやめる）。鍵の値はログに出さない。
func loadPseudonymKeys(cfg *config.Config, keys *pseudonym.Holder, eventID string) bool {
	ring, err := pseudonym.LoadFile(cfg.PseudonymKeysFile)
	switch {
	case err == nil:
		keys.Store(ring)
		slog.Info("仮名の鍵を読み込んだ",
			"event_id", eventID,
			"pseudonym_keys_file", cfg.PseudonymKeysFile,
			"count", ring.Count(),
			"issuing_indicator", ring.Issuing(),
		)
		return true
	case errors.Is(err, fs.ErrNotExist) && !needsKeys(cfg):
		// 次の ID を渡さない設定で鍵のファイルがない: 仮名を読まずに動く（仮名を受けたら永続 ID を求める）
		slog.Info("仮名の鍵のファイルがない（仮名を読まない）",
			"event_id", "PSEUDONYM_KEYS_NONE",
			"pseudonym_keys_file", cfg.PseudonymKeysFile,
			"keeps_previous", keys.Current() != nil,
		)
		return true
	default:
		slog.Error("仮名の鍵の読み込み失敗（前の鍵のまま続ける）",
			"event_id", "PSEUDONYM_KEYS_LOAD_ERR",
			"pseudonym_keys_file", cfg.PseudonymKeysFile,
			"identity_issue", string(cfg.IdentityIssue),
			"error", err,
		)
		return false
	}
}

// sourceLookup は加入者の取得先の ID を引く（source.SubscriberLookup の実装）。
// エンジンは判定のときに読んだ取得先を渡すので、ふだんは使わない。
type sourceLookup struct{ subs *subscriber.Store }

func (l sourceLookup) GetSourceID(ctx context.Context, imsi string) (string, error) {
	sub, err := l.subs.Get(ctx, imsi)
	if errors.Is(err, subscriber.ErrNotFound) || errors.Is(err, subscriber.ErrInvalid) {
		return "", nil
	}
	return sub.SourceID, err
}

// reloadSources は取得先の登録簿を読み直し、結果をログに出す。
// 加入者が指している取得先（取得先ごとの加入者の数が 0 でない）を消す登録簿は受け付けない（MVP の設計概要 §7.1）。
func reloadSources(registry *source.Registry, subs *subscriber.Store) {
	if err := registry.Reload(sourcesInUse(subs)); err != nil {
		slog.Error("取得先の登録簿の読み直し失敗（前の登録簿のまま続ける）",
			"event_id", "SOURCES_RELOAD_ERR",
			"error", err,
		)
		return
	}
	logSources("取得先の登録簿を読み直した", "SOURCES_RELOADED", registry)
}

// logSources は登録簿の取得先をログに出す（鍵のパスは出さない）。空なら WARN を出す。
func logSources(msg, eventID string, registry *source.Registry) {
	infos := registry.List()
	if len(infos) == 0 {
		slog.Warn(msg+"（取得先が 1 つもないので、すべての認証を拒否する）", "event_id", eventID, "count", 0)
		return
	}
	sources := make([]map[string]any, 0, len(infos))
	for _, in := range infos {
		sources = append(sources, map[string]any{
			"id":                  in.ID,
			"name":                in.Name,
			"base_url":            in.BaseURL,
			"timeout_ms":          in.Timeout.Milliseconds(),
			"client_cert_expires": in.NotAfter.Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	slog.Info(msg, "event_id", eventID, "count", len(infos), "sources", sources)
}

// sourcesInUse は、加入者が指している取得先を消す読み直しを断る関数を返す（MVP の設計概要 §7.1）。
// 取得先ごとの加入者の数（cnt:src:{id}）を読めないときも、念のため断る。
func sourcesInUse(subs *subscriber.Store) func(removed []string) error {
	return func(removed []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), config.ValkeyCommandTimeout)
		defer cancel()
		counts, err := subs.SourceCounts(ctx, removed)
		if err != nil {
			return fmt.Errorf("count subscribers of removed sources: %w", err)
		}
		var errs []error
		for _, id := range removed {
			if n := counts[id]; n > 0 {
				errs = append(errs, fmt.Errorf("source %q is used by %d subscribers", id, n))
			}
		}
		return errors.Join(errs...)
	}
}
