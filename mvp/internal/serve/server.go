// Package serve exposes a live, self-refreshing Smart-ID QR page.
//
// TARA re-signs the Smart-ID device link on every poll (elapsedSeconds moves
// each second), so a static QR image goes stale within a couple of seconds —
// "SmartIdError.ERROR_CODE_DEVICE_LINK_OUTDATED". The page therefore refreshes
// its image once a second from the broker's live session, exactly like TARA's
// own login page does.
package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/mvp/internal/tara"
)

// Live keeps one QR login warm and reports its state.
type Live struct {
	mu      sync.Mutex
	service string
	flow    *tara.Flow
	pending *tara.Pending
	png     []byte
	status  string
	authURL string
	session *tara.Session
	errMsg  string
	log     func(string, ...any)
}

// NewLive starts a fresh QR login for the given service.
func NewLive(service string, logf func(string, ...any)) *Live {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Live{service: service, status: "starting", log: logf}
}

// Run keeps the Smart-ID session alive and finishes the login when the user
// confirms on the phone. It restarts the flow if TARA drops the session.
func (l *Live) Run(ctx context.Context) {
	for ctx.Err() == nil {
		f, p, err := tara.Begin(ctx, l.service, tara.ModeQR)
		if err != nil {
			l.setErr(err)
			l.log("begin failed: %v", err)
			sleep(ctx, 3*time.Second)
			continue
		}
		l.mu.Lock()
		l.flow, l.pending, l.status, l.errMsg = f, p, "waiting", ""
		l.authURL = p.DeviceLink
		l.png, _ = tara.QRPNG(p.DeviceLink, 512)
		l.mu.Unlock()
		_ = tara.SavePending(p)

		done := false
		for ctx.Err() == nil && !done {
			time.Sleep(900 * time.Millisecond)
			status, link, err := f.PollOnce(ctx)
			if err != nil {
				l.log("poll error: %v — restarting", err)
				break // outer loop starts a new login
			}
			l.mu.Lock()
			if status != "" {
				l.status = status
			}
			if link != "" && link != l.authURL {
				l.authURL = link
				if png, qerr := tara.QRPNG(link, 512); qerr == nil {
					l.png = png
				}
			}
			l.mu.Unlock()
			if status == "COMPLETED" {
				sess, err := f.Accept(ctx)
				if err != nil {
					l.setErr(err)
					l.log("accept failed: %v", err)
					break
				}
				if err := tara.SaveSession(sess); err != nil {
					l.setErr(err)
					break
				}
				_ = tara.ClearPending(p.Service)
				l.mu.Lock()
				l.session = sess
				l.status = "authenticated"
				l.mu.Unlock()
				l.log("authenticated: %s (%d cookies)", sess.Service, len(sess.Cookies))
				return // nothing left to do
			}
			// TARA's own page rotates the link every second; the elapsedSeconds
			// parameter is what Smart-ID validates, so keep the image fresh.
			if link == "" {
				link = l.authURL
			}
			if link != "" {
				if png, qerr := tara.QRPNG(link, 512); qerr == nil {
					l.mu.Lock()
					l.png = png
					l.mu.Unlock()
				}
			}
			done = false
		}
		sleep(ctx, time.Second)
	}
}

func (l *Live) setErr(err error) {
	l.mu.Lock()
	l.errMsg = err.Error()
	l.mu.Unlock()
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Handler serves the QR page, the PNG and a status endpoint.
func (l *Live) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	})
	mux.HandleFunc("/qr.png", func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		png := l.png
		l.mu.Unlock()
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(png)
	})
	mux.HandleFunc("/status.json", func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		state := map[string]any{
			"service": l.service,
			"status":  l.status,
			"error":   l.errMsg,
		}
		if l.session != nil {
			state["cookies"] = len(l.session.Cookies)
			state["final_url"] = l.session.FinalURL
		}
		l.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(state)
	})
	return mux
}

const page = `<!doctype html>
<html lang="ru">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Smart-ID · tara-broker</title>
<style>
:root{color-scheme:light dark}
body{font:16px/1.4 system-ui,sans-serif;margin:0;display:flex;flex-direction:column;
align-items:center;justify-content:center;min-height:100vh;gap:14px}
img{width:min(78vw,460px);height:auto;image-rendering:pixelated;border-radius:14px}
#s{font-weight:600}
#e{color:#c33;max-width:80vw;text-align:center}
</style>
</head>
<body>
<h1>Smart-ID</h1>
<div id="s">загрузка…</div>
<img id="q" alt="QR">
<div id="e"></div>
<script>
const img=document.getElementById('q'),st=document.getElementById('s'),er=document.getElementById('e');
let last='';
function tick(){
  img.src='/qr.png?t='+Date.now();
  fetch('/status.json',{cache:'no-store'}).then(r=>r.json()).then(d=>{
    last=d.status;
    st.textContent={starting:'готовлю сессию…',waiting:'ожидаю подтверждения — сканируй QR',
      PENDING:'ожидаю подтверждения — сканируй QR',COMPLETED:'подтверждено, завершаю…',
      authenticated:'готово: сессия сохранена'}[d.status]||d.status;
    er.textContent=d.error||'';
    if(d.status==='authenticated'){img.style.display='none'}
  }).catch(()=>{});
}
tick();setInterval(tick,1000);
</script>
</body>
</html>`
