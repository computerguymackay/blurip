package keydb

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDB returns a KEYDB.cfg with n disc entries, made at created.
func fakeDB(n int, created time.Time) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "; # AACS keydb.cfg file created on %s\n", created.Format("Monday, 02-Jan-06 15:04:05 MST"))
	b.WriteString("| DK | DEVICE_KEY 0x5FB86EF127C19C171E799F61C27BDC2A | DEVICE_NODE 0x0800 ; MKBv01\n")
	for i := range n {
		fmt.Fprintf(&b, "0x%040X = Film %d | D | 2020-08-22 | M | 0xABEAAAA4FBDF3709B52CF66FCD3B871E\n", i, i)
	}
	return []byte(b.String())
}

func zipped(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(data)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseAndCheck(t *testing.T) {
	made := time.Date(2026, 11, 30, 12, 48, 9, 0, time.UTC)
	info, err := Parse(bytes.NewReader(fakeDB(1500, made)))
	if err != nil {
		t.Fatal(err)
	}
	if info.Entries != 1500 || !info.Created.Equal(made) {
		t.Fatalf("got %+v", info)
	}
	if _, err := Check(fakeDB(10, made), Info{}); err == nil {
		t.Error("a database with 10 discs passed")
	}
	if _, err := Check([]byte("<html>busy</html>"), Info{}); err == nil {
		t.Error("an HTML page passed")
	}
	if _, err := Check(fakeDB(1500, made), Info{Entries: 3000}); err == nil {
		t.Error("half the discs of the installed one passed")
	}
	if _, err := Check(fakeDB(2900, made), Info{Entries: 3000}); err != nil {
		t.Errorf("slightly fewer discs failed: %v", err)
	}
}

func TestUnzip(t *testing.T) {
	data := fakeDB(3, time.Now())
	got, err := Unzip(zipped(t, "keydb.cfg", data))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("Unzip = %d bytes, %v", len(got), err)
	}
	if _, err := Unzip(zipped(t, "readme.txt", data)); err == nil {
		t.Error("a zip without keydb.cfg passed")
	}
	if _, err := Unzip([]byte("not a zip")); err == nil {
		t.Error("not a zip passed")
	}
}

func TestInstallKeepsOneBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	for i, want := range []string{"one", "two", "three"} {
		backup, err := Install(path, []byte(want))
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Fatalf("install %d: file has %q", i, got)
		}
		if i == 0 {
			if backup != "" {
				t.Errorf("first install made backup %q", backup)
			}
			continue
		}
		prev := []string{"one", "two"}[i-1]
		if got, _ := os.ReadFile(path + ".bak"); string(got) != prev {
			t.Errorf("install %d: backup has %q, want %q", i, got, prev)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("folder has %d files, want KEYDB.cfg and its .bak", len(entries))
	}
}

func TestFindDirAndTarget(t *testing.T) {
	home := t.TempDir()
	dirs := Dirs(home, "com.makemkv.MakeMKV")
	if _, err := FindDir(dirs); err == nil {
		t.Error("found a folder when there is none")
	}
	// Only the Flatpak's own folder exists (older versions of the app).
	old := filepath.Join(home, ".var/app/com.makemkv.MakeMKV/.MakeMKV")
	os.MkdirAll(old, 0o755)
	if d, err := FindDir(dirs); err != nil || d != old {
		t.Errorf("FindDir = %q, %v; want %q", d, err, old)
	}
	// ~/.MakeMKV with settings wins, and its app_DataDir wins over it.
	mk := filepath.Join(home, ".MakeMKV")
	os.MkdirAll(mk, 0o755)
	os.WriteFile(filepath.Join(mk, "settings.conf"), []byte("app_Key = \"T-x\"\n"), 0o644)
	if d, _ := FindDir(dirs); d != mk {
		t.Errorf("FindDir = %q, want %q", d, mk)
	}
	data := filepath.Join(home, "mkdata")
	os.MkdirAll(data, 0o755)
	os.WriteFile(filepath.Join(mk, "settings.conf"), []byte("app_DataDir = \""+data+"\"\n"), 0o644)
	if d, _ := FindDir(dirs); d != data {
		t.Errorf("FindDir = %q, want app_DataDir %q", d, data)
	}

	if got := Target(data); got != filepath.Join(data, FileName) {
		t.Errorf("Target = %q", got)
	}
	os.WriteFile(filepath.Join(data, "keydb.cfg"), nil, 0o644)
	if got := Target(data); got != filepath.Join(data, "keydb.cfg") {
		t.Errorf("Target = %q, want the existing keydb.cfg", got)
	}
}

func TestClient(t *testing.T) {
	data := fakeDB(MinEntries, time.Now())
	z := zipped(t, "keydb.cfg", data)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fv_download.php":
			if r.URL.Query().Get("lang") != "deu" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("FVDB-ChangeDate-ISO", "20261130T124718Z")
			http.Redirect(w, r, "/export/keydb_deu.zip", http.StatusFound)
		case "/export/keydb_deu.zip":
			w.Write(z)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL}
	ctx := context.Background()
	changed, err := c.Changed(ctx, "deu")
	if err != nil || !changed.Equal(time.Date(2026, 11, 30, 12, 47, 18, 0, time.UTC)) {
		t.Errorf("Changed = %v, %v", changed, err)
	}
	got, err := c.Download(ctx, "deu", nil)
	if err != nil || !bytes.Equal(got, data) {
		t.Errorf("Download = %d bytes, %v", len(got), err)
	}
	if _, err := c.Download(ctx, "xyz", nil); err == nil {
		t.Error("a missing download passed")
	}
}
