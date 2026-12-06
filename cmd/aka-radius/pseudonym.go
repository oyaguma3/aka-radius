package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/oyaguma3/aka-radius/internal/envconf"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
)

// pseudonymKeyCommand は仮名の鍵のファイル（MVP の設計概要 §8.5）のためのコマンド。
//
//	gen   鍵のファイルに足す 1 行（<鍵の印>=<鍵>）を標準出力に書く。鍵そのものなので、画面やログに残さず、ファイルに直接足す:
//	      docker compose run --rm --no-deps -T auth pseudonym-key gen -indicator 1 >> pseudonym/keys
//	check 鍵のファイルを読み、鍵の数と発行に使う鍵の印を書く（鍵の値は書かない）。SIGHUP の前に確かめる
func pseudonymKeyCommand(_ context.Context, args []string) error {
	const usage = "usage: aka-radius pseudonym-key gen [-indicator n] | check [-file path]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "gen":
		fs := flag.NewFlagSet("pseudonym-key gen", flag.ContinueOnError)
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
		fs := flag.NewFlagSet("pseudonym-key check", flag.ContinueOnError)
		file := fs.String("file", envconf.String("RADIUS_PSEUDONYM_KEYS_FILE", "/etc/aka-radius/pseudonym/keys"), "仮名の鍵のファイル")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		ring, err := pseudonym.LoadFile(*file)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "keys: %d\nissuing indicator: %d\nresult: OK\n", ring.Count(), ring.Issuing())
		return nil
	default:
		return errors.New(usage)
	}
}
