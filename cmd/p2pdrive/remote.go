package main

import (
	"fmt"
	"os"
)

// cmdLS 实现 `p2pdrive ls <invite-uri> [--json]`（modules.md §10）。
func cmdLS(args []string) int {
	fs := newFlagSet("ls")
	jsonOut := fs.Bool("json", false, "print the raw ShareSnapshot JSON")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive ls <invite-uri> [--json]")
		return exitUsage
	}
	// 接线点（D1 先走 memnet，D3 接真 net）：
	//   identity.ParseInvite → net.Link.Dial → rpc.Dial(token) → ShareGet → 打印清单或 --json 原始 JSON。
	fmt.Fprintf(os.Stderr, "p2pdrive ls: not wired yet (uri=%s json=%v)\n", fs.Arg(0), *jsonOut)
	return exitError
}

// cmdPull 实现 `p2pdrive pull <invite-uri> <collection/entrypath> --out DIR`（modules.md §10）。
func cmdPull(args []string) int {
	fs := newFlagSet("pull")
	out := fs.String("out", ".", "output directory")
	proto := fs.String("proto", "quic", "transport: quic|hy2|classic")
	signal := fs.String("signal", "", "override the signaling URL from the invite")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive pull <invite-uri> <collection/entrypath> --out DIR [--proto quic] [--signal URL]")
		return exitUsage
	}
	// 接线点（D3）：ParseInvite → net.Dial → rpc.Dial → ShareGet → transfer.FindEntry → library.SafeDest → transfer.Manager.Save。
	fmt.Fprintf(os.Stderr, "p2pdrive pull: not wired yet (uri=%s path=%s out=%s proto=%s signal=%s)\n", fs.Arg(0), fs.Arg(1), *out, *proto, *signal)
	return exitError
}
