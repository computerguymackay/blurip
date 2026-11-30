// Package selfupdate finds blurip's latest release on GitHub and
// replaces the running binary with it.
package selfupdate

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Repo is blurip's GitHub repository.
const Repo = "computerguymackay/blurip"

// maxBinary caps a downloaded binary (blurip is about 15 MB).
const maxBinary = 256 << 20

// Release is a GitHub release.
type Release struct {
	Tag    string  `json:"tag_name"`
	Body   string  `json:"body"`
	URL    string  `json:"html_url"`
	Assets []Asset `json:"assets"`
}

// Asset is a file attached to a release.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

// Asset returns the release's file with this name.
func (r Release) Asset(name string) (Asset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return Asset{}, false
}

// BinaryName is the release file for an architecture (GOARCH).
func BinaryName(tag, arch string) string {
	return "blurip-" + tag + "-linux-" + arch
}

// Client talks to GitHub.
type Client struct {
	HTTP  *http.Client // nil = a client with a 10-minute timeout
	API   string       // "" = https://api.github.com
	Repo  string       // "" = Repo
	Agent string       // User-Agent
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (c *Client) get(ctx context.Context, url string, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.Agent != "" {
		req.Header.Set("User-Agent", c.Agent)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return resp, nil
}

// Latest returns the latest release.
func (c *Client) Latest(ctx context.Context) (Release, error) {
	api, repo := c.API, c.Repo
	if api == "" {
		api = "https://api.github.com"
	}
	if repo == "" {
		repo = Repo
	}
	resp, err := c.get(ctx, strings.TrimRight(api, "/")+"/repos/"+repo+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return Release{}, fmt.Errorf("finding the latest release: %w", err)
	}
	defer resp.Body.Close()
	var r Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return Release{}, fmt.Errorf("reading the latest release: %w", err)
	}
	if r.Tag == "" {
		return Release{}, errors.New("the latest release has no version")
	}
	return r, nil
}

// Fetch downloads a release's binary for arch and checks it against the
// release's SHA256SUMS.
func (c *Client) Fetch(ctx context.Context, r Release, arch string) ([]byte, error) {
	name := BinaryName(r.Tag, arch)
	bin, ok := r.Asset(name)
	if !ok {
		return nil, fmt.Errorf("release %s has no %s", r.Tag, name)
	}
	sums, ok := r.Asset("SHA256SUMS")
	if !ok {
		return nil, fmt.Errorf("release %s has no SHA256SUMS to check it against", r.Tag)
	}
	want, err := c.sum(ctx, sums.URL, name)
	if err != nil {
		return nil, err
	}
	resp, err := c.get(ctx, bin.URL, "application/octet-stream")
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", name, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBinary+1))
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", name, err)
	}
	if len(data) > maxBinary {
		return nil, fmt.Errorf("%s is far bigger than expected", name)
	}
	got := sha256.Sum256(data)
	if hex.EncodeToString(got[:]) != want {
		return nil, fmt.Errorf("%s doesn't match its checksum in SHA256SUMS: the download is damaged, nothing was changed", name)
	}
	return data, nil
}

func (c *Client) sum(ctx context.Context, url, name string) (string, error) {
	resp, err := c.get(ctx, url, "application/octet-stream")
	if err != nil {
		return "", fmt.Errorf("downloading SHA256SUMS: %w", err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("SHA256SUMS has no checksum for %s", name)
}

var versionRE = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(.*)$`)

// Version is a parsed vX.Y.Z version. Local says it's a build made after
// that release (git describe adds -N-gHASH, and -dirty).
type Version struct {
	Parts [3]int
	Local bool
}

// ParseVersion parses vX.Y.Z, with or without git describe's suffix.
func ParseVersion(s string) (Version, bool) {
	m := versionRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Version{}, false
	}
	var v Version
	for i := range 3 {
		v.Parts[i], _ = strconv.Atoi(m[i+1])
	}
	v.Local = m[4] != ""
	return v, true
}

// Newer says whether a is a later release than b.
func Newer(a, b Version) bool {
	for i := range 3 {
		if a.Parts[i] != b.Parts[i] {
			return a.Parts[i] > b.Parts[i]
		}
	}
	return false
}

// Executable returns the path of the running binary, links followed.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// Install replaces the binary at path with data. The new binary is
// written alongside and must run (`version` must print a blurip
// version) before it is renamed over the old one, so a failure leaves
// the old one in place. Programs already running carry on with the old.
func Install(ctx context.Context, path string, data []byte) error {
	dir := filepath.Dir(path)
	mode := os.FileMode(0o755)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm() | 0o111
	}
	tmp, err := os.CreateTemp(dir, ".blurip-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, tmp.Name(), "version").Output()
	if err != nil || !bytes.HasPrefix(out, []byte("blurip ")) {
		return fmt.Errorf("the downloaded blurip doesn't run here (%v), nothing was changed", err)
	}
	return os.Rename(tmp.Name(), path)
}
