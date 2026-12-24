package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	ossignal "os/signal"
	"strings"
	"time"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/identity"
	"github.com/Hana-ame/peerdrive/library"
	peernet "github.com/Hana-ame/peerdrive/net"
	"github.com/Hana-ame/peerdrive/rpc"
	"github.com/Hana-ame/peerdrive/transfer"
)

type remoteConn struct {
	link *peernet.Link
	cl   *rpc.Client
}

func (r *remoteConn) Close() {
	if r == nil {
		return
	}
	if r.cl != nil {
		_ = r.cl.Close()
	}
	if r.link != nil {
		_ = r.link.Close()
	}
}

// dialProtoCandidates 返回拨号协议候选（按尝试顺序）：
//   - --proto 显式指定：只用它；
//   - invite 带 p=：用 invite 声明的协议（节点签发时写入自己的 --proto）；
//   - 都没有（旧 invite）：先 quic，失败再回退 classic（旧节点/浏览器侧只监听 classic）。
func dialProtoCandidates(flagProto string, inv identity.Invite) []string {
	if p := strings.ToLower(strings.TrimSpace(flagProto)); p != "" {
		return []string{p}
	}
	if inv.Proto != "" {
		return []string{inv.Proto}
	}
	return []string{"quic", "classic"}
}

// dialLink 用一次性临时身份（Ed25519 自签 TLS 证书）建立到 invite 节点的一条 net 链路。
// 节点在 TLS 校验回调里比对证书公钥派生的 nodeID == nodeID（拨号目标），
// classic 走 ctl init 的指纹签名绑定。
func dialLink(ctx context.Context, inv identity.Invite, proto, signal, secret string) (*peernet.Link, peernet.Session, error) {
	id, err := identity.NewEphemeralKey()
	if err != nil {
		return nil, nil, err
	}
	cert, err := id.TLSCertificate()
	if err != nil {
		return nil, nil, err
	}
	link, err := peernet.New(peernet.Config{
		PeerID: id.NodeID(),
		Cert:   &cert,
		Proto:  proto,
		Signal: inv.Signal,
		Secret: secret,
	})
	if err != nil {
		return nil, nil, err
	}
	sess, err := link.Dial(ctx, inv.NodeID, peernet.DialOptions{
		Signal:  signal,
		Proto:   proto,
		Direct:  inv.Direct,
		Directs: inv.AllDirects(),
		Timeout: 20 * time.Second,
	})
	if err != nil {
		_ = link.Close()
		return nil, nil, err
	}
	return link, sess, nil
}

// dialInvite 走真实远端链路：ParseInvite → net.Dial（真实信令/直连）→ rpc hello。
func dialInvite(ctx context.Context, uri, proto, signalOverride, secret string) (*remoteConn, identity.Invite, error) {
	inv, err := identity.ParseInvite(uri)
	if err != nil {
		return nil, identity.Invite{}, err
	}
	sig := inv.Signal
	if signalOverride != "" {
		sig = signalOverride
	}
	var lastErr error
	for _, p := range dialProtoCandidates(proto, inv) {
		if ctx.Err() != nil {
			break
		}
		link, sess, err := dialLink(ctx, inv, p, sig, secret)
		if err != nil {
			lastErr = err
			continue
		}
		cl, err := rpc.Dial(ctx, sess, rpc.ClientOptions{Token: inv.Token, ExpectedNodeID: inv.NodeID})
		if err != nil {
			// 链路已经立起来（协议是对的），rpc hello 失败（token 等）不再换协议重试。
			_ = sess.Close()
			_ = link.Close()
			return nil, inv, err
		}
		return &remoteConn{link: link, cl: cl}, inv, nil
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("p2pdrive: dial failed")
	}
	return nil, inv, lastErr
}

// cmdLS 实现 `p2pdrive ls <invite-uri> [--json]`（modules.md §10）。
func cmdLS(args []string) int {
	fs := newFlagSet("ls")
	jsonOut := fs.Bool("json", false, "print the ShareSnapshot JSON")
	proto := fs.String("proto", envDefault("P2PDRIVE_PROTO", ""), "transport: quic|hy2|classic (default: invite p=, else quic then classic fallback)")
	signal := fs.String("signal", "", "override the signaling URL from the invite")
	secret := fs.String("secret", envDefault("P2PDRIVE_SECRET", ""), "node PSK (needed when the remote uses --secret for quic/hy2)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive ls <invite-uri> [--json] [--proto quic|hy2|classic] [--signal URL] [--secret S]")
		return exitUsage
	}
	ctx, stop := ossignal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	conn, _, err := dialInvite(ctx, fs.Arg(0), *proto, *signal, *secret)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive ls: %v\n", err)
		return exitError
	}
	defer conn.Close()
	snap, err := conn.cl.ShareGet(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive ls: %v\n", err)
		return exitError
	}
	if *jsonOut {
		out := struct {
			Snapshot core.ShareSnapshot `json:"snapshot"`
		}{Snapshot: snap}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintf(os.Stderr, "p2pdrive ls: %v\n", err)
			return exitError
		}
		return exitOK
	}
	for _, c := range snap.Collections {
		for _, e := range c.Entries {
			fmt.Printf("%s/%s\t%d\t%s\n", c.Name, e.Path, e.Size, e.Sha)
		}
	}
	return exitOK
}

// cmdPull 实现 `p2pdrive pull <invite-uri> <collection/entrypath> --out DIR`（modules.md §10）。
func cmdPull(args []string) int {
	fs := newFlagSet("pull")
	out := fs.String("out", ".", "output directory")
	proto := fs.String("proto", envDefault("P2PDRIVE_PROTO", ""), "transport: quic|hy2|classic (default: invite p=, else quic then classic fallback)")
	signal := fs.String("signal", "", "override the signaling URL from the invite")
	secret := fs.String("secret", envDefault("P2PDRIVE_SECRET", ""), "node PSK (needed when the remote uses --secret for quic/hy2)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive pull <invite-uri> <collection/entrypath> --out DIR [--proto quic] [--signal URL] [--secret S]")
		return exitUsage
	}
	ctx, stop := ossignal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	conn, _, err := dialInvite(ctx, fs.Arg(0), *proto, *signal, *secret)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive pull: %v\n", err)
		return exitError
	}
	defer conn.Close()
	path := fs.Arg(1)
	snap, err := conn.cl.ShareGet(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive pull: %v\n", err)
		return exitError
	}
	entry, err := transfer.FindEntry(snap, path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive pull: %v\n", err)
		return exitError
	}
	// 落盘保留完整的 <collection>/<entrypath>，与 ls / 网页显示的条目路径一致。
	dst, err := library.SafeDest(*out, path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive pull: %v\n", err)
		return exitError
	}
	opts := transfer.Options{
		Sources: []transfer.Source{transfer.PeerSource{Client: conn.cl}},
		OnEvent: func(ev transfer.Event) {
			switch ev.Type {
			case transfer.EventProgress:
				fmt.Fprintf(os.Stderr, "\r%d/%d bytes", ev.Job.Done, ev.Job.Size)
			case transfer.EventDone:
				fmt.Fprintln(os.Stderr)
			}
		},
	}
	if conn.cl.HasCap(core.ChunkCaps) {
		opts.ChunkProviders = []transfer.ChunkProvider{conn.cl}
	}
	tm := transfer.NewManager(opts)
	id, err := tm.Save(ctx, path, entry, dst)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive pull: %v\n", err)
		return exitError
	}
	job, werr := tm.Wait(context.Background(), id)
	if werr != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive pull: %v\n", werr)
		return exitError
	}
	if job.State != transfer.StateDone {
		if job.Err != "" {
			fmt.Fprintf(os.Stderr, "p2pdrive pull: %s: %s\n", job.State, job.Err)
		} else {
			fmt.Fprintf(os.Stderr, "p2pdrive pull: %s\n", job.State)
		}
		return exitError
	}
	fmt.Printf("done %d bytes sha=ok\n", job.Size)
	return exitOK
}
