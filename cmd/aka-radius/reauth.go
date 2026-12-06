package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"regexp"

	"github.com/oyaguma3/aka-radius/internal/reauth"
)

var reauthIMSI = regexp.MustCompile(`^[0-9]{15}$`)

// reauthCommand は高速再認証の文脈（MVP の設計概要 §8.6）のためのコマンド。
//
//	clear -imsi <IMSI>  その加入者の文脈を消す（次の認証はフル認証になる）。監査ログ subscriber.reauth.clear（管理クライアントは cli）
//
// 管理API の DELETE /subscribers/{imsi}/reauth と同じ働き。状態・ルール・取得先の変更と削除では aka-radius が自分で消すので、
// 状態を変えずに次の認証をフル認証にしたいとき（端末の紛失の疑いなど）に使う。加入者がいるかは確かめない。
func reauthCommand(ctx context.Context, args []string) error {
	const usage = "usage: aka-radius reauth clear -imsi <IMSI> [-operator name]"
	if len(args) == 0 || args[0] != "clear" {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("reauth clear", flag.ContinueOnError)
	imsi := fs.String("imsi", "", "加入者の IMSI（15 桁）")
	operator := operatorFlag(fs)
	if err := parseFlags(fs, args[1:]); err != nil {
		return err
	}
	if !reauthIMSI.MatchString(*imsi) {
		return errors.New("-imsi must be 15 digits")
	}
	rdb, auditLog, err := openValkey(*operator)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()
	cleared, err := reauth.NewStore(rdb, nil).DeleteByIMSI(ctx, *imsi)
	if err != nil {
		return err
	}
	auditLog.record(ctx, "subscriber.reauth.clear", *imsi, map[string]any{"cleared": cleared})
	if cleared {
		_, _ = fmt.Fprintf(stdout, "cleared the re-authentication context of %s (the next authentication is a full authentication)\n", *imsi)
	} else {
		_, _ = fmt.Fprintf(stdout, "%s has no re-authentication context\n", *imsi)
	}
	return nil
}
