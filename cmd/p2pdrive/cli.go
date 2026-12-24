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

	"github.com/Hana-ame/peerdrive/blob"
	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/identity"
	"github.com/Hana-ame/peerdrive/library"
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

// defaultSignalURL 是公共 PeerJS 信令地址（代码会补全 /peerjs?key=peerjs...）。
const defaultSignalURL = "wss://0.peerjs.com"

// defaultSignal 返回默认信令地址：$P2PDRIVE_SIGNAL 或公共 PeerJS。
func defaultSignal() string {
	return envDefault("P2PDRIVE_SIGNAL", defaultSignalURL)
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
	case "token":
		return cmdToken(rest)
	case "manifest":
		return cmdManifest(rest)
	case "segments":
		return cmdSegments(rest)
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
  serve    run a node: local api + management web + rpc server + net listener
  id       print this node's nodeID + invite uri
  ingest   add a local file into a collection
  token    issue a share token / invite uri
  manifest print a file's chunk manifest
  segments print where a chunk sha appears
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
	signal := fs.String("signal", defaultSignal(), "signaling URL for the invite uri (empty to omit)")
	proto := fs.String("proto", "", "transport protocol written to the invite as p=: quic|hy2|classic (empty to omit)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "p2pdrive id: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	p := strings.ToLower(strings.TrimSpace(*proto))
	if p != "" && !identity.ValidProto(p) {
		fmt.Fprintf(os.Stderr, "p2pdrive id: invalid --proto %q (want quic|hy2|classic)\n", *proto)
		return exitUsage
	}
	key, err := identity.LoadOrCreateKey(filepath.Join(*storage, "node.key"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive id: %v\n", err)
		return exitError
	}
	nodeID := key.NodeID()
	inv := identity.Invite{NodeID: nodeID, Signal: *signal, Proto: p}
	fmt.Printf("nodeID: %s\ninvite: %s\n", nodeID, inv.String())
	return exitOK
}

// cmdIngest 实现 `p2pdrive ingest <file> --collection NAME [--path PATH] [--copy]`。
// 默认原地引用外部文件（零拷贝，只登记绝对路径 + size/mtime + 分块 manifest）；文件后续变更/删除会 404。
// --copy 显式把字节按 1 MiB 分块复制进 CAS；--ref 仍被接受（默认 true），--ref=false 等价于 --copy。
// 两种模式都会生成 manifest；空文件 chunk_count=0。
func cmdIngest(args []string) int {
	fs := newFlagSet("ingest")
	storage := fs.String("storage", defaultStorage(), "storage directory")
	collection := fs.String("collection", "", "target collection name")
	path := fs.String("path", "", "path inside the collection (default: base name of file)")
	copyFile := fs.Bool("copy", false, "copy bytes into CAS storage instead of referencing the file in place")
	ref := fs.Bool("ref", true, "reference the external file in place (default; --ref=false copies instead)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 || *collection == "" {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive ingest <file> --collection NAME [--path PATH] [--copy] [--storage DIR]")
		return exitUsage
	}
	if !library.ValidName(*collection) {
		fmt.Fprintf(os.Stderr, "p2pdrive ingest: invalid collection name %q\n", *collection)
		return exitUsage
	}
	file := fs.Arg(0)
	store, err := blob.Open(*storage)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive ingest: %v\n", err)
		return exitError
	}
	defer store.Close()
	lib, err := library.Open(*storage)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive ingest: %v\n", err)
		return exitError
	}
	entryPath := *path
	if entryPath == "" {
		entryPath = filepath.Base(file)
	}
	if err := library.ValidEntryPath(entryPath); err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive ingest: invalid path %q: %v\n", entryPath, err)
		return exitError
	}
	var (
		sha  core.Hash
		size int64
		mode string
	)
	if *copyFile || !*ref {
		f, oerr := os.Open(file)
		if oerr != nil {
			fmt.Fprintf(os.Stderr, "p2pdrive ingest: %v\n", oerr)
			return exitError
		}
		sha, size, err = store.PutNamed(f, filepath.Base(file))
		_ = f.Close()
		mode = "copy"
	} else {
		sha, size, err = store.PutRef(file, filepath.Base(file))
		mode = "ref"
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive ingest: %v\n", err)
		return exitError
	}
	col, err := lib.AddEntry(*collection, core.Entry{Path: entryPath, Sha: sha, Size: size})
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive ingest: %v\n", err)
		return exitError
	}
	fmt.Printf("ingested %s/%s sha=%s size=%d mode=%s\n", col.Name, entryPath, sha, size, mode)
	return exitOK
}

// stringListFlag 支持重复传参（--direct a --direct b）与逗号分隔（--direct a,b）。
type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }

func (f *stringListFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*f = append(*f, part)
		}
	}
	return nil
}

func cmdToken(args []string) int {
	fs := newFlagSet("token")
	storage := fs.String("storage", defaultStorage(), "storage directory")
	scope := fs.String("scope", "", "share scope, e.g. colA or colA/dir")
	ttl := fs.Duration("ttl", 24*time.Hour, "token lifetime (must be > 0; tokens never issued without expiry)")
	signal := fs.String("signal", defaultSignal(), "signaling URL for the invite uri (empty to omit)")
	proto := fs.String("proto", envDefault("P2PDRIVE_PROTO", ""), "transport protocol of the node, written to the invite as p=: quic|hy2|classic (empty to omit)")
	var directs stringListFlag
	fs.Var(&directs, "direct", "direct UDP address host:port for the invite uri (repeatable)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if *scope == "" {
		fmt.Fprintln(os.Stderr, "p2pdrive token: --scope is required")
		return exitUsage
	}
	if *ttl <= 0 {
		fmt.Fprintln(os.Stderr, "p2pdrive token: --ttl must be > 0")
		return exitUsage
	}
	p := strings.ToLower(strings.TrimSpace(*proto))
	if p != "" && !identity.ValidProto(p) {
		fmt.Fprintf(os.Stderr, "p2pdrive token: invalid --proto %q (want quic|hy2|classic)\n", *proto)
		return exitUsage
	}
	key, err := identity.LoadOrCreateKey(filepath.Join(*storage, "node.key"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive token: %v\n", err)
		return exitError
	}
	gate := identity.NewGate(key, identity.Policy{})
	tok, err := gate.IssueToken(*scope, *ttl)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive token: %v\n", err)
		return exitError
	}
	inv := identity.Invite{NodeID: key.NodeID(), Signal: *signal, Proto: p, Token: tok, Directs: []string(directs)}
	fmt.Printf("token: %s\ninvite: %s\n", tok, inv.String())
	return exitOK
}
