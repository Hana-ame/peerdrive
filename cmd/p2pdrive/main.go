// Command p2pdrive 是 1214 的唯一二进制入口：解析子命令 → 组装模块 → 运行。
// D0 只有分发骨架；各子命令随对应模块合流逐步接线（见 docs/spec/modules.md §10）。
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	switch cmd {
	case "id":
		runID(args)
	case "serve", "ingest", "share", "token", "ls", "pull":
		fmt.Fprintf(os.Stderr, "p2pdrive %s: not wired yet (see 时间表.md D1-D3)\n", cmd)
		os.Exit(1)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "p2pdrive: unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
}

func runID(args []string) {
	_ = args
	fmt.Fprintln(os.Stderr, "p2pdrive id: not wired yet (needs identity; Lane A D1)")
	os.Exit(1)
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: p2pdrive <command> [flags]

commands:
  serve    run a node: local api + rpc server + net listener
  id       print this node's nodeID + invite uri
  ingest   add a local file into a collection
  share    set/show share roots
  token    issue a share token / invite uri
  ls       print a remote node's ShareSnapshot
  pull     save one entry from a remote node

D0 skeleton: only dispatch + usage are wired yet.
`)
}
