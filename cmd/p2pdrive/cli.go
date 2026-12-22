package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 退出码（modules.md §10）：0 成功；1 运行错；2 用法错。
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// defaultStorage 返回 --storage 的默认值：$P2PDRIVE_STORAGE 或 ~/.p2pdrive。
func defaultStorage() string {
	if v := os.Getenv("P2PDRIVE_STORAGE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".p2pdrive"
	}
	return filepath.Join(home, ".p2pdrive")
}

// envDefault 返回 env $name，未设时回退 fallback（给 flag 默认值用）。
func envDefault(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		return cmdServe(rest)
	case "id":
		return cmdID(rest)
	case "ingest":
		return cmdIngest(rest)
	case "share":
		return cmdShare(rest)
	case "token":
		return cmdToken(rest)
	case "ls":
		return cmdLS(rest)
	case "pull":
		return cmdPull(rest)
	case "-h", "--help", "help":
		usage(os.Stdout)
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "p2pdrive: unknown command %q\n\n", cmd)
		usage(os.Stderr)
		return exitUsage
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: p2pdrive <command> [flags]

commands:
  serve    run a node: local api + rpc server + net listener
  id       print this node's nodeID + invite uri
  ingest   add a local file into a collection
  share    set/show share roots
  token    issue a share token / invite uri
  ls       print a remote node's ShareSnapshot
  pull     save one entry from a remote node

common flags: --storage DIR (default $P2PDRIVE_STORAGE or ~/.p2pdrive)
exit codes: 0 ok, 1 runtime error, 2 usage error
`)
}

// newFlagSet 返回一个 ContinueOnError 的 FlagSet（错误写 stderr，由 run 决定退出码）。
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("p2pdrive "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

// parse 解析参数。Go 的 flag 到第一个位置参数就停，所以先用 permute 把 flag 挪到前面，
// 允许 `p2pdrive ingest file --collection col` 这种写法。
func parse(fs *flag.FlagSet, args []string) (int, bool) {
	if err := fs.Parse(permute(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, false
		}
		return exitUsage, false
	}
	return exitOK, true
}

func permute(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") {
				flags = append(flags, a)
				continue
			}
			f := fs.Lookup(name)
			if f == nil || isBoolFlag(f) {
				flags = append(flags, a)
				continue
			}
			flags = append(flags, a)
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func isBoolFlag(f *flag.Flag) bool {
	type boolFlag interface{ IsBoolFlag() bool }
	bf, ok := f.Value.(boolFlag)
	return ok && bf.IsBoolFlag()
}

func cmdID(args []string) int {
	fs := newFlagSet("id")
	storage := fs.String("storage", defaultStorage(), "storage directory")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "p2pdrive id: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	// 接线点（D1 后，等 Lane A identity 合流）：identity.LoadOrCreateKey(<storage>/node.key) → 打印 nodeID。
	fmt.Fprintf(os.Stderr, "p2pdrive id: not wired yet (needs identity; storage=%s)\n", *storage)
	return exitError
}

func cmdIngest(args []string) int {
	fs := newFlagSet("ingest")
	storage := fs.String("storage", defaultStorage(), "storage directory")
	collection := fs.String("collection", "", "target collection name")
	path := fs.String("path", "", "path inside the collection (default: base name of file)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 || *collection == "" {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive ingest <file> --collection NAME [--path PATH] [--storage DIR]")
		return exitUsage
	}
	// 接线点（Lane B 合流后）：blob.Put + library.AddEntry。
	fmt.Fprintf(os.Stderr, "p2pdrive ingest: not wired yet (file=%s collection=%s path=%s storage=%s)\n", fs.Arg(0), *collection, *path, *storage)
	return exitError
}

func cmdShare(args []string) int {
	if len(args) == 0 || (args[0] != "set" && args[0] != "show") {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive share set|show --storage DIR [roots...]")
		return exitUsage
	}
	sub := args[0]
	fs := newFlagSet("share " + sub)
	storage := fs.String("storage", defaultStorage(), "storage directory")
	if code, ok := parse(fs, args[1:]); !ok {
		return code
	}
	if sub == "set" && fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "p2pdrive share set: at least one root is required (e.g. colA or colA/dir)")
		return exitUsage
	}
	// 接线点（Lane B 合流后）：library.SetScope / library.Scope。
	fmt.Fprintf(os.Stderr, "p2pdrive share %s: not wired yet (storage=%s roots=%v)\n", sub, *storage, fs.Args())
	return exitError
}

func cmdToken(args []string) int {
	fs := newFlagSet("token")
	storage := fs.String("storage", defaultStorage(), "storage directory")
	scope := fs.String("scope", "", "share scope, e.g. colA or colA/dir")
	ttl := fs.Duration("ttl", 24*time.Hour, "token lifetime (0 = never expires)")
	signal := fs.String("signal", envDefault("P2PDRIVE_SIGNAL", ""), "signaling URL for the invite uri")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if *scope == "" {
		fmt.Fprintln(os.Stderr, "p2pdrive token: --scope is required")
		return exitUsage
	}
	// 接线点（Lane A 合流后）：identity.LoadOrCreateKey + Gate.IssueToken + Invite.String。
	fmt.Fprintf(os.Stderr, "p2pdrive token: not wired yet (scope=%s ttl=%s storage=%s signal=%s)\n", *scope, *ttl, *storage, *signal)
	return exitError
}
