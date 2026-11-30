package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/computerguymackay/blurip/internal/keydb"
	"github.com/computerguymackay/blurip/internal/selfupdate"
)

func keysServer(t *testing.T, changed time.Time, cfg *[]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fv_download.php" {
			w.Header().Set("FVDB-ChangeDate-ISO", changed.UTC().Format("20060102T150405Z"))
			http.Redirect(w, r, "/keydb.zip", http.StatusFound)
			return
		}
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		f, _ := zw.Create("keydb.cfg")
		f.Write(*cfg)
		zw.Close()
		w.Write(buf.Bytes())
	}))
	t.Cleanup(srv.Close)
	return srv
}

func keysFile(n int, made time.Time) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "; # AACS keydb.cfg file created on %s\n", made.UTC().Format("Monday, 02-Jan-06 15:04:05 MST"))
	for i := range n {
		fmt.Fprintf(&b, "0x%040X = Film %d | D | 2020-08-22\n", i, i)
	}
	return []byte(b.String())
}

func TestUpdateKeys(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, keydb.FileName)
	day := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	online := keysFile(2000, day.Add(time.Minute))
	srv := keysServer(t, day, &online)
	c := &keydb.Client{BaseURL: srv.URL}
	o := keysOptions{lang: "eng", dir: dir}
	var out bytes.Buffer

	// None installed: it is downloaded.
	if err := updateKeys(ctx, c, o, &out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, online) {
		t.Fatal("the online database wasn't installed")
	}
	// Up to date: nothing downloaded.
	out.Reset()
	if err := updateKeys(ctx, c, o, &out); err != nil || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("second run: %v\n%s", err, out.String())
	}
	if _, err := os.Stat(path + ".bak"); err == nil {
		t.Error("an up-to-date run made a backup")
	}
	// A broken download keeps the installed one.
	broken := keysFile(5, day.Add(2*time.Hour))
	srv2 := keysServer(t, day.Add(time.Hour), &broken)
	c2 := &keydb.Client{BaseURL: srv2.URL}
	if err := updateKeys(ctx, c2, o, &out); err == nil {
		t.Error("a broken download was installed")
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, online) {
		t.Error("a broken download changed the installed database")
	}
	// --check says it's newer, without downloading.
	out.Reset()
	o2 := o
	o2.check = true
	if err := updateKeys(ctx, c2, o2, &out); err != nil || !strings.Contains(out.String(), "newer") {
		t.Errorf("--check: %v\n%s", err, out.String())
	}
	// Naming a language downloads even when up to date, and keeps a backup.
	o3 := o
	o3.lang, o3.langGiven = "deu", true
	if err := updateKeys(ctx, c, o3, &out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path + ".bak"); !bytes.Equal(got, online) {
		t.Error("no backup of the replaced database")
	}
}

func TestUpdateBluripUpToDate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(selfupdate.Release{Tag: "v1.2.7", Body: "## What's new\n\n- folders\n\n**Full Changelog**: x"})
	}))
	defer srv.Close()
	c := &selfupdate.Client{API: srv.URL, Repo: "o/r"}
	noExe := func() (string, error) { t.Fatal("tried to replace the binary"); return "", nil }
	ctx := context.Background()
	for _, tc := range []struct{ cur, want string }{
		{"v1.2.7", "up to date"},
		{"v1.2.7-2-gabcdef0", "newer than v1.2.7"},
		{"", "only replaced with --force"},
	} {
		var out bytes.Buffer
		if err := updateBlurip(ctx, c, tc.cur, false, false, "amd64", noExe, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("version %q: got\n%s", tc.cur, out.String())
		}
	}
	var out bytes.Buffer
	if err := updateBlurip(ctx, c, "v1.2.6", true, false, "amd64", noExe, &out); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "- folders") || strings.Contains(s, "Full Changelog") || !strings.Contains(s, "Run blurip update") {
		t.Errorf("--check output:\n%s", s)
	}
}
