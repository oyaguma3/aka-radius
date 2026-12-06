package pseudonym

import (
	"errors"
	"io/fs"
	"log/slog"
)

// LoadInto は鍵のファイルを読み、keys に入れる（起動のときと SIGHUP のとき。auth と acct で同じ）。
// 読めなければ前の鍵のまま続ける（起動のときは鍵なし）。
// false を返すのは、required（鍵が要る設定）なのにファイルがないときと、ファイルはあるのに読めないとき
// （起動のときは、呼び出し側が起動をやめるかを決める）。鍵の値はログに出さない。
func LoadInto(keys *Holder, file string, required bool, eventID string) bool {
	ring, err := LoadFile(file)
	switch {
	case err == nil:
		keys.Store(ring)
		slog.Info("仮名の鍵を読み込んだ",
			"event_id", eventID,
			"pseudonym_keys_file", file,
			"count", ring.Count(),
			"issuing_indicator", ring.Issuing(),
		)
		return true
	case errors.Is(err, fs.ErrNotExist) && !required:
		// 鍵が要らない設定で鍵のファイルがない: 仮名を読まずに動く
		slog.Info("仮名の鍵のファイルがない（仮名を読まない）",
			"event_id", "PSEUDONYM_KEYS_NONE",
			"pseudonym_keys_file", file,
			"keeps_previous", keys.Current() != nil,
		)
		return true
	default:
		// 読み直しなら前の鍵のまま続く。起動のときは、呼び出し側が起動をやめるかを決める
		slog.Error("仮名の鍵の読み込み失敗",
			"event_id", "PSEUDONYM_KEYS_LOAD_ERR",
			"pseudonym_keys_file", file,
			"required", required,
			"error", err,
		)
		return false
	}
}
