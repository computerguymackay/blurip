package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		newer bool
	}{
		{"v1.2.8", "v1.2.7", true},
		{"v1.10.0", "v1.9.9", true},
		{"v1.2.7", "v1.2.7", false},
		{"v1.2.7", "v1.2.7-3-gb7dcde3-dirty", false},
		{"v1.2.6", "v1.2.7", false},
	} {
		a, okA := ParseVersion(tc.a)
		b, okB := ParseVersion(tc.b)
		if !okA || !okB {
			t.Fatalf("can't parse %q or %q", tc.a, tc.b)
		}
		if got := Newer(a, b); got != tc.newer {
			t.Errorf("Newer(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
	if v, _ := ParseVersion("v1.2.7-3-gb7dcde3"); !v.Local {
		t.Error("a git describe build isn't Local")
	}
	if _, ok := ParseVersion(""); ok {
		t.Error("parsed an empty version")
	}
}

func server(t *testing.T, bin []byte, sums string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/latest":
			json.NewEncoder(w).Encode(Release{Tag: "v9.0.0", Body: "notes", Assets: []Asset{
				{Name: "blurip-v9.0.0-linux-amd64", URL: srv.URL + "/bin"},
				{Name: "SHA256SUMS", URL: srv.URL + "/sums"},
			}})
		case "/bin":
			w.Write(bin)
		case "/sums":
			w.Write([]byte(sums))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchChecksSum(t *testing.T) {
	bin := []byte("#!/bin/sh\necho blurip v9.0.0\n")
	sum := sha256.Sum256(bin)
	good := hex.EncodeToString(sum[:]) + "  blurip-v9.0.0-linux-amd64\n"
	ctx := context.Background()

	srv := server(t, bin, good)
	c := &Client{API: srv.URL, Repo: "o/r"}
	rel, err := c.Latest(ctx)
	if err != nil || rel.Tag != "v9.0.0" {
		t.Fatalf("Latest = %+v, %v", rel, err)
	}
	got, err := c.Fetch(ctx, rel, "amd64")
	if err != nil || string(got) != string(bin) {
		t.Fatalf("Fetch = %q, %v", got, err)
	}
	if _, err := c.Fetch(ctx, rel, "riscv64"); err == nil {
		t.Error("fetched an architecture the release doesn't have")
	}

	bad := server(t, bin, strings.Repeat("0", 64)+"  blurip-v9.0.0-linux-amd64\n")
	c = &Client{API: bad.URL, Repo: "o/r"}
	rel, _ = c.Latest(ctx)
	if _, err := c.Fetch(ctx, rel, "amd64"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("a damaged download passed: %v", err)
	}
}

func TestInstall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "blurip")
	os.WriteFile(path, []byte("#!/bin/sh\necho blurip old\n"), 0o750)
	ctx := context.Background()

	if err := Install(ctx, path, []byte("#!/bin/sh\nexit 1\n")); err == nil {
		t.Error("installed a binary that doesn't run")
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "old") {
		t.Fatal("a failed install changed the binary")
	}
	if err := Install(ctx, path, []byte("#!/bin/sh\necho blurip new\n")); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	fi, _ := os.Stat(path)
	if !strings.Contains(string(got), "new") || fi.Mode().Perm() != 0o750|0o111 {
		t.Errorf("after install: %q, mode %v", got, fi.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("left %d files behind", len(entries)-1)
	}
}
