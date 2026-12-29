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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
)

func testKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return pub, priv
}

func makeArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		data := []byte(files[name])
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("write tar entry: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func sumsLine(name string, data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

func serveFiles(t *testing.T, files map[string][]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatest(t *testing.T) {
	var gotPath, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"tag_name":"v1.4.2","name":"ignored"}`)
	}))
	defer srv.Close()

	c := &Checker{API: srv.URL}
	tag, err := c.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest returned an error: %v", err)
	}
	if tag != "v1.4.2" {
		t.Errorf("Latest tag = %q, want %q", tag, "v1.4.2")
	}
	if gotPath != "/releases/latest" {
		t.Errorf("requested path = %q, want %q", gotPath, "/releases/latest")
	}
	if gotAccept != "application/vnd.github+json" {
		t.Errorf("Accept header = %q, want %q", gotAccept, "application/vnd.github+json")
	}
}

func TestLatestBadTag(t *testing.T) {
	cases := []struct {
		name string
		tag  string
	}{
		{"empty", ""},
		{"dev", "dev"},
		{"no v", "1.2.3"},
		{"short", "v1.2"},
		{"prerelease", "v1.2.3-rc1"},
		{"letters", "vx.y.z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"tag_name":%q}`, tc.tag)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()

			c := &Checker{API: srv.URL}
			tag, err := c.Latest(context.Background())
			if err == nil {
				t.Fatalf("Latest accepted tag %q, want an error", tc.tag)
			}
			if tag != "" {
				t.Errorf("Latest returned tag %q on error, want empty", tag)
			}
		})
	}

	t.Run("status 500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"tag_name":"v1.2.3"}`, http.StatusInternalServerError)
		}))
		defer srv.Close()

		c := &Checker{API: srv.URL}
		tag, err := c.Latest(context.Background())
		if err == nil {
			t.Fatal("Latest accepted a 500 response, want an error")
		}
		if tag != "" {
			t.Errorf("Latest returned tag %q on error, want empty", tag)
		}
	})
}

func TestNewer(t *testing.T) {
	cases := []struct {
		current string
		tag     string
		want    bool
	}{
		{"v1.2.3", "v1.2.3", false},
		{"v1.2.3", "v1.2.2", false},
		{"v1.2.3", "v1.2.4", true},
		{"v1.2.3", "v1.3.0", true},
		{"v1.2.3", "v2.0.0", true},
		{"v2.0.0", "v1.9.9", false},
		{"v1.9.0", "v1.10.0", true},
		{"v1.10.0", "v1.9.0", false},
		{"dev", "v1.0.0", false},
		{"v1.2.3", "dev", false},
		{"", "v1.0.0", false},
		{"1.2.3", "v1.2.4", true},
		{"1.2.3", "v1.2.3", false},
		{"1.2.3", "1.2.4", false},
		{"v1.2.3", "1.2.4", false},
		{"v1.2", "v1.3.0", false},
		{"garbage", "v1.0.0", false},
		{"v1.2.3", "garbage", false},
		{"v1.2.3.4", "v1.2.4", false},
		{"v1.2.3", "vv1.2.4", false},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("current=%s tag=%s", tc.current, tc.tag)
		t.Run(name, func(t *testing.T) {
			if got := Newer(tc.current, tc.tag); got != tc.want {
				t.Errorf("Newer(%q, %q) = %v, want %v", tc.current, tc.tag, got, tc.want)
			}
		})
	}
}

func TestFetchHappy(t *testing.T) {
	pub, priv := testKeyPair(t)
	const tag = "v1.2.4"
	const archiveName = "tara-broker-linux-amd64.tar.gz"
	const otherName = "tara-broker-darwin-arm64.tar.gz"
	binary := []byte("#!/bin/sh\necho new binary\n")

	t.Run("binary at archive root", func(t *testing.T) {
		archive := makeArchive(t, map[string]string{
			"README.txt":   "readme",
			"tara-brokerd": string(binary),
		})
		other := makeArchive(t, map[string]string{"tara-brokerd": "darwin binary"})
		sums := []byte(sumsLine(archiveName, archive) + sumsLine(otherName, other))
		files := map[string][]byte{
			"/download/" + tag + "/SHA256SUMS":     sums,
			"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, sums),
			"/download/" + tag + "/" + archiveName: archive,
		}
		srv := serveFiles(t, files)
		c := &Checker{
			Download:  srv.URL + "/download",
			Client:    srv.Client(),
			PublicKey: pub,
			GOOS:      "linux",
			GOARCH:    "amd64",
		}
		got, err := c.Fetch(context.Background(), tag)
		if err != nil {
			t.Fatalf("Fetch returned an error: %v", err)
		}
		if !bytes.Equal(got, binary) {
			t.Errorf("Fetch returned %d bytes, want the %d bytes of tara-brokerd", len(got), len(binary))
		}
	})

	t.Run("binary in subdirectory", func(t *testing.T) {
		archive := makeArchive(t, map[string]string{
			"tara-broker-1.2.4/tara-brokerd": string(binary),
		})
		sums := []byte(sumsLine(archiveName, archive))
		files := map[string][]byte{
			"/download/" + tag + "/SHA256SUMS":     sums,
			"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, sums),
			"/download/" + tag + "/" + archiveName: archive,
		}
		srv := serveFiles(t, files)
		c := &Checker{
			Download:  srv.URL + "/download",
			Client:    srv.Client(),
			PublicKey: pub,
			GOOS:      "linux",
			GOARCH:    "amd64",
		}
		got, err := c.Fetch(context.Background(), tag)
		if err != nil {
			t.Fatalf("Fetch returned an error: %v", err)
		}
		if !bytes.Equal(got, binary) {
			t.Errorf("Fetch returned %d bytes, want the %d bytes of tara-brokerd", len(got), len(binary))
		}
	})

	t.Run("darwin archive with app bundle", func(t *testing.T) {
		const appArchiveName = "tara-broker-darwin-arm64.tar.gz"
		archive := makeArchive(t, map[string]string{
			"tara-broker-darwin-arm64/tara-brokerd":                                   string(binary),
			"tara-broker-darwin-arm64/Tara.app/Contents/MacOS/Tara":                   "app binary",
			"tara-broker-darwin-arm64/Tara.app/Contents/Info.plist":                   "plist",
			"tara-broker-darwin-arm64/Tara.app/Contents/_CodeSignature/CodeResources": "signature",
		})
		sums := []byte(sumsLine(appArchiveName, archive))
		files := map[string][]byte{
			"/download/" + tag + "/SHA256SUMS":        sums,
			"/download/" + tag + "/SHA256SUMS.sig":    ed25519.Sign(priv, sums),
			"/download/" + tag + "/" + appArchiveName: archive,
		}
		srv := serveFiles(t, files)
		c := &Checker{
			Download:  srv.URL + "/download",
			Client:    srv.Client(),
			PublicKey: pub,
			GOOS:      "darwin",
			GOARCH:    "arm64",
		}
		got, err := c.Fetch(context.Background(), tag)
		if err != nil {
			t.Fatalf("Fetch returned an error: %v", err)
		}
		if !bytes.Equal(got, binary) {
			t.Errorf("Fetch returned %d bytes, want the %d bytes of tara-brokerd", len(got), len(binary))
		}
	})

	t.Run("default GOOS and GOARCH", func(t *testing.T) {
		name := "tara-broker-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
		archive := makeArchive(t, map[string]string{"tara-brokerd": string(binary)})
		sums := []byte(sumsLine(name, archive))
		files := map[string][]byte{
			"/download/" + tag + "/SHA256SUMS":     sums,
			"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, sums),
			"/download/" + tag + "/" + name:        archive,
		}
		srv := serveFiles(t, files)
		c := &Checker{
			Download:  srv.URL + "/download",
			Client:    srv.Client(),
			PublicKey: pub,
		}
		got, err := c.Fetch(context.Background(), tag)
		if err != nil {
			t.Fatalf("Fetch returned an error: %v", err)
		}
		if !bytes.Equal(got, binary) {
			t.Errorf("Fetch returned %d bytes, want the %d bytes of tara-brokerd", len(got), len(binary))
		}
	})

	t.Run("bad tag is rejected", func(t *testing.T) {
		c := &Checker{Download: "http://127.0.0.1:1", PublicKey: pub}
		if _, err := c.Fetch(context.Background(), "../evil"); err == nil {
			t.Fatal("Fetch accepted a tag that is not vMAJOR.MINOR.PATCH, want an error")
		}
	})
}

func TestFetchBadSignature(t *testing.T) {
	pub, priv := testKeyPair(t)
	_, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate second key: %v", err)
	}
	const tag = "v1.2.4"
	const archiveName = "tara-broker-linux-amd64.tar.gz"
	archive := makeArchive(t, map[string]string{"tara-brokerd": "binary"})
	sums := []byte(sumsLine(archiveName, archive))
	goodSig := ed25519.Sign(priv, sums)

	cases := []struct {
		name string
		sig  []byte
		sums []byte
	}{
		{"signed by another key", ed25519.Sign(otherPriv, sums), sums},
		{"signature over other sums", goodSig, []byte(sumsLine(archiveName, archive) + "\n")},
		{"too short", goodSig[:63], sums},
		{"zeros", make([]byte, 64), sums},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var archiveHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/download/" + tag + "/SHA256SUMS":
					_, _ = w.Write(tc.sums)
				case "/download/" + tag + "/SHA256SUMS.sig":
					_, _ = w.Write(tc.sig)
				case "/download/" + tag + "/" + archiveName:
					archiveHits.Add(1)
					_, _ = w.Write(archive)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			c := &Checker{
				Download:  srv.URL + "/download",
				Client:    srv.Client(),
				PublicKey: pub,
				GOOS:      "linux",
				GOARCH:    "amd64",
			}
			got, err := c.Fetch(context.Background(), tag)
			if err == nil {
				t.Fatalf("Fetch accepted a bad signature, returned %d bytes", len(got))
			}
			if err.Error() != "the release signature does not verify" {
				t.Errorf("error = %q, want %q", err.Error(), "the release signature does not verify")
			}
			if archiveHits.Load() != 0 {
				t.Errorf("Fetch downloaded the archive %d time(s) though the signature was bad", archiveHits.Load())
			}
		})
	}
}

func TestFetchWrongSum(t *testing.T) {
	pub, priv := testKeyPair(t)
	const tag = "v1.2.4"
	const archiveName = "tara-broker-linux-amd64.tar.gz"
	archive := makeArchive(t, map[string]string{"tara-brokerd": "binary"})
	wrongHex := strings.Repeat("0", 64)
	sums := []byte(wrongHex + "  " + archiveName + "\n")
	files := map[string][]byte{
		"/download/" + tag + "/SHA256SUMS":     sums,
		"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, sums),
		"/download/" + tag + "/" + archiveName: archive,
	}
	srv := serveFiles(t, files)
	c := &Checker{
		Download:  srv.URL + "/download",
		Client:    srv.Client(),
		PublicKey: pub,
		GOOS:      "linux",
		GOARCH:    "amd64",
	}
	got, err := c.Fetch(context.Background(), tag)
	if err == nil {
		t.Fatalf("Fetch accepted an archive whose sha256 does not match, returned %d bytes", len(got))
	}
	if want := "the release archive does not match its SHA-256 in SHA256SUMS"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), wrongHex) {
		t.Error("the error contains the downloaded checksum from SHA256SUMS")
	}
}

func TestFetchMissingSumLine(t *testing.T) {
	pub, priv := testKeyPair(t)
	const tag = "v1.2.4"
	const archiveName = "tara-broker-linux-amd64.tar.gz"
	archive := makeArchive(t, map[string]string{"tara-brokerd": "binary"})
	sums := []byte(sumsLine("tara-broker-darwin-arm64.tar.gz", archive))
	files := map[string][]byte{
		"/download/" + tag + "/SHA256SUMS":     sums,
		"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, sums),
		"/download/" + tag + "/" + archiveName: archive,
	}
	srv := serveFiles(t, files)
	c := &Checker{
		Download:  srv.URL + "/download",
		Client:    srv.Client(),
		PublicKey: pub,
		GOOS:      "linux",
		GOARCH:    "amd64",
	}
	got, err := c.Fetch(context.Background(), tag)
	if err == nil {
		t.Fatalf("Fetch accepted a signed SHA256SUMS without a line for %s, returned %d bytes", archiveName, len(got))
	}
}

func TestFetchTooLarge(t *testing.T) {
	t.Run("archive over 64 MiB", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		const tag = "v1.2.4"
		const archiveName = "tara-broker-linux-amd64.tar.gz"
		sums := []byte(strings.Repeat("0", 64) + "  " + archiveName + "\n")
		sig := ed25519.Sign(priv, sums)
		chunk := make([]byte, 1<<20)
		const limit = 64 << 20

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/download/" + tag + "/SHA256SUMS":
				_, _ = w.Write(sums)
			case "/download/" + tag + "/SHA256SUMS.sig":
				_, _ = w.Write(sig)
			case "/download/" + tag + "/" + archiveName:
				remaining := limit + 1
				for remaining > 0 {
					n := len(chunk)
					if remaining < n {
						n = remaining
					}
					if _, err := w.Write(chunk[:n]); err != nil {
						return
					}
					remaining -= n
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c := &Checker{
			Download:  srv.URL + "/download",
			Client:    srv.Client(),
			PublicKey: pub,
			GOOS:      "linux",
			GOARCH:    "amd64",
		}
		got, err := c.Fetch(context.Background(), tag)
		if err == nil {
			t.Fatalf("Fetch accepted an archive larger than 64 MiB, returned %d bytes", len(got))
		}
		if want := "the release archive could not be downloaded"; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	})

	t.Run("sums over 64 KiB", func(t *testing.T) {
		pub, _ := testKeyPair(t)
		const tag = "v1.2.4"
		chunk := bytes.Repeat([]byte("a"), 4096)
		const limit = 64 << 10
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/download/"+tag+"/SHA256SUMS" {
				http.NotFound(w, r)
				return
			}
			remaining := limit + 1
			for remaining > 0 {
				n := len(chunk)
				if remaining < n {
					n = remaining
				}
				if _, err := w.Write(chunk[:n]); err != nil {
					return
				}
				remaining -= n
			}
		}))
		defer srv.Close()

		c := &Checker{
			Download:  srv.URL + "/download",
			Client:    srv.Client(),
			PublicKey: pub,
			GOOS:      "linux",
			GOARCH:    "amd64",
		}
		got, err := c.Fetch(context.Background(), tag)
		if err == nil {
			t.Fatalf("Fetch accepted SHA256SUMS larger than 64 KiB, returned %d bytes", len(got))
		}
		if want := "the release checksums could not be downloaded"; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	})
}

func TestFetchNoBinaryInArchive(t *testing.T) {
	pub, priv := testKeyPair(t)
	const tag = "v1.2.4"
	const archiveName = "tara-broker-linux-amd64.tar.gz"

	cases := []struct {
		name  string
		files map[string]string
	}{
		{"no tara-brokerd", map[string]string{"README.txt": "readme", "bin/other": "x"}},
		{"two tara-brokerd", map[string]string{"a/tara-brokerd": "one", "b/tara-brokerd": "two"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archive := makeArchive(t, tc.files)
			sums := []byte(sumsLine(archiveName, archive))
			files := map[string][]byte{
				"/download/" + tag + "/SHA256SUMS":     sums,
				"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, sums),
				"/download/" + tag + "/" + archiveName: archive,
			}
			srv := serveFiles(t, files)
			c := &Checker{
				Download:  srv.URL + "/download",
				Client:    srv.Client(),
				PublicKey: pub,
				GOOS:      "linux",
				GOARCH:    "amd64",
			}
			got, err := c.Fetch(context.Background(), tag)
			if err == nil {
				t.Fatalf("Fetch accepted an archive that does not hold exactly one tara-brokerd, returned %d bytes", len(got))
			}
		})
	}
}

func TestFetchRefusesHTTPRedirect(t *testing.T) {
	pub, _ := testKeyPair(t)
	const tag = "v1.2.4"
	const archiveName = "tara-broker-linux-amd64.tar.gz"
	archive := makeArchive(t, map[string]string{"tara-brokerd": "binary"})
	sums := []byte(sumsLine(archiveName, archive))
	var redirected atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download/" + tag + "/SHA256SUMS":
			http.Redirect(w, r, "http://"+r.Host+"/elsewhere", http.StatusFound)
		case "/elsewhere":
			redirected.Add(1)
			_, _ = w.Write(sums)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Client is nil so the checker's default client and its redirect policy
	// are used.
	c := &Checker{
		Download:  srv.URL + "/download",
		PublicKey: pub,
		GOOS:      "linux",
		GOARCH:    "amd64",
	}
	got, err := c.Fetch(context.Background(), tag)
	if err == nil {
		t.Fatalf("Fetch followed an http redirect, returned %d bytes", len(got))
	}
	if redirected.Load() != 0 {
		t.Errorf("Fetch followed the redirect %d time(s) to an http URL", redirected.Load())
	}
}

func TestReplaceAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tara-brokerd")
	if err := os.WriteFile(path, []byte("old-binary"), 0o644); err != nil {
		t.Fatalf("write old binary: %v", err)
	}
	oldLink := filepath.Join(dir, "old-link")
	if err := os.Link(path, oldLink); err != nil {
		t.Fatalf("hard link old binary: %v", err)
	}

	renameCalled := false
	rename := func(oldpath, newpath string) error {
		renameCalled = true
		if newpath != path {
			t.Errorf("rename target = %q, want %q", newpath, path)
		}
		if filepath.Dir(oldpath) != dir {
			t.Errorf("temp file directory = %q, want %q", filepath.Dir(oldpath), dir)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read destination before rename: %v", err)
		}
		if string(before) != "old-binary" {
			t.Errorf("destination before rename has %d bytes, want the old binary", len(before))
		}
		return os.Rename(oldpath, newpath)
	}
	if err := replaceFile(path, []byte("new-binary"), rename); err != nil {
		t.Fatalf("replaceFile returned an error: %v", err)
	}
	if !renameCalled {
		t.Fatal("replaceFile did not call the rename function")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read replaced binary: %v", err)
	}
	if string(got) != "new-binary" {
		t.Errorf("content after Replace has %d bytes, want the new binary", len(got))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat replaced binary: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("mode after Replace = %o, want 755", info.Mode().Perm())
	}
	oldGot, err := os.ReadFile(oldLink)
	if err != nil {
		t.Fatalf("read old link: %v", err)
	}
	if string(oldGot) != "old-binary" {
		t.Error("the old file changed; Replace must write a temp file and rename it over the path")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory: %v", err)
	}
	if len(entries) != 2 {
		t.Errorf("directory has %d entries after Replace, want 2 (the binary and the hard link)", len(entries))
	}

	if err := Replace("", []byte("new-binary")); err == nil {
		t.Error("Replace accepted an empty path, want an error")
	}
	if err := Replace(path, nil); err == nil {
		t.Error("Replace accepted an empty binary, want an error")
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read binary after rejected Replace: %v", err)
	}
	if string(got) != "new-binary" {
		t.Error("a rejected Replace changed the binary")
	}
	missing := filepath.Join(dir, "missing", "tara-brokerd")
	if err := Replace(missing, []byte("new-binary")); err == nil {
		t.Error("Replace into a missing directory returned nil, want an error")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Error("Replace created the missing directory")
	}

	if err := Replace(path, []byte("third-binary")); err != nil {
		t.Fatalf("Replace returned an error: %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read binary after Replace: %v", err)
	}
	if string(got) != "third-binary" {
		t.Errorf("content after Replace has %d bytes, want the third binary", len(got))
	}
}

func TestWritable(t *testing.T) {
	dir := t.TempDir()
	if !Writable(filepath.Join(dir, "tara-brokerd")) {
		t.Error("Writable = false for an existing directory, want true")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("Writable left %d file(s) behind, want none", len(entries))
	}
	if Writable(filepath.Join(dir, "missing", "tara-brokerd")) {
		t.Error("Writable = true for a missing directory, want false")
	}
	file := filepath.Join(dir, "plain-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if Writable(filepath.Join(file, "tara-brokerd")) {
		t.Error("Writable = true when the parent is a file, want false")
	}
	if Writable("") {
		t.Error("Writable = true for an empty path, want false")
	}
}

func TestOpenSSLSignatureVerifies(t *testing.T) {
	pubB64, err := os.ReadFile(filepath.Join("testdata", "openssl-pub.b64"))
	if err != nil {
		t.Fatalf("read public key fixture: %v", err)
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(pubB64)))
	if err != nil {
		t.Fatalf("decode public key fixture: %v", err)
	}
	if len(pub) != ed25519.PublicKeySize {
		t.Fatalf("fixture public key is %d bytes, want %d", len(pub), ed25519.PublicKeySize)
	}

	msg, err := os.ReadFile(filepath.Join("testdata", "openssl-msg.txt"))
	if err != nil {
		t.Fatalf("read message fixture: %v", err)
	}
	if string(msg) != "abc123  tara-broker-linux-amd64.tar.gz\n" {
		t.Fatal("message fixture does not match the openssl vector")
	}

	sigB64, err := os.ReadFile(filepath.Join("testdata", "openssl-sig.b64"))
	if err != nil {
		t.Fatalf("read signature fixture: %v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigB64)))
	if err != nil {
		t.Fatalf("decode signature fixture: %v", err)
	}
	if len(sig) != ed25519.SignatureSize {
		t.Fatalf("fixture signature is %d bytes, want %d", len(sig), ed25519.SignatureSize)
	}

	if err := verifySignature(ed25519.PublicKey(pub), msg, sig); err != nil {
		t.Fatalf("verifySignature rejected the openssl vector: %v", err)
	}

	tampered := []byte(strings.Replace(string(msg), "abc123", "abc124", 1))
	if err := verifySignature(ed25519.PublicKey(pub), tampered, sig); err == nil {
		t.Fatal("verifySignature accepted a tampered message, want an error")
	} else if err.Error() != "the release signature does not verify" {
		t.Errorf("error = %q, want %q", err.Error(), "the release signature does not verify")
	}

	if err := verifySignature(ed25519.PublicKey(pub), msg, sig[:63]); err == nil {
		t.Fatal("verifySignature accepted a 63-byte signature, want an error")
	} else if err.Error() != "the release signature does not verify" {
		t.Errorf("error = %q, want %q", err.Error(), "the release signature does not verify")
	}
}

func TestPublicKeyParses(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(PublicKey)
	if err != nil {
		t.Fatalf("PublicKey is not valid base64: %v", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		t.Fatalf("PublicKey decodes to %d bytes, want %d", len(raw), ed25519.PublicKeySize)
	}
	key, err := defaultPublicKey()
	if err != nil {
		t.Fatalf("defaultPublicKey returned an error: %v", err)
	}
	if len(key) != ed25519.PublicKeySize {
		t.Fatalf("defaultPublicKey returned %d bytes, want %d", len(key), ed25519.PublicKeySize)
	}
	if !bytes.Equal(key, raw) {
		t.Error("defaultPublicKey does not match the PublicKey constant")
	}
}

func TestIsRelease(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"v1.2.3", true},
		{"1.2.3", true},
		{"v0.0.0", true},
		{"v10.20.30", true},
		{"dev", false},
		{"", false},
		{"v", false},
		{"v1.2", false},
		{"v1.2.3.4", false},
		{"1.2.3.4", false},
		{"v1.2.x", false},
		{"vv1.2.3", false},
		{"1..3", false},
		{"1.2.3 ", false},
		{"18446744073709551616.0.0", false},
	}
	for _, tc := range cases {
		t.Run(tc.version, func(t *testing.T) {
			if got := IsRelease(tc.version); got != tc.want {
				t.Errorf("IsRelease(%q) = %v, want %v", tc.version, got, tc.want)
			}
		})
	}
}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", rel))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(data)
}

func requireSubstrings(t *testing.T, label, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not contain %q", label, want)
		}
	}
}

func hasExactLine(text, want string) bool {
	for _, line := range strings.Split(text, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

func hasLineWith(text string, tokens ...string) bool {
	for _, line := range strings.Split(text, "\n") {
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(line, tok) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func hasMatrixItem(text string, wants ...string) bool {
	var item []string
	flush := func() bool {
		if len(item) == 0 {
			return false
		}
		joined := strings.Join(item, "\n")
		for _, want := range wants {
			if !strings.Contains(joined, want) {
				return false
			}
		}
		return true
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- ") {
			if flush() {
				return true
			}
			item = []string{trimmed}
			continue
		}
		if len(item) > 0 && trimmed != "" {
			item = append(item, trimmed)
		}
	}
	return flush()
}

func workflowJob(text, name string) string {
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if line == "  "+name+":" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return ""
	}
	var out []string
	for _, line := range lines[start:] {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") &&
			strings.HasSuffix(trimmed, ":") && !strings.HasPrefix(trimmed, "-") {
			break
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func shellBlockAfterLine(text, needle string) string {
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == needle {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return ""
	}
	depth := 1
	var out []string
	for _, line := range lines[start:] {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "if ") && strings.HasSuffix(trimmed, "then") {
			depth++
		}
		if trimmed == "fi" {
			depth--
			if depth == 0 {
				return strings.Join(out, "\n")
			}
		}
		out = append(out, line)
	}
	return ""
}

func TestArchiveWithHelper(t *testing.T) {
	pub, priv := testKeyPair(t)
	const tag = "v1.2.4"
	const archiveName = "tara-broker-linux-amd64.tar.gz"
	daemon := []byte("#!/bin/sh\necho new daemon\n")
	archive := makeArchive(t, map[string]string{
		"tara-broker-linux-amd64/tara-brokerd":  string(daemon),
		"tara-broker-linux-amd64/tara-cardsign": "helper binary",
		"tara-broker-linux-amd64/NOTICE":        "MIT License\n",
		"tara-broker-linux-amd64/README.md":     "readme",
	})
	goodSums := []byte(sumsLine(archiveName, archive))

	newChecker := func(srvURL string) *Checker {
		return &Checker{
			Download:  srvURL + "/download",
			Client:    &http.Client{},
			PublicKey: pub,
			GOOS:      "linux",
			GOARCH:    "amd64",
		}
	}

	t.Run("extracts only the daemon from a helper archive", func(t *testing.T) {
		files := map[string][]byte{
			"/download/" + tag + "/SHA256SUMS":     goodSums,
			"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, goodSums),
			"/download/" + tag + "/" + archiveName: archive,
		}
		srv := serveFiles(t, files)
		c := newChecker(srv.URL)
		c.Client = srv.Client()
		got, err := c.Fetch(context.Background(), tag)
		if err != nil {
			t.Fatalf("Fetch returned an error: %v", err)
		}
		if !bytes.Equal(got, daemon) {
			t.Errorf("Fetch returned %d bytes, want the %d bytes of tara-brokerd only", len(got), len(daemon))
		}
	})

	t.Run("bad signature still rejects a helper archive", func(t *testing.T) {
		var archiveHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/download/" + tag + "/SHA256SUMS":
				_, _ = w.Write(goodSums)
			case "/download/" + tag + "/SHA256SUMS.sig":
				_, _ = w.Write(make([]byte, ed25519.SignatureSize))
			case "/download/" + tag + "/" + archiveName:
				archiveHits.Add(1)
				_, _ = w.Write(archive)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		got, err := newChecker(srv.URL).Fetch(context.Background(), tag)
		if err == nil {
			t.Fatalf("Fetch accepted a bad signature, returned %d bytes", len(got))
		}
		if want := "the release signature does not verify"; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
		if archiveHits.Load() != 0 {
			t.Errorf("Fetch downloaded the archive %d time(s) with a bad signature", archiveHits.Load())
		}
	})

	t.Run("wrong checksum still rejects a helper archive", func(t *testing.T) {
		const wrongHex = "0000000000000000000000000000000000000000000000000000000000000000"
		sums := []byte(wrongHex + "  " + archiveName + "\n")
		files := map[string][]byte{
			"/download/" + tag + "/SHA256SUMS":     sums,
			"/download/" + tag + "/SHA256SUMS.sig": ed25519.Sign(priv, sums),
			"/download/" + tag + "/" + archiveName: archive,
		}
		srv := serveFiles(t, files)
		c := newChecker(srv.URL)
		c.Client = srv.Client()
		got, err := c.Fetch(context.Background(), tag)
		if err == nil {
			t.Fatalf("Fetch accepted an archive with the wrong checksum, returned %d bytes", len(got))
		}
		if want := "the release archive does not match its SHA-256 in SHA256SUMS"; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	})
}

func TestHelperPackagedForLinux(t *testing.T) {
	build := readRepoFile(t, ".github/workflows/build.yml")
	release := readRepoFile(t, ".github/workflows/release.yml")
	readme := readRepoFile(t, "README.md")

	t.Run("workflow matrix", func(t *testing.T) {
		if !hasMatrixItem(build, "goarch: amd64", "runs-on: ubuntu-latest") {
			t.Error("build.yml has no amd64 helper build on ubuntu-latest")
		}
		if !hasMatrixItem(build, "goarch: arm64", "runs-on: ubuntu-24.04-arm") {
			t.Error("build.yml has no arm64 helper build on ubuntu-24.04-arm")
		}
		if !hasMatrixItem(release, "os: linux", "arch: amd64", "runs-on: ubuntu-latest") {
			t.Error("release.yml has no Linux amd64 build on ubuntu-latest")
		}
		if !hasMatrixItem(release, "os: linux", "arch: arm64", "runs-on: ubuntu-24.04-arm") {
			t.Error("release.yml has no Linux arm64 build on ubuntu-24.04-arm")
		}
		if !hasMatrixItem(release, "os: darwin", "arch: amd64", "runs-on: macos-26") {
			t.Error("release.yml has no macOS amd64 build on macos-26")
		}
		if !hasMatrixItem(release, "os: darwin", "arch: arm64", "runs-on: macos-26") {
			t.Error("release.yml has no macOS arm64 build on macos-26")
		}
		for name, workflow := range map[string]string{"build.yml": build, "release.yml": release} {
			job := workflowJob(workflow, "build")
			if job == "" {
				t.Fatalf("%s has no build job", name)
			}
			if !hasExactLine(job, "    runs-on: ${{ matrix.runs-on }}") {
				t.Errorf("%s build job does not select its runner with ${{ matrix.runs-on }}", name)
			}
			if hasExactLine(job, "    runs-on: ubuntu-latest") {
				t.Errorf("%s build job hardcodes the job runner to ubuntu-latest", name)
			}
		}
		requireSubstrings(t, "build.yml", build, "libpcsclite-dev")
		requireSubstrings(t, "release.yml", release, "libpcsclite-dev")
	})

	t.Run("linux helper is cgo and the daemon stays cgo-free", func(t *testing.T) {
		for name, workflow := range map[string]string{"build.yml": build, "release.yml": release} {
			if !hasLineWith(workflow, "CGO_ENABLED=1", "go build", "./cmd/tara-cardsign") {
				t.Errorf("%s does not build cmd/tara-cardsign with CGO_ENABLED=1", name)
			}
			if !hasLineWith(workflow, "CGO_ENABLED=0", "go build", "./cmd/tara-brokerd") {
				t.Errorf("%s does not build cmd/tara-brokerd with CGO_ENABLED=0", name)
			}
		}
		if !hasLineWith(build, "go build", "dist/tara-cardsign", "./cmd/tara-cardsign") {
			t.Error("build.yml does not package the helper in the Linux artifact")
		}
		if !hasLineWith(build, "cp", "cmd/tara-cardsign/NOTICE") {
			t.Error("build.yml does not include cmd/tara-cardsign/NOTICE in the Linux artifact")
		}
	})

	t.Run("release contents", func(t *testing.T) {
		linux := shellBlockAfterLine(release, `if [ "$OS" = linux ]; then`)
		if linux == "" {
			t.Fatal("release.yml has no Linux-only packaging block")
		}
		requireSubstrings(t, "release.yml Linux block", linux,
			`./cmd/tara-cardsign`,
			`"build/${dir}/tara-cardsign"`,
		)
		if !hasLineWith(linux, "cp", "cmd/tara-cardsign/NOTICE", `"build/${dir}/"`) {
			t.Error("release.yml does not copy NOTICE into the Linux archive staging directory")
		}
		if got := strings.Count(release, "cmd/tara-cardsign/NOTICE"); got != 1 {
			t.Errorf("release.yml copies NOTICE %d time(s), want once inside the Linux block", got)
		}
		if got := strings.Count(release, "./cmd/tara-cardsign"); got != 1 {
			t.Errorf("release.yml builds cmd/tara-cardsign %d time(s), want once inside the Linux block", got)
		}
		nonLinux := strings.Replace(release, linux, "", 1)
		if strings.Contains(nonLinux, "NOTICE") {
			t.Error("release.yml mentions NOTICE outside the Linux-only block")
		}
		if strings.Contains(nonLinux, "build/${dir}/tara-cardsign") {
			t.Error("release.yml packages tara-cardsign outside the Linux-only block")
		}
	})

	t.Run("darwin app", func(t *testing.T) {
		appScript := readRepoFile(t, "macos/scripts/ci-app.sh")
		requireSubstrings(t, "macos/scripts/ci-app.sh", appScript,
			"sw_vers",
			"swift --version",
			"swift build",
			"swift test",
			"scripts/make-app.sh",
			"codesign --verify --strict",
		)
		if !hasLineWith(appScript, "make-app.sh", "\"$version\"", "\"$swift_arch\"") {
			t.Error("macos/scripts/ci-app.sh does not build Tara.app for the requested version and architecture")
		}
		requireSubstrings(t, "release.yml", release,
			"sh macos/scripts/ci-app.sh \"$TAG\" \"$ARCH\"",
			"cp -Rp macos/.build/app/Tara.app",
			"COPYFILE_DISABLE=1",
			"-name '._*'",
			`found="$(find "$tmp" -name '._*')"`,
			`[ -n "$found" ]`,
			"codesign --verify --strict",
			"plutil -extract CFBundleShortVersionString",
		)
		if !hasLineWith(release, "cp", "Tara.app", `"build/${dir}/Tara.app"`) {
			t.Error("release.yml does not put Tara.app next to tara-brokerd in the darwin archive")
		}
		if !hasLineWith(release, "COPYFILE_DISABLE=1", "tar", "dist/${dir}.tar.gz") {
			t.Error("release.yml does not pack the darwin archive with COPYFILE_DISABLE=1")
		}
		if !hasLineWith(release, "test -x", "$app/Contents/MacOS/Tara") {
			t.Error("release.yml does not check that the app's executable is executable after unpacking")
		}
		if !hasLineWith(release, "test -x", "$tmp/${dir}/tara-brokerd") {
			t.Error("release.yml does not check that tara-brokerd is executable after unpacking")
		}
	})

	t.Run("documentation", func(t *testing.T) {
		requireSubstrings(t, "README.md", readme,
			"pcsclite",
			"ccid",
			"pcscd.socket",
			"pcscd",
			"tara-brokerd card set-pin",
			"tara-brokerd card unlock",
			"tara-brokerd card status",
			"-card-services",
			"TARA_BROKERD_CARD_SERVICES",
			"tara-cardsign",
			"physical custody",
			"protocol version 2",
			"separately",
			"replaces only the daemon",
			"successful verified owner login by any supported method",
			"no prior ID-card login is needed",
			"shared `card.lock`",
			"pin_tries_low",
			"before the lock file is created",
			"`tara-brokerd card unlock` removes only the marker",
			"successful owner login",
			"clears the service suspension",
		)
		for _, wrong := range []string{
			"previously logged in with the card",
			"suspends automatic card login for every service until you recover explicitly",
		} {
			if strings.Contains(readme, wrong) {
				t.Errorf("README.md still contains the incorrect statement %q", wrong)
			}
		}
	})
}
