package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/Hana-ame/peerdrive/api"
	"github.com/Hana-ame/peerdrive/blob"
	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/identity"
	"github.com/Hana-ame/peerdrive/library"
	peernet "github.com/Hana-ame/peerdrive/net"
	"github.com/Hana-ame/peerdrive/rpc"
	"github.com/Hana-ame/peerdrive/transfer"
	consoleweb "github.com/Hana-ame/peerdrive/web/console"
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
	fs.StringVar(&f.api, "api", envDefault("P2PDRIVE_API", "127.0.0.1:7460"), "local api + management web listen address")
	fs.StringVar(&f.signal, "signal", defaultSignal(), "signaling URL (empty disables signaling)")
	fs.StringVar(&f.proto, "proto", envDefault("P2PDRIVE_PROTO", "quic"), "transport: quic|hy2|classic")
	fs.IntVar(&f.bandwidth, "bandwidth", 0, "hy2 bandwidth in Mbps (required when -proto hy2)")
	fs.StringVar(&f.listen, "listen", ":0", "UDP listen address")
	fs.IntVar(&f.maxPeers, "max-peers", 16, "max concurrent peer sessions")
	fs.StringVar(&f.secret, "secret", envDefault("P2PDRIVE_SECRET", ""), "node PSK")
	fs.StringVar(&f.adminToken, "admin-token", envDefault("P2PDRIVE_ADMIN_TOKEN", ""), "api admin token")
	fs.StringVar(&f.stun, "stun", "", "comma separated STUN URIs (stun:host:port; invalid entries are ignored)")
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := runServe(ctx, f); err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive serve: %v\n", err)
		return exitError
	}
	return exitOK
}

func runServe(ctx context.Context, f serveFlags) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	key, err := identity.LoadOrCreateKey(filepath.Join(f.storage, "node.key"))
	if err != nil {
		return err
	}
	gate := identity.NewGate(key, identity.Policy{Secret: f.secret})
	// 吊销集持久化：重启后已吊销的 token 仍然无效。
	if err := gate.SetRevokedFile(filepath.Join(f.storage, "revoked-tokens.txt")); err != nil {
		return err
	}
	// 节点 TLS 证书（Ed25519 自签）：传输层由证书公钥重算 nodeID 并比对，绑定节点身份。
	nodeCert, err := key.TLSCertificate()
	if err != nil {
		return err
	}
	store, err := blob.Open(f.storage)
	if err != nil {
		return err
	}
	defer store.Close()
	lib, err := library.Open(f.storage)
	if err != nil {
		return err
	}

	hub := api.NewHub()
	reg := newPeerRegistry()
	tm := transfer.NewManager(transfer.Options{
		Sources:        []transfer.Source{transfer.LocalSource{Store: store}, reg},
		ChunkProviders: []transfer.ChunkProvider{reg},
		OnEvent:        func(ev transfer.Event) { hub.Publish(ev) },
	})

	var stuns []string
	if strings.TrimSpace(f.stun) != "" {
		for _, s := range strings.Split(f.stun, ",") {
			if v := strings.TrimSpace(s); v != "" {
				stuns = append(stuns, v)
			}
		}
	}
	link, err := peernet.New(peernet.Config{
		PeerID:     key.NodeID(),
		Cert:       &nodeCert,
		Secret:     f.secret,
		Signal:     f.signal,
		Proto:      f.proto,
		Bandwidth:  f.bandwidth,
		ListenAddr: f.listen,
		STUN:       stuns,
		MaxPeers:   f.maxPeers,
		Authorize:  gate.CheckOffer,
		OnEvent: func(ev peernet.Event) {
			logger.Info("net: "+ev.Type, "peer", ev.PeerID, "proto", ev.Proto, "err", ev.Err)
		},
		Logger: logger,
	})
	if err != nil {
		return err
	}
	defer link.Close()

	rpcSrv := rpc.NewServer(rpc.Deps{
		NodeID: key.NodeID(),
		Proto:  f.proto,
		Store:  rpcStore{Store: store},
		Lib:    lib,
		Gate:   rpcGate{gate: gate},
		Logger: logger,
	})

	apiSrv := api.New(api.Deps{
		Key:         key,
		Gate:        gate,
		TokenRevoke: gate,
		Store:       store,
		Lib:         apiLibrary{Library: lib},
		Transfer:    apiTransfer{Manager: tm},
		Remote: &apiPeerResolver{
			reg:    reg,
			proto:  envDefault("P2PDRIVE_PULL_PROTO", ""),
			secret: f.secret,
		},
		NodeInfo: func() api.NodeStatus {
			return api.NodeStatus{
				Proto:       f.proto,
				Caps:        []string{"sha256", "range", core.ChunkCaps, core.SharePageCaps},
				Signal:      f.signal,
				DirectAddr:  link.Addr(),
				DirectAddrs: link.Addrs(),
				SecretSet:   f.secret != "",
			}
		},
		Token:     f.adminToken,
		Addr:      f.api,
		Hub:       hub,
		ConsoleFS: consoleweb.FS,
		Logger:    logger,
	})

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		if err := link.Start(runCtx); err != nil && !errors.Is(err, context.Canceled) && runCtx.Err() == nil {
			logger.Warn("net: start ended", "err", err)
		}
	}()
	go func() {
		for {
			sess, err := link.Accept(runCtx)
			if err != nil {
				return
			}
			go func(s peernet.Session) {
				defer s.Close()
				if err := rpcSrv.ServeSession(runCtx, s); err != nil && runCtx.Err() == nil {
					logger.Warn("rpc: session ended", "peer", s.PeerID(), "err", err)
				}
			}(sess)
		}
	}()

	sig := f.signal
	if sig == "" {
		sig = "-"
	}
	fmt.Fprintf(os.Stderr, "p2pdrive serve: nodeID=%s proto=%s api=%s signal=%s storage=%s\n", key.NodeID(), f.proto, f.api, sig, f.storage)

	errCh := make(chan error, 1)
	go func() { errCh <- apiSrv.Serve(runCtx) }()
	select {
	case <-ctx.Done():
		cancel()
		if err := <-errCh; err != nil {
			return err
		}
		return nil
	case err := <-errCh:
		cancel()
		return err
	}
}
