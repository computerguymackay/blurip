// Package keydb downloads the AACS key database (KEYDB.cfg) from the
// FindVUK online database and installs it where MakeMKV looks for it.
package keydb

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// BaseURL is the FindVUK online database.
const BaseURL = "http://fvonline-db.bplaced.net"

// FileName is the name MakeMKV looks for in its data folder.
const FileName = "KEYDB.cfg"

// DefaultLanguage is the database whose disc titles are in English.
const DefaultLanguage = "eng"

// Languages are the databases the site offers, by ISO 639-2 code. Only
// the disc titles differ between them; the keys are the same.
var Languages = map[string]string{
	"cat": "Catalan", "ces": "Czech", "dan": "Danish", "deu": "German",
	"eng": "English", "fin": "Finnish", "fra": "French", "ita": "Italian",
	"jpn": "Japanese", "kor": "Korean", "nld": "Dutch", "nor": "Norwegian",
	"por": "Portuguese", "rus": "Russian", "spa": "Spanish", "swe": "Swedish",
}

// LanguageCodes returns the language codes, sorted.
func LanguageCodes() []string {
	var codes []string
	for c := range Languages {
		codes = append(codes, c)
	}
	slices.Sort(codes)
	return codes
}

// MinEntries is the fewest disc entries a downloaded database may have:
// the real one has well over 100,000, so fewer means a broken download.
const MinEntries = 1000

// maxZip and maxFile cap the download and what it unzips to (the real
// ones are about 25 MB and 70 MB).
const (
	maxZip  = 512 << 20
	maxFile = 1 << 30
)

// Client fetches the database.
type Client struct {
	HTTP    *http.Client // nil = a client with a 10-minute timeout
	BaseURL string       // "" = BaseURL
	Agent   string       // User-Agent
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (c *Client) downloadURL(lang string) string {
	base := c.BaseURL
	if base == "" {
		base = BaseURL
	}
	return strings.TrimRight(base, "/") + "/fv_download.php?lang=" + lang
}

func (c *Client) request(ctx context.Context, method, url string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	if c.Agent != "" {
		req.Header.Set("User-Agent", c.Agent)
	}
	return req, nil
}

// Changed asks when the database last changed, without downloading it.
// The site answers its download link with that date in a header.
func (c *Client) Changed(ctx context.Context, lang string) (time.Time, error) {
	req, err := c.request(ctx, http.MethodHead, c.downloadURL(lang))
	if err != nil {
		return time.Time{}, err
	}
	hc := *c.http()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return time.Time{}, err
	}
	resp.Body.Close()
	for _, h := range []string{"FVDB-ChangeDate-ISO", "FVDB_ChangeDate_ISO"} {
		if v := resp.Header.Get(h); v != "" {
			return time.Parse("20060102T150405Z", v)
		}
	}
	return time.Time{}, errors.New("the key database site didn't say when it last changed")
}

// Download fetches the zipped database in one language and returns the
// KEYDB.cfg inside it. progress, if not nil, is told the download's size
// once known (-1 if the site doesn't say).
func (c *Client) Download(ctx context.Context, lang string, progress func(size int64)) ([]byte, error) {
	req, err := c.request(ctx, http.MethodGet, c.downloadURL(lang))
	if err != nil {
		return nil, err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading the key database: %s", resp.Status)
	}
	if progress != nil {
		progress(resp.ContentLength)
	}
	zipped, err := io.ReadAll(io.LimitReader(resp.Body, maxZip+1))
	if err != nil {
		return nil, fmt.Errorf("downloading the key database: %w", err)
	}
	if len(zipped) > maxZip {
		return nil, errors.New("the key database download is far bigger than expected")
	}
	return Unzip(zipped)
}

// Unzip returns the keydb.cfg in a zip file.
func Unzip(zipped []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		return nil, fmt.Errorf("the key database download isn't a zip file (%w)", err)
	}
	for _, f := range zr.File {
		if !strings.EqualFold(filepath.Base(f.Name), FileName) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxFile+1))
		if err != nil {
			return nil, fmt.Errorf("unzipping the key database: %w", err)
		}
		if len(data) > maxFile {
			return nil, errors.New("the key database is far bigger than expected")
		}
		return data, nil
	}
	return nil, errors.New("the key database download has no keydb.cfg in it")
}

// Info describes a KEYDB.cfg.
type Info struct {
	Entries int       // discs it has keys for
	Created time.Time // from its first line; zero if it doesn't say
}

var (
	entryRE   = regexp.MustCompile(`^0x[0-9A-Fa-f]{40}\s*=`)
	createdRE = regexp.MustCompile(`created on (\w+, \d{2}-\w{3}-\d{2} \d{2}:\d{2}:\d{2} UTC)`)
)

// Parse counts a KEYDB.cfg's disc entries and reads when it was made.
func Parse(r io.Reader) (Info, error) {
	var info Info
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	first := true
	for sc.Scan() {
		line := sc.Bytes()
		if first {
			first = false
			if m := createdRE.FindSubmatch(line); m != nil {
				if t, err := time.Parse("Monday, 02-Jan-06 15:04:05 MST", string(m[1])); err == nil {
					info.Created = t.UTC()
				}
			}
		}
		if entryRE.Match(line) {
			info.Entries++
		}
	}
	return info, sc.Err()
}

// ParseFile is Parse on a file. A missing file is fs.ErrNotExist.
func ParseFile(path string) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	return Parse(f)
}

// Check says whether data looks like a whole key database, compared with
// the one installed now (zero Info if there's none).
func Check(data []byte, now Info) (Info, error) {
	info, err := Parse(bytes.NewReader(data))
	if err != nil {
		return info, fmt.Errorf("reading the downloaded key database: %w", err)
	}
	if info.Entries < MinEntries {
		return info, fmt.Errorf("the downloaded key database has only %d discs in it: it looks broken, so the current one was kept", info.Entries)
	}
	if now.Entries > 0 && info.Entries < now.Entries*9/10 {
		return info, fmt.Errorf("the downloaded key database has %d discs, far fewer than the %d in the current one: it looks broken, so the current one was kept (--force installs it anyway)", info.Entries, now.Entries)
	}
	return info, nil
}

// Settings returns MakeMKV's settings.conf values.
func Settings(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		vals[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	return vals, sc.Err()
}

// Dirs returns the folders MakeMKV might keep its settings in, best
// first: ~/.MakeMKV (the Flathub app shares this one too), then the
// Flatpak's own folder, which older versions of the app used.
func Dirs(home, flatpakApp string) []string {
	dirs := []string{filepath.Join(home, ".MakeMKV")}
	if flatpakApp != "" {
		dirs = append(dirs, filepath.Join(home, ".var", "app", flatpakApp, ".MakeMKV"))
	}
	return dirs
}

// FindDir returns the folder MakeMKV reads KEYDB.cfg from: its data
// folder (app_DataDir) if settings.conf names one that exists, otherwise
// the first of dirs with MakeMKV's settings in it, otherwise the first
// that exists.
func FindDir(dirs []string) (string, error) {
	for _, d := range dirs {
		vals, err := Settings(filepath.Join(d, "settings.conf"))
		if err != nil {
			continue
		}
		if dd := vals["app_DataDir"]; dd != "" {
			if fi, err := os.Stat(dd); err == nil && fi.IsDir() {
				return dd, nil
			}
		}
		return d, nil
	}
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d, nil
		}
	}
	return "", fmt.Errorf("MakeMKV's settings folder wasn't found (looked for %s): run MakeMKV once, or name the folder with --dir", strings.Join(dirs, ", "))
}

// Target returns the key database's path in dir. An existing file named
// keydb.cfg in another case is used as it is.
func Target(dir string) string {
	path := filepath.Join(dir, FileName)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Type().IsRegular() && strings.EqualFold(e.Name(), FileName) {
			return filepath.Join(dir, e.Name())
		}
	}
	return path
}

// Install writes data to path, keeping the file it replaces as path.bak
// (one backup: an older one is replaced). MakeMKV never sees a partly
// written file: the new one is written alongside, then renamed over.
func Install(path string, data []byte) (backup string, err error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".keydb-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err == nil {
		backup = path + ".bak"
		if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		// A hard link keeps the old file in place until the rename
		// below replaces it; copy if links aren't allowed.
		if err := os.Link(path, backup); err != nil {
			if err := copyFile(path, backup); err != nil {
				return "", fmt.Errorf("backing up %s: %w", path, err)
			}
		}
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return backup, nil
}

func copyFile(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o644)
}
