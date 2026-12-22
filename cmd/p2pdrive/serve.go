package main

import (
	"fmt"
	"os"
)

// serveFlags 是 `p2pdrive serve` 的 flag 集（modules.md §10 CLI）。
type serveFlags struct {
	storage    string
	api        string
	signal     string
	proto      string
	bandwidth  int
	listen     string
	maxPeers   int
	secret     string
	adminToken string
	stun       string
}

func cmdServe(args []string) int {
	var f serveFlags
	fs := newFlagSet("serve")
	fs.StringVar(&f.storage, "storage", defaultStorage(), "storage directory")
	fs.StringVar(&f.api, "api", envDefault("P2PDRIVE_API", "127.0.0.1:7460"), "local api listen address")
	fs.StringVar(&f.signal, "signal", envDefault("P2PDRIVE_SIGNAL", ""), "signaling URL")
	fs.StringVar(&f.proto, "proto", envDefault("P2PDRIVE_PROTO", "quic"), "transport: quic|hy2|classic")
	fs.IntVar(&f.bandwidth, "bandwidth", 0, "hy2 bandwidth in Mbps (required when -proto hy2)")
	fs.StringVar(&f.listen, "listen", ":0", "UDP listen address")
	fs.IntVar(&f.maxPeers, "max-peers", 16, "max concurrent peer sessions")
	fs.StringVar(&f.secret, "secret", envDefault("P2PDRIVE_SECRET", ""), "node PSK")
	fs.StringVar(&f.adminToken, "admin-token", envDefault("P2PDRIVE_ADMIN_TOKEN", ""), "api admin token")
	fs.StringVar(&f.stun, "stun", "", "comma separated STUN host:port list")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "p2pdrive serve: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if f.proto == "hy2" && f.bandwidth <= 0 {
		fmt.Fprintln(os.Stderr, "p2pdrive serve: -proto hy2 requires -bandwidth N (Mbps)")
		return exitUsage
	}
	// 接线点（D1，见 docs/spec/modules.md §10 的启动顺序）：
	//   identity.LoadOrCreateKey → blob.Open → library.Open → net.New → rpc.NewServer → transfer.NewManager → api.New
	//   go link.Start(ctx) / Accept 循环 / apiSrv.Serve(ctx)（SIGINT → cancel → 关 link/store）
	fmt.Fprintf(os.Stderr, "p2pdrive serve: not wired yet (storage=%s api=%s proto=%s signal=%s)\n", f.storage, f.api, f.proto, f.signal)
	return exitError
}
