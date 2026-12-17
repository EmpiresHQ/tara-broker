# HF11. A Chrome TLS and HTTP/2 fingerprint for portal traffic

**Executor: CODER.** One task, one commit, under the plan README rules. No live traffic in tests. Owner decision 2026-12-17.

Source: eesti.ee sits behind Cloudflare (`server: cloudflare`, `cf-ray`, `__cf_bm`). The daemon sends a Chrome User-Agent over Go's own TLS and HTTP/2 stack, so its fingerprints say "Go". That mismatch is a bot signal; a first-hop 403 HTML was seen once during an eesti login.

The owner chose an existing library over our own code. `github.com/imroc/req/v3` (v3.61.0) was checked by the senior: `req.C().ImpersonateChrome().GetTransport()` is a plain `http.RoundTripper`; inside our own `http.Client` it gave JA4 `t13d1516h2_8daaf6152771_02713d6af862` (Chrome's; Go's was `t13d1312h2_f57a46bbacb6_…`), a different HTTP/2 fingerprint, and eesti.ee answered the first login hop with the normal 302 over HTTP/2. The plan commit already adds the module to `go.mod`/`go.sum` and the module cache. Do not run `go get`; work with `GOPROXY=off`.

## HF11-T1. The daemon's portal transport impersonates Chrome

**Files:** `daemon/daemon.go`, `daemon/*_test.go`; `go.mod`/`go.sum` only as `go mod tidy` leaves them; `scripts/check-imports.sh` only if the new import needs an entry.

**Do:**
1. Where the daemon builds `tara.Options`, set `Transport` to `req.C().ImpersonateChrome().GetTransport()` when no transport was given (tests keep theirs). Nothing else in the request path changes: our `http.Client`, cookie jar, redirect policy, timeouts and `DefaultUserAgent` stay ours; only the transport is swapped.
2. Proxy settings from the environment must still apply (check what `req` does by default; set `SetProxy(http.ProxyFromEnvironment)` if needed).
3. The update checker (`update/`) and the dashboard are not touched.
4. One comment line at the call site: why (Cloudflare in front of eesti.ee).

**Tests** (local only):
- `TestDaemonUsesChromeTransport`: the daemon's core gets a non-nil transport of the `req` type when none is given, and the given one when a test passes it.
- `TestChromeTransportTalksToLocalTLS`: an `httptest.NewUnstartedServer` with `EnableHTTP2` and `StartTLS`; the transport (with the test server's root added through `req`'s root-CA option) gets a 200 over HTTP/2, and a server with a cert outside the pool fails the handshake (verification stays on).

**Accept:** `GOPROXY=off go test -race -count=1 ./daemon/...` and `GOPROXY=off go test -race -count=1 ./...`; `go build ./cmd/tara-brokerd` for darwin/arm64 and linux/amd64 (`GOOS`/`GOARCH`) still succeeds.
