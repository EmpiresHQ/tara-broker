package daemon

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/imroc/req/v3"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestDaemonUsesChromeTransport: when no transport is given, the daemon's core
// gets the req Chrome transport; a test that gives its own transport keeps it.
func TestDaemonUsesChromeTransport(t *testing.T) {
	p := fakeportal.New(t)

	// No transport given: the hook clears the fake portal's transport so the
	// daemon has to supply its own.
	var opts *tara.Options
	d := testDeps(p)
	base := d.core
	d.core = func(o *tara.Options) {
		base(o)
		o.Transport = nil
		opts = o
	}
	h := startRun(t, testConfig(filepath.Join(t.TempDir(), "state")), d)
	h.waitReady(t)
	if opts == nil {
		t.Fatal("the daemon did not build tara.Options")
	}
	if opts.Transport == nil {
		t.Errorf("the daemon's transport is nil, want a non-nil *req.Transport")
	} else if tr, ok := opts.Transport.(*req.Transport); !ok {
		t.Errorf("the daemon's transport is %T, want *req.Transport", opts.Transport)
	} else if tr.Proxy == nil {
		t.Errorf("the daemon's transport has no proxy function, want http.ProxyFromEnvironment")
	}
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}

	// A transport the test gives must be kept.
	given := p.Transport()
	var givenOpts *tara.Options
	d2 := testDeps(p)
	base = d2.core
	d2.core = func(o *tara.Options) {
		base(o)
		o.Transport = given
		givenOpts = o
	}
	h2 := startRun(t, testConfig(filepath.Join(t.TempDir(), "state")), d2)
	h2.waitReady(t)
	if givenOpts == nil {
		t.Fatal("the daemon did not build tara.Options")
	}
	if givenOpts.Transport != given {
		t.Errorf("the daemon's transport is %T, want the given one", givenOpts.Transport)
	}
	if _, isReq := givenOpts.Transport.(*req.Transport); isReq {
		t.Errorf("the daemon replaced the given transport with the req transport")
	}
	if err := h2.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestChromeTransportTalksToLocalTLS: the Chrome transport completes an HTTP/2
// request to a local TLS server whose root is trusted, and refuses a server
// whose certificate is not in its root pool.
func TestChromeTransportTalksToLocalTLS(t *testing.T) {
	proto := make(chan int, 1)
	// The server answers with ISO-8859-1 bytes: the transport must not rewrite
	// the response body to UTF-8.
	wantBody := []byte{'o', 'k', 0xe9}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto <- r.ProtoMajor
		w.Header().Set("Content-Type", "text/plain; charset=iso-8859-1")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wantBody)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	c := chromeClient()
	if c == nil {
		t.Fatal("chromeClient returned nil")
	}
	rootPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if len(rootPEM) == 0 {
		t.Fatal("encoding the test server's certificate produced no PEM")
	}
	c.SetRootCertFromString(string(rootPEM))
	tr := c.GetTransport()
	if tr == nil {
		t.Fatal("chromeClient's transport is nil")
	}
	client := &http.Client{Transport: tr}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET the local TLS server over the Chrome transport: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading the local TLS server's body: %v", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if !bytes.Equal(body, wantBody) {
		t.Errorf("body = % x, want % x (ISO-8859-1 bytes must be preserved)", body, wantBody)
	}
	if resp.ProtoMajor != 2 {
		t.Errorf("response protocol major = %d, want 2", resp.ProtoMajor)
	}
	select {
	case got := <-proto:
		if got != 2 {
			t.Errorf("the server saw protocol major %d, want 2", got)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the server's handler was not called")
	}

	// A transport without the server's root must fail the handshake: certificate
	// verification stays on.
	bare := chromeClient()
	if bare == nil {
		t.Fatal("chromeClient returned nil")
	}
	bareTr := bare.GetTransport()
	if bareTr == nil {
		t.Fatal("chromeClient's transport is nil")
	}
	badResp, err := (&http.Client{Transport: bareTr}).Get(srv.URL)
	if err == nil {
		badResp.Body.Close()
		t.Fatalf("GET without the server's root = status %d, want a certificate verification error", badResp.StatusCode)
	}
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Errorf("GET without the server's root failed with %T, want x509.UnknownAuthorityError", err)
	}
}
