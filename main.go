// Command tara-broker keeps Estonian government portals logged in through TARA
// and Smart-ID, and exposes those sessions to agents (CLI and MCP).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/EmpiresHQ/tara-broker/internal/mcp"
	"github.com/EmpiresHQ/tara-broker/internal/tara"
)

const usage = `tara-broker — TARA + Smart-ID session broker

usage:
  tara-broker services                      list portals and stored sessions
  tara-broker login <service> [flags]       start a login, print link + code, wait
  tara-broker wait <service> [flags]        finish a login started earlier
  tara-broker status [service]              check whether stored sessions still work
  tara-broker get <service> <url>           authenticated read-only GET
  tara-broker keepalive <service> [flags]   ping the session every interval
  tara-broker mcp                           run the MCP server on stdio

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
	case "keepalive":
		err = cmdKeepalive(ctx, os.Args[2:])
	case "mcp":
		err = mcp.Serve(ctx)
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
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	_, p, err := tara.BeginWith(ctx, service, tara.Options{
		Mode: tara.Mode(*mode), Phone: *phone, IDCode: *idCode,
	})
	if err != nil {
		return err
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
		fmt.Println("\n(render the link above as a QR code, then scan it with Smart-ID)")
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
	body, finalURL, err := s.Get(ctx, args[1])
	if err != nil {
		return err
	}
	fmt.Printf("# %s\n", finalURL)
	if strings.Contains(finalURL, "tara.ria.ee") || strings.Contains(finalURL, "login") {
		fmt.Fprintln(os.Stderr, "warning: ended on a login page — the session is probably expired")
	}
	os.Stdout.Write(body)
	return nil
}

func cmdKeepalive(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tara-broker keepalive <service> [--every 20m] [--once]")
	}
	service := args[0]
	fs := flag.NewFlagSet("keepalive", flag.ContinueOnError)
	every := fs.Duration("every", 20*time.Minute, "ping interval")
	once := fs.Bool("once", false, "ping once and exit")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	for {
		s, err := tara.LoadSession(service)
		if err != nil {
			return fmt.Errorf("no stored session for %q: %w", service, err)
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
