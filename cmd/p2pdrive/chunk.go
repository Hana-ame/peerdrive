package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/Hana-ame/peerdrive/blob"
	"github.com/Hana-ame/peerdrive/core"
)

// cmdManifest 实现 `p2pdrive manifest <file_sha> [--json]`。
func cmdManifest(args []string) int {
	fs := newFlagSet("manifest")
	storage := fs.String("storage", defaultStorage(), "storage directory")
	jsonOut := fs.Bool("json", false, "print the FileManifest JSON")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive manifest <file_sha> [--json] [--storage DIR]")
		return exitUsage
	}
	store, err := blob.Open(*storage)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive manifest: %v\n", err)
		return exitError
	}
	defer store.Close()
	m, err := store.Manifest(core.Hash(fs.Arg(0)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive manifest: %v\n", err)
		return exitError
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(m); err != nil {
			fmt.Fprintf(os.Stderr, "p2pdrive manifest: %v\n", err)
			return exitError
		}
		return exitOK
	}
	fmt.Printf("file %s size=%d chunkSize=%d chunks=%d\n", m.FileSha, m.Size, m.ChunkSize, m.ChunkCount)
	for _, c := range m.Chunks {
		fmt.Printf("%d\t%d\t%d\t%s\n", c.Index, c.Off, c.N, c.Sha)
	}
	return exitOK
}

// cmdSegments 实现 `p2pdrive segments <chunk_sha>`：打印 chunk 出现在哪些文件片段。
func cmdSegments(args []string) int {
	fs := newFlagSet("segments")
	storage := fs.String("storage", defaultStorage(), "storage directory")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: p2pdrive segments <chunk_sha> [--storage DIR]")
		return exitUsage
	}
	store, err := blob.Open(*storage)
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive segments: %v\n", err)
		return exitError
	}
	defer store.Close()
	segs, err := store.Segments(core.Hash(fs.Arg(0)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "p2pdrive segments: %v\n", err)
		return exitError
	}
	for _, s := range segs {
		fmt.Printf("%s\t%d\t%d\t%d\n", s.FileSha, s.Index, s.Off, s.N)
	}
	return exitOK
}
