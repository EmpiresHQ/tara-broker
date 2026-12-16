// Package update finds, verifies and installs releases of tara-brokerd.
package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// PublicKey is the release signing key, base64 of the raw 32 bytes.
const PublicKey = "d2bMIOA+k+7ER+KpKUvVBWvtuuYQ6m8CUUHstAG1WDg="

const (
	defaultAPI      = "https://api.github.com/repos/EmpiresHQ/tara-broker"
	defaultDownload = "https://github.com/EmpiresHQ/tara-broker/releases/download"

	maxLatestBody  = 1 << 20  // 1 MiB
	maxSumsBody    = 64 << 10 // 64 KiB
	maxArchiveBody = 64 << 20 // 64 MiB
	maxBinarySize  = 64 << 20 // 64 MiB
	maxSignature   = 4096     // anything larger than a signature is wrong anyway

	httpTimeout = 60 * time.Second

	binaryName = "tara-brokerd"
)

// errBadSignature is the one message Fetch reports when the sums do not verify.
var errBadSignature = errors.New("the release signature does not verify")

// Checker finds and fetches releases. Empty fields take the production
// defaults: the GitHub API and download URLs, a client with a 60 s timeout
// that follows redirects only to https URLs, the release public key and the
// running GOOS and GOARCH.
type Checker struct {
	API       string
	Download  string
	Client    *http.Client
	PublicKey ed25519.PublicKey
	GOOS      string
	GOARCH    string
}

func (c *Checker) apiBase() string {
	if c.API != "" {
		return strings.TrimRight(c.API, "/")
	}
	return defaultAPI
}

func (c *Checker) downloadBase() string {
	if c.Download != "" {
		return strings.TrimRight(c.Download, "/")
	}
	return defaultDownload
}

func (c *Checker) goos() string {
	if c.GOOS != "" {
		return c.GOOS
	}
	return runtime.GOOS
}

func (c *Checker) goarch() string {
	if c.GOARCH != "" {
		return c.GOARCH
	}
	return runtime.GOARCH
}

func (c *Checker) httpClient() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return &http.Client{
		Timeout: httpTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return errors.New("refusing a redirect to a URL that is not https")
			}
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

func (c *Checker) signingKey() (ed25519.PublicKey, error) {
	if c.PublicKey != nil {
		if len(c.PublicKey) != ed25519.PublicKeySize {
			return nil, errors.New("the release public key is not 32 bytes")
		}
		return c.PublicKey, nil
	}
	return defaultPublicKey()
}

func defaultPublicKey() (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(PublicKey)
	if err != nil {
		return nil, errors.New("the built-in release public key is not valid base64")
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("the built-in release public key is not 32 bytes")
	}
	return ed25519.PublicKey(raw), nil
}

// Latest asks the GitHub API for the newest release tag. Only a tag of the
// form vMAJOR.MINOR.PATCH is accepted.
func (c *Checker) Latest(ctx context.Context) (tag string, err error) {
	url := c.apiBase() + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", errors.New("could not build the release request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", errors.New("the release check failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("the release check got an unexpected status code")
	}
	body, err := readLimited(resp.Body, maxLatestBody)
	if err != nil {
		return "", errors.New("the release listing could not be read")
	}
	var listing struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return "", errors.New("the release listing is not valid JSON")
	}
	if _, err := parseTag(listing.TagName); err != nil {
		return "", errors.New("the latest release tag is not of the form vMAJOR.MINOR.PATCH")
	}
	return listing.TagName, nil
}

// Newer reports whether tag is a release newer than current. Both must be
// versions of the form vMAJOR.MINOR.PATCH; current may lack the leading "v".
func Newer(current, tag string) bool {
	cur, err := parseVersion(strings.TrimPrefix(current, "v"))
	if err != nil {
		return false
	}
	next, err := parseTag(tag)
	if err != nil {
		return false
	}
	return compareVersions(next, cur) > 0
}

// IsRelease reports whether v names a release: the form vMAJOR.MINOR.PATCH,
// the leading "v" optional. A build whose version is not of that form is a
// development build and never updates. This is the release rule in one place;
// the daemon and the dashboard take their decision from it.
func IsRelease(v string) bool {
	_, err := parseVersion(strings.TrimPrefix(v, "v"))
	return err == nil
}

func parseTag(tag string) ([3]uint64, error) {
	if !strings.HasPrefix(tag, "v") {
		return [3]uint64{}, errors.New("not a release tag")
	}
	return parseVersion(tag[1:])
}

func parseVersion(s string) ([3]uint64, error) {
	var out [3]uint64
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return out, errors.New("not a version")
	}
	for i, part := range parts {
		if part == "" {
			return out, errors.New("not a version")
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return out, errors.New("not a version")
			}
		}
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return out, errors.New("not a version")
		}
		out[i] = n
	}
	return out, nil
}

func compareVersions(a, b [3]uint64) int {
	for i := 0; i < 3; i++ {
		if a[i] > b[i] {
			return 1
		}
		if a[i] < b[i] {
			return -1
		}
	}
	return 0
}

// Fetch downloads the release archive of tag, checks its SHA256SUMS against
// the release signature and the archive against SHA256SUMS, and returns the
// bytes of the tara-brokerd binary inside.
func (c *Checker) Fetch(ctx context.Context, tag string) (binary []byte, err error) {
	if _, err := parseTag(tag); err != nil {
		return nil, errors.New("the release tag is not of the form vMAJOR.MINOR.PATCH")
	}
	key, err := c.signingKey()
	if err != nil {
		return nil, err
	}
	base := c.downloadBase() + "/" + tag

	sums, err := c.download(ctx, base+"/SHA256SUMS", maxSumsBody)
	if err != nil {
		return nil, errors.New("the release checksums could not be downloaded")
	}
	sig, err := c.download(ctx, base+"/SHA256SUMS.sig", maxSignature)
	if err != nil {
		return nil, errors.New("the release signature could not be downloaded")
	}
	if err := verifySignature(key, sums, sig); err != nil {
		return nil, err
	}

	archiveName := "tara-broker-" + c.goos() + "-" + c.goarch() + ".tar.gz"
	archive, err := c.download(ctx, base+"/"+archiveName, maxArchiveBody)
	if err != nil {
		return nil, errors.New("the release archive could not be downloaded")
	}
	want, ok := sumFor(sums, archiveName)
	if !ok {
		return nil, errors.New("SHA256SUMS has no line for the release archive")
	}
	got := sha256.Sum256(archive)
	if !strings.EqualFold(hex.EncodeToString(got[:]), want) {
		return nil, errors.New("the release archive does not match its SHA-256 in SHA256SUMS")
	}
	return extractBinary(archive)
}

func (c *Checker) download(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("could not build the download request")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, errors.New("the download request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("the download got an unexpected status code")
	}
	return readLimited(resp.Body, limit)
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, errors.New("reading the download failed")
	}
	if int64(len(body)) > limit {
		return nil, errors.New("the download is too large")
	}
	return body, nil
}

func verifySignature(pub ed25519.PublicKey, message, sig []byte) error {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return errBadSignature
	}
	if !ed25519.Verify(pub, message, sig) {
		return errBadSignature
	}
	return nil
}

// sumFor returns the hex digest listed for filename in a sha256sum file.
func sumFor(sums []byte, filename string) (string, bool) {
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == filename {
			return fields[0], true
		}
	}
	return "", false
}

func extractBinary(archive []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, errors.New("the release archive is not a gzip stream")
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var binary []byte
	found := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("the release archive is not a valid tar file")
		}
		if hdr.Typeflag != tar.TypeReg || path.Base(hdr.Name) != binaryName {
			continue
		}
		if found {
			return nil, errors.New("the release archive holds more than one tara-brokerd")
		}
		if hdr.Size > maxBinarySize {
			return nil, errors.New("the tara-brokerd in the release archive is too large")
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBinarySize+1))
		if err != nil {
			return nil, errors.New("the tara-brokerd in the release archive could not be read")
		}
		if int64(len(data)) > maxBinarySize {
			return nil, errors.New("the tara-brokerd in the release archive is too large")
		}
		binary = data
		found = true
	}
	if !found {
		return nil, errors.New("the release archive has no tara-brokerd")
	}
	return binary, nil
}

// Replace writes binary to a temporary file next to path, syncs it and renames
// it over path with mode 0755.
func Replace(path string, binary []byte) error {
	return replaceFile(path, binary, os.Rename)
}

func replaceFile(path string, binary []byte, rename func(oldpath, newpath string) error) error {
	if path == "" {
		return errors.New("the target path is empty")
	}
	if len(binary) == 0 {
		return errors.New("the new binary is empty")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tara-brokerd-*")
	if err != nil {
		return errors.New("could not create a temporary file next to the binary")
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return errors.New("could not set the mode of the new binary")
	}
	if _, err := tmp.Write(binary); err != nil {
		_ = tmp.Close()
		return errors.New("could not write the new binary")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return errors.New("could not sync the new binary")
	}
	if err := tmp.Close(); err != nil {
		return errors.New("could not close the new binary")
	}
	if err := rename(tmpName, path); err != nil {
		return errors.New("could not replace the binary")
	}
	cleanup = false
	return nil
}

// Writable reports whether the directory of path can take a new file.
func Writable(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tara-brokerd-write-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}
