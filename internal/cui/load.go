package cui

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
)

// LoadInto は CUI の鍵のファイルを読み、keys に入れる（起動のときと SIGHUP のとき。auth・acct・admin で同じ）。
// 鍵のファイルがなくても、鍵が 1 行もなくても、起動は続ける（回転の値を返さず、戻せないだけ。固定の値は鍵なしで返る）。
// wanted は、回転の値を返す設定（auth の RADIUS_CUI が off でない）かどうか。鍵がないときのログの重さを決めるだけ。
// false を返すのは、ファイルの形が違う・読めないとき（起動のときは、呼び出し側が起動をやめる。読み直しなら前の鍵のまま続く）。
// 鍵の値はログに出さない。
func LoadInto(keys *Holder, file string, wanted bool, eventID string) bool {
	ring, err := LoadFile(file)
	switch {
	case err == nil:
		keys.Store(ring)
		slog.Info("CUI の鍵を読み込んだ",
			"event_id", eventID,
			"cui_keys_file", file,
			"count", ring.Count(),
			"issuing_indicator", ring.Issuing(),
		)
		return true
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, ErrNoKeys):
		// ファイルがない、または鍵が 1 行もない（置いただけのファイル）: 鍵なしで続ける
		level := slog.LevelInfo
		if wanted && keys.Current() == nil {
			// CUI を返す設定なのに鍵がない: 回転の加入者には CUI を返せない
			level = slog.LevelWarn
		}
		slog.Log(context.Background(), level, "CUI の鍵がない（鍵のファイルがないか、鍵が 1 行もない。回転の CUI を返さず、戻せない。固定の CUI は返す）",
			"event_id", "CUI_KEYS_NONE",
			"cui_keys_file", file,
			"keeps_previous", keys.Current() != nil,
		)
		return true
	default:
		slog.Error("CUI の鍵の読み込み失敗",
			"event_id", "CUI_KEYS_LOAD_ERR",
			"cui_keys_file", file,
			"error", err,
		)
		return false
	}
}
