// Command tara-broker keeps Estonian government portals logged in through TARA
// and Smart-ID, and exposes those sessions to agents (CLI and MCP).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/EmpiresHQ/tara-broker/mvp/internal/health"
	"github.com/EmpiresHQ/tara-broker/mvp/internal/mcp"
	"github.com/EmpiresHQ/tara-broker/mvp/internal/serve"
	"github.com/EmpiresHQ/tara-broker/mvp/internal/tara"
)

const usage = `tara-broker — TARA + Smart-ID session broker

usage:
  tara-broker services                      list portals and stored sessions
  tara-broker login <service> [flags]       start a login, print link + code, wait
  tara-broker wait <service> [flags]        finish a login started earlier
  tara-broker status [service]              check whether stored sessions still work
  tara-broker get <service> <url>           authenticated read-only GET
  tara-broker refresh [service]             slide the session (/sso/refresh), print the new expiry
  tara-broker keepalive <service> [flags]   refresh + ping the session every interval
  tara-broker mcp                           run the MCP server on stdio
  tara-broker serve [flags]                 self-refreshing QR page (TARA re-signs the link every second)

login flags:
  --mode link|qr     link (default, for phones) or qr (render a QR code)
  --wait 180s        how long to wait for confirmation

Environment:
  TARA_BROKER_HOME   state directory (default ~/.local/state/tara-broker, 0700)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "services":
		err = cmdServices()
	case "login":
		err = cmdLogin(ctx, os.Args[2:])
	case "wait":
		err = cmdWait(ctx, os.Args[2:])
	case "status":
		err = cmdStatus(ctx, os.Args[2:])
	case "get":
		err = cmdGet(ctx, os.Args[2:])
	case "refresh":
		err = cmdRefresh(ctx, os.Args[2:])
	case "keepalive":
		err = cmdKeepalive(ctx, os.Args[2:])
	case "mcp":
		err = mcp.Serve(ctx)
	case "serve":
		err = cmdServe(ctx, os.Args[2:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdServices() error {
	sessions, err := tara.ListSessions()
	if err != nil {
		return err
	}
	byName := map[string]*tara.Session{}
	for _, s := range sessions {
		byName[s.Service] = s
	}
	for _, name := range tara.Names() {
		svc, _ := tara.Lookup(name)
		state := "no session"
		if s, ok := byName[name]; ok {
			state = fmt.Sprintf("session stored %s (alive=%t, checked %s)",
				s.SavedAt.Format("2006-01-02 15:04"), s.Alive, stampOrNever(s.LastCheck))
		}
		fmt.Printf("%-7s %-32s %s\n", name, svc.Title, state)
	}
	return nil
}

func cmdLogin(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tara-broker login <service> [--mode link|qr] [--wait 180s]")
	}
	service := args[0]
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	mode := fs.String("mode", "link", "link (phone browser), qr (scannable), mid (Mobile-ID)")
	wait := fs.Duration("wait", 180*time.Second, "how long to wait for the confirmation")
	phone := fs.String("phone", "", "Mobile-ID: phone number, e.g. +3725555555")
	idCode := fs.String("id-code", "", "Mobile-ID: Estonian personal code (isikukood)")
	png := fs.String("png", "", "write the Smart-ID device link as a QR code PNG to this path")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	_, p, err := tara.BeginWith(ctx, service, tara.Options{
		Mode: tara.Mode(*mode), Phone: *phone, IDCode: *idCode,
	})
	if err != nil {
		return err
	}
	if *png != "" && p.DeviceLink != "" {
		if err := tara.WriteQRPNG(p.DeviceLink, *png, 512); err != nil {
			return fmt.Errorf("writing QR PNG: %w", err)
		}
		fmt.Printf("QR code written to %s\n", *png)
	}
	if err := tara.SavePending(p); err != nil {
		return err
	}
	printPending(p)
	if *wait <= 0 {
		return nil
	}
	return finish(ctx, p, *wait)
}

func cmdWait(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tara-broker wait <service> [--timeout 180s]")
	}
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 180*time.Second, "how long to wait")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	p, err := tara.LoadPending(args[0])
	if err != nil {
		return fmt.Errorf("no pending login for %q: %w", args[0], err)
	}
	printPending(p)
	return finish(ctx, p, *timeout)
}

func finish(ctx context.Context, p *tara.Pending, timeout time.Duration) error {
	jar := tara.NewJar()
	jar.Load(p.Cookies)
	f, err := tara.Resume(ctx, p, jar)
	if err != nil {
		return err
	}
	fmt.Println("waiting for Smart-ID confirmation…")
	if err := f.Wait(ctx, timeout); err != nil {
		return err
	}
	fmt.Println("confirmed, finishing TARA flow…")
	sess, err := f.Accept(ctx)
	if err != nil {
		return err
	}
	if err := tara.SaveSession(sess); err != nil {
		return err
	}
	_ = tara.ClearPending(p.Service)
	fmt.Printf("OK %s: session stored (%d cookies, landed on %s)\n",
		sess.Service, len(sess.Cookies), sess.FinalURL)
	return nil
}

func printPending(p *tara.Pending) {
	fmt.Printf("service: %s   mode: %s\n", p.Service, p.Mode)
	fmt.Println()
	if p.Mode == tara.ModeMID {
		fmt.Printf("phone: %s\n", p.Phone)
		if p.ControlCode != "" {
			fmt.Printf("control code: %s  (must match the number on the phone)\n", p.ControlCode)
		}
		fmt.Println("\nconfirm on the phone with your Mobile-ID PIN1 when the SIM asks")
		fmt.Println()
		return
	}
	fmt.Printf("open: %s\n", p.DeviceLink)
	if p.AuthCode != "" {
		fmt.Printf("verification code: %s\n", p.AuthCode)
	}
	if p.Mode == tara.ModeQR {
		if art, err := tara.QRText(p.DeviceLink); err == nil {
			fmt.Println(art)
		}
		fmt.Println("\n(scan the code above with Smart-ID)")
	}
	if p.Mode == tara.ModeLink {
		fmt.Println("\n(open the link in the SAME phone browser that started the login; " +
			"a server-side broker cannot use this mode — TARA matches the browser)")
	}
	fmt.Println()
}

func cmdStatus(ctx context.Context, args []string) error {
	target := ""
	if len(args) > 0 {
		target = args[0]
	}
	if target != "" {
		s, err := tara.LoadSession(target)
		if err != nil {
			return fmt.Errorf("no stored session for %q: %w", target, err)
		}
		alive, finalURL, err := s.Check(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("%s: alive=%t final=%s\n", target, alive, finalURL)
		return nil
	}
	sessions, err := tara.ListSessions()
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		fmt.Println("no stored sessions")
		return nil
	}
	for _, s := range sessions {
		alive, finalURL, checkErr := s.Check(ctx)
		line := fmt.Sprintf("%-7s alive=%-5t saved=%s", s.Service, alive,
			s.SavedAt.Format("2006-01-02 15:04"))
		if checkErr != nil {
			line += " err=" + checkErr.Error()
		} else if !alive {
			line += " → " + finalURL
		}
		fmt.Println(line)
	}
	return nil
}

func cmdGet(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: tara-broker get <service> <url>")
	}
	s, err := tara.LoadSession(args[0])
	if err != nil {
		return fmt.Errorf("no stored session for %q: %w", args[0], err)
	}
	status, body, finalURL, err := s.Probe(ctx, args[1])
	if err != nil {
		return err
	}
	fmt.Printf("# %s (HTTP %d)\n", finalURL, status)
	if strings.Contains(finalURL, "tara.ria.ee") || strings.Contains(finalURL, "login") {
		fmt.Fprintln(os.Stderr, "warning: ended on a login page — the session is probably expired")
	} else if status >= 400 {
		fmt.Fprintf(os.Stderr, "warning: HTTP %d — the session is expired or the endpoint needs auth\n", status)
	}
	os.Stdout.Write(body)
	return nil
}

func cmdRefresh(ctx context.Context, args []string) error {
	service := "health"
	if len(args) > 0 {
		service = args[0]
	}
	c, err := health.Open(service)
	if err != nil {
		return err
	}
	ti, err := c.Refresh(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%s: refreshed, expires %s (%s left, amr=%s)\n", service,
		ti.ExpiresAt.Local().Format("15:04:05"),
		time.Until(ti.ExpiresAt).Round(time.Minute), ti.AMR)
	return nil
}

func cmdKeepalive(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tara-broker keepalive <service> [--every 10m] [--once] [--no-refresh]")
	}
	service := args[0]
	fs := flag.NewFlagSet("keepalive", flag.ContinueOnError)
	every := fs.Duration("every", 10*time.Minute, "refresh + ping interval (below the 15m token TTL)")
	once := fs.Bool("once", false, "refresh, ping once and exit")
	noRefresh := fs.Bool("no-refresh", false, "only report state, do not slide the session")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	for {
		s, err := tara.LoadSession(service)
		if err != nil {
			return fmt.Errorf("no stored session for %q: %w", service, err)
		}
		if !*noRefresh {
			if c, herr := health.Open(service); herr == nil {
				if ti, rerr := c.Refresh(ctx); rerr != nil {
					fmt.Printf("%s  %s  refresh failed: %v\n", time.Now().Format("15:04:05"), service, rerr)
				} else {
					fmt.Printf("%s  %s  refreshed until %s\n", time.Now().Format("15:04:05"), service,
						ti.ExpiresAt.Local().Format("15:04:05"))
				}
			}
		}
		alive, finalURL, err := s.Check(ctx)
		switch {
		case err != nil:
			fmt.Printf("%s  %s  error: %v\n", time.Now().Format("15:04:05"), service, err)
		case alive:
			fmt.Printf("%s  %s  alive (final=%s)\n", time.Now().Format("15:04:05"), service, finalURL)
		default:
			fmt.Printf("%s  %s  EXPIRED -> %s (re-run login)\n", time.Now().Format("15:04:05"), service, finalURL)
		}
		if *once {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(*every):
		}
	}
}

func stampOrNever(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format("2006-01-02 15:04")
}

// cmdServe runs a self-refreshing QR page: TARA re-signs the Smart-ID device
// link every second, so a saved screenshot dies immediately.
func cmdServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	service := fs.String("service", "health", "portal to log in to")
	bind := fs.String("bind", "127.0.0.1", "listen address")
	port := fs.Int("port", 8099, "listen port")
	if err := fs.Parse(args); err != nil {
		return err
	}
	live := serve.NewLive(*service, func(format string, a ...any) {
		log.Printf(format, a...)
	})
	go live.Run(ctx)

	addr := fmt.Sprintf("%s:%d", *bind, *port)
	srv := &http.Server{Addr: addr, Handler: live.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	fmt.Printf("QR page: http://%s/  — open it on a screen and scan with Smart-ID\n", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
