package console

import (
	"io/fs"
	"strings"
	"testing"
)

func TestEmbeddedConsoleAssets(t *testing.T) {
	for _, name := range []string{"index.html", "console.css", "console.js"} {
		data, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Fatalf("embedded %s: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("embedded %s is empty", name)
		}
	}
	html, err := fs.ReadFile(FS, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"./console.css", "./console.js"} {
		if !strings.Contains(string(html), ref) {
			t.Fatalf("embedded index.html missing %s reference", ref)
		}
	}
}
