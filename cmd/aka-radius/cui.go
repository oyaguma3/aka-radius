package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/envconf"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/radiussrv"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
)

const defaultCUIKeysFile = "/etc/aka-radius/cui/keys"

// cuiKeyCommand は CUI の鍵のファイル（MVP の設計概要 §8.7）のためのコマンド。形は仮名の鍵のファイルと同じ。
//
//	gen   鍵のファイルに足す 1 行（<鍵の印>=<鍵>）を標準出力に書く。鍵そのものなので、画面やログに残さず、ファイルに直接足す:
//	      docker compose run --rm --no-deps -T auth cui-key gen -indicator 1 >> cui/keys
//	check 鍵のファイルを読み、鍵の数と値を作るのに使う鍵の印を書く（鍵の値は書かない）。SIGHUP の前に確かめる
func cuiKeyCommand(_ context.Context, args []string) error {
	const usage = "usage: aka-radius cui-key gen [-indicator n] | check [-file path]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "gen":
		fs := flag.NewFlagSet("cui-key gen", flag.ContinueOnError)
		indicator := fs.Int("indicator", 0, "鍵の印（0〜15。鍵のファイルの中で重ならない値）")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		line, err := pseudonym.GenerateLine(*indicator)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stdout, line)
		return nil
	case "check":
		fs := flag.NewFlagSet("cui-key check", flag.ContinueOnError)
		file := fs.String("file", envconf.String("RADIUS_CUI_KEYS_FILE", defaultCUIKeysFile), "CUI の鍵のファイル")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		ring, err := cui.LoadFile(*file)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "keys: %d\nissuing indicator: %d\nresult: OK\n", ring.Count(), ring.Issuing())
		return nil
	default:
		return errors.New(usage)
	}
}

// cuiCommand は Chargeable-User-Identity の値を調べるコマンド（MVP の設計概要 §8.7）。
//
//	decode -cui <値> -operator <名前> -reason <理由> [-operator-name <Operator-Name>]
//	       値から加入者（IMSI）を引く。回転の値は鍵で戻し（期間も出す）、固定の値は今その値を持つ加入者を出す。
//	       監査ログ cui.decode（管理クライアントは cli）に、操作者・理由・値・結果を残す。操作者と理由は必須。
//
// 管理API の GET /cui/lookup と同じ結果を、ノードの上で得るための口（管理面が止まっているときの調べなど）。
// 鍵のファイルと監査ログのディレクトリを読み書きできるコンテナ（admin）で使う。
func cuiCommand(ctx context.Context, args []string) error {
	const usage = "usage: aka-radius cui decode -cui <value> -operator <name> -reason <text> [-operator-name <Operator-Name>] [-file path]"
	if len(args) == 0 || args[0] != "decode" {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("cui decode", flag.ContinueOnError)
	value := fs.String("cui", "", "Chargeable-User-Identity の値")
	operator := fs.String("operator", "", "監査ログに残す操作者の名前（必須）")
	reason := fs.String("reason", "", "調べる理由（必須。監査ログに残す）")
	operatorName := fs.String("operator-name", "", "その値を受け取った相手の Operator-Name（回転の値の範囲を確かめる。付いていなければ省く）")
	file := fs.String("file", envconf.String("RADIUS_CUI_KEYS_FILE", defaultCUIKeysFile), "CUI の鍵のファイル")
	if err := parseFlags(fs, args[1:]); err != nil {
		return err
	}
	switch {
	case strings.TrimSpace(*operator) == "":
		return errors.New("-operator is required")
	case strings.TrimSpace(*reason) == "":
		return errors.New("-reason is required")
	case *operatorName != "" && radiussrv.CleanOperatorName([]byte(*operatorName)) == "":
		return errors.New("-operator-name must be 1 to 253 printable ASCII characters without spaces")
	case !cui.IsRotatingForm(*value) && !cui.ValidFixed(*value):
		return errors.New("-cui must be a rotating value (23 characters starting with ~) or a fixed value")
	}
	rdb, auditLog, err := openValkey(*operator)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()
	subs := subscriber.NewStore(rdb)
	detail := map[string]any{"reason": *reason}
	if *operatorName != "" {
		detail["operatorName"] = *operatorName
	}

	if !cui.IsRotatingForm(*value) {
		imsis, total, err := subs.FixedCUI(ctx, *value, 100)
		if err != nil {
			return err
		}
		detail["kind"], detail["imsis"], detail["total"] = "fixed", imsis, total
		auditLog.record(ctx, "cui.decode", *value, detail)
		_, _ = fmt.Fprintf(stdout, "kind: fixed\nsubscribers: %d\n", total)
		for _, imsi := range imsis {
			_, _ = fmt.Fprintf(stdout, "imsi: %s\n", imsi)
		}
		return nil
	}

	ring, err := cui.LoadFile(*file)
	if err != nil {
		// 調べようとしたことは残す（鍵のファイルがない・読めないので、戻せなかった）
		detail["kind"], detail["result"] = "rotate", "keys_unavailable"
		auditLog.record(ctx, "cui.decode", *value, detail)
		return fmt.Errorf("load the CUI keys: %w", err)
	}
	d, err := ring.Decode(*value, time.Now())
	if err != nil {
		detail["kind"], detail["result"] = "rotate", "not_decodable"
		auditLog.record(ctx, "cui.decode", *value, detail)
		return fmt.Errorf("cannot decode the value (wrong value, or its key was removed): %w", err)
	}
	scope, found := "not confirmed", false
	sub, err := subs.Get(ctx, d.IMSI)
	switch {
	case err == nil:
		found = true
		for _, tenant := range sub.Tenants() {
			if d.InScope(cui.Scope{TenantID: tenant, OperatorName: *operatorName}) {
				scope = fmt.Sprintf("tenant %d", tenant)
				detail["tenantId"] = tenant
				break
			}
		}
	case errors.Is(err, subscriber.ErrNotFound):
	default:
		return err
	}
	detail["kind"], detail["imsi"] = "rotate", d.IMSI
	detail["periodStart"], detail["periodEnd"] = d.Period.Start, d.Period.End()
	auditLog.record(ctx, "cui.decode", *value, detail)
	_, _ = fmt.Fprintf(stdout, "kind: rotate\nimsi: %s\nperiod: %s to %s\nkey indicator: %d\nscope: %s\nsubscriber exists: %t\n",
		d.IMSI, d.Period.Start.Format(time.RFC3339), d.Period.End().Format(time.RFC3339), d.Indicator, scope, found)
	return nil
}
