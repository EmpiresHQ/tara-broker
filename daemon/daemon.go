package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/EmpiresHQ/tara-broker/catalog"
	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/internal/liveqr"
	"github.com/EmpiresHQ/tara-broker/router"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/imroc/req/v3"
)

// chromeClient builds the req client whose transport the daemon uses for portal
// traffic: Chrome's TLS and HTTP/2 fingerprint, with environment proxies kept.
func chromeClient() *req.Client {
	c := req.C().ImpersonateChrome()
	c.SetProxy(http.ProxyFromEnvironment)
	c.DisableAutoDecode()
	return c
}

// handlerGate counts the HTTP handlers that are running and stops admitting new
// ones when the daemon shuts down. A handler that entered after the daemon had
// stopped waiting for the running ones would meet a closed store, so admission
// is closed under the same mutex that counts the handlers, before the wait
// begins.
type handlerGate struct {
	mu   sync.Mutex
	wg   sync.WaitGroup
	shut bool // no handler may enter after this is set
}

// wrap puts next behind the gate.
func (g *handlerGate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.enter() {
			// The daemon is stopping: the handler behind this one would meet a
			// store that is already closed.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer g.wg.Done()
		next.ServeHTTP(w, r)
	})
}

// enter counts one handler and reports whether it may run. The mutex is what
// keeps a late handler from slipping in between the close of admission and the
// start of the wait.
func (g *handlerGate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shut {
		return false
	}
	g.wg.Add(1)
	return true
}

// close stops admitting handlers and waits until every one that entered is
// gone.
func (g *handlerGate) close() {
	g.mu.Lock()
	g.shut = true
	g.mu.Unlock()
	g.wg.Wait()
}

// deps are the parts of the daemon a test replaces: the service providers, the
// compiler of their policies, a hook into the core's options (the fake clock,
// the transport, the TARA addresses), and the clock the daemon itself reads.
// They are a struct and not package-level variables, so two tests can run one
// daemon each.
type deps struct {
	// services is the one provider list: production takes it from the
	// generated catalog, so a portal registers itself and nothing here names it.
	services func() []service.Provider
	// policies compiles a provider list into the map the core runs on;
	// production: service.Compile. A test that leaves it nil keeps the explicit
	// test-only bare-fixture case of contracts section 6.
	policies func([]service.Provider) (map[string]tara.Policy, error)
	core     func(o *tara.Options) // production: nothing to change
	clock    tara.Clock
	// mcpDefault and dashDefault are the addresses a first start tries when
	// the caller gave none. Empty means the built-in defaults; tests set them
	// to free ports so they never collide with the test machine.
	mcpDefault  string
	dashDefault string
	// updates is the update loop's feed and platform hooks; a nil checker
	// leaves the loop off. onUpdate hands the updater to a test.
	// unlockPassword is test-only setup: a nonempty value unlocks the broker
	// right after the store opens. Production leaves it empty.
	unlockPassword string
	// keyIterations is a test-only override of the key wrapper's PBKDF2 floor.
	// Zero uses the production count.
	keyIterations int
	updates       updateDeps
	onUpdate      func(*updater)
	logger        *slog.Logger
	executable    func() (string, error)
}

// productionDeps is what the real daemon is built of: the generated catalog is
// the one provider list, and its declarations are compiled into the policies
// the core runs on.
func productionDeps() deps {
	return deps{
		services: catalog.Providers,
		policies: service.Compile,
		core: func(o *tara.Options) {
			o.Logger = slog.Default()
		},
		clock:      tara.RealClock{},
		updates:    productionUpdateDeps(),
		executable: os.Executable,
	}
}

// Run blocks until ctx ends. ready is called once, after both listeners are
// open, with the URLs they answer on.
func Run(ctx context.Context, cfg Config, ready func(Info)) error {
	return run(ctx, cfg, ready, productionDeps())
}

// run is Run with the daemon's dependencies injected.
//
// Start-up runs in a fixed order and leaves nothing behind when it fails: every
// resource opened on the way up is appended to cleanup, and the deferred loop
// closes them in reverse if the function returns before the daemon serves.
// Once it serves, the shutdown path owns them and the list is emptied.
func run(ctx context.Context, cfg Config, ready func(Info), d deps) error {
	if ctx == nil {
		return errors.New("daemon: context is nil")
	}
	if ready == nil {
		return errors.New("daemon: ready is nil")
	}
	if d.services == nil {
		return errors.New("daemon: no service providers")
	}
	if d.clock == nil {
		return errors.New("daemon: no clock")
	}
	hook := d.core
	if hook == nil {
		hook = func(*tara.Options) {}
	}
	logger := d.logger
	if logger == nil {
		logger = slog.Default()
	}

	mcpGiven, dashGiven := cfg.MCPAddr != "", cfg.DashboardAddr != ""
	cfg, err := cfg.withDefaults()
	if err != nil {
		return err
	}

	mcpDefault, dashDefault := defaultMCPAddr, defaultDashboardAddr
	if d.mcpDefault != "" {
		mcpDefault = d.mcpDefault
	}
	if d.dashDefault != "" {
		dashDefault = d.dashDefault
	}

	var cleanup []func()
	defer func() {
		for i := len(cleanup) - 1; i >= 0; i-- {
			cleanup[i]()
		}
	}()

	st, err := store.Open(cfg.StateDir)
	if err != nil {
		// A second daemon on the same state directory is store.ErrLocked, and
		// that is what the caller gets: it is not a start-up defect.
		return err
	}
	cleanup = append(cleanup, func() { _ = st.Close() })

	// The saved addresses are read only once this run holds the store lock, so
	// a starter that paused before opening the store cannot overwrite what a
	// later run saved.
	saved, savedOK, err := readAddresses(cfg.StateDir)
	if err != nil {
		if !mcpGiven || !dashGiven {
			return err
		}
		// Both addresses are on the command line, so the file is not needed
		// for this start; a successful start writes a fresh one.
		saved, savedOK = Addresses{}, false
	}
	mcpAddr, mcpMayMove := chooseAddr(mcpGiven, cfg.MCPAddr, saved.MCPAddr, mcpDefault, savedOK)
	dashAddr, dashMayMove := chooseAddr(dashGiven, cfg.DashboardAddr, saved.DashboardAddr, dashDefault, savedOK)

	// Rows an earlier run left open were never finished: they are closed before
	// anything new can be written, so that the audit has no false pending rows.
	if _, err := st.AuditInterruptPending(d.clock.Now().Unix()); err != nil {
		return err
	}

	keyIterations := dashboard.DefaultPasswordIterations()
	if d.keyIterations > 0 {
		keyIterations = d.keyIterations
	}
	keys := store.NewKeyring(st, d.clock.Now, keyIterations, dashboard.CheckPassword)
	locker := NewLocker(keys)
	locker.AddUnlockStep(func() error { return st.TakeoverSessions() })
	if d.unlockPassword != "" {
		res := locker.Unlock(d.unlockPassword)
		if res.Status != store.UnlockUnlocked && res.Status != store.UnlockNoPassword {
			return fmt.Errorf("daemon: test unlock failed: %s", res.Status)
		}
	}

	mcpLn, dashLn, err := listenResolved(mcpAddr, dashAddr, mcpMayMove, dashMayMove)
	if err != nil {
		return err
	}
	cleanup = append(cleanup, func() { _ = mcpLn.Close() }, func() { _ = dashLn.Close() })

	// The addresses the listeners actually bound are saved once both are
	// open, and only when the file would change. A permitted explicit bind
	// that is not one of the two saved forms (a Tailscale address, or another
	// loopback address than 127.0.0.1 or [::1]) is not saved: the saved pair
	// stays as it is, and that bind must be given with the flags on every
	// start.
	chosen := Addresses{MCPAddr: mcpLn.Addr().String(), DashboardAddr: dashLn.Addr().String()}
	saveable := savedListenAddr(chosen.MCPAddr) && savedListenAddr(chosen.DashboardAddr)
	if saveable && (!savedOK || saved != chosen) {
		if err := saveAddresses(cfg.StateDir, chosen); err != nil {
			return err
		}
	}

	providers := d.services()
	// The compiled policies travel with the same ordered list the dashboard
	// and the router are given, and they are compiled before the core exists:
	// a declaration that does not cover the services refuses the start rather
	// than leaving a half-built daemon behind.
	var policies map[string]tara.Policy
	if d.policies != nil {
		policies, err = d.policies(providers)
		if err != nil {
			return err
		}
	}
	cardSigner, cardServices, cardCapable, err := cardSetupFor(cfg.CardServices, cfg.CardHelper, cfg.StateDir,
		st, keys, d.clock.Now, providers, policies, d.executable, logger)
	if err != nil {
		return err
	}
	defs := make([]tara.Service, len(providers))
	for i, p := range providers {
		defs[i] = p
	}
	var card tara.CardSigner
	if cardSigner != nil {
		card = cardSigner
	}
	opts := tara.Options{
		Store: st, Services: defs, Policies: policies, Clock: d.clock,
		Card: card, CardServices: cardServices, Locked: locker.Locked,
	}
	hook(&opts)
	if opts.Transport == nil {
		// eesti.ee sits behind Cloudflare, which reads Go's TLS and HTTP/2 fingerprint as a bot.
		opts.Transport = chromeClient().GetTransport()
	}
	core, err := tara.New(opts)
	if err != nil {
		return err
	}
	if err := core.Start(); err != nil {
		core.Close()
		return err
	}
	locker.AddUnlockStep(core.RestoreSessions)
	locker.AddAfterUnlock(core.Wake)
	cleanup = append(cleanup, core.Close)
	var cards *cardLoop
	if cardSigner != nil && len(cardCapable) > 0 {
		cards, err = newCardLoop(cardLoopOptions{
			broker:    core,
			store:     st,
			clock:     d.clock,
			logger:    logger,
			services:  cardCapable,
			card:      cardSigner,
			keyLocked: locker.Locked,
		})
		if err != nil {
			return err
		}
	}

	liveHosts := cfg.ExtraHosts
	if len(liveHosts) > 0 && strings.TrimSpace(liveHosts[0]) == "" {
		// The dashboard refuses a blank extra host itself after the viewers are
		// built; do not let the base error hide that refusal.
		liveHosts = nil
	}
	liveBase, err := dashboardLiveBase(liveHosts, dashLn)
	if err != nil {
		return err
	}
	live, err := liveqr.New(d.clock, core, st, liveBase)
	if err != nil {
		return err
	}
	cleanup = append(cleanup, live.Close)

	var cardAccess router.CardLogin
	if cardSigner != nil {
		cardAccess = cardToolAccess{signer: cardSigner}
	}
	rt, err := router.New(router.Options{
		Broker:   core,
		Store:    st,
		Services: providers,
		Clock:    d.clock,
		Hosts:    allowedHosts(mcpLn, cfg.ExtraHosts),
		Locked:   locker.Locked,
		Live:     live,
		Card:     cardAccess,
		Logger:   logger,
	})
	if err != nil {
		return err
	}
	mcpURL := "http://" + mcpLn.Addr().String() + "/mcp"
	// The dashboard accepts the configured Host as given and the canonical
	// authority the viewer base uses, so an expanded IPv6 address still redeems
	// the ticket it was issued.
	dashHosts := allowedHosts(dashLn, cfg.ExtraHosts)
	if authority := strings.TrimPrefix(liveBase, "http://"); authority != liveBase && authority != "" {
		dashHosts = append(dashHosts, authority)
	}
	// The updater is built below; the dashboard and control socket read its
	// status through this closure so that they always see the latest check.
	var up *updater
	statusOf := func() UpdateStatus {
		st := UpdateStatus{Current: cfg.Version}
		if up != nil {
			st = up.Status()
		}
		return st
	}
	box, err := dashboard.New(dashboard.Options{
		Broker:   core,
		Store:    st,
		Services: providers,
		Clock:    d.clock,
		Hosts:    dashHosts,
		MCPURL:   mcpURL,
		Lock:     locker,
		Live:     live,
		Logger:   logger,
		Update: func() dashboard.UpdateStatus {
			goos := d.updates.goos
			if goos == "" {
				goos = runtime.GOOS
			}
			return statusOf().dashboardStatus(goos)
		},
	})
	if err != nil {
		return err
	}

	// The update loop checks a release two minutes after start and every day
	// after that. It is built here and started once the daemon serves; a test
	// that gives no checker leaves it off.
	if d.updates.checker != nil {
		up = newUpdater(updateSettings{
			clock:      d.clock,
			checker:    d.updates.checker,
			logger:     d.updates.logger,
			version:    cfg.Version,
			autoUpdate: cfg.AutoUpdate,
			goos:       d.updates.goos,
			executable: d.updates.executable,
			writable:   d.updates.writable,
			replace:    d.updates.replace,
			services:   providerNames(providers),
			logins:     core,
		})
		if d.onUpdate != nil {
			d.onUpdate(up)
		}
	}

	// The control socket is opened after both TCP listeners are open. A path
	// too long for a unix socket leaves the daemon running without it.
	ctrlLn, err := listenControlSocket(cfg.StateDir, logger)
	if err != nil {
		return err
	}
	if ctrlLn != nil {
		ctrlPath := ControlSocketPath(cfg.StateDir)
		cleanup = append(cleanup, func() {
			_ = ctrlLn.Close()
			_ = os.Remove(ctrlPath)
		})
	}

	// httpCtx is the context of every handler. It is not derived from ctx: a
	// cancelled context asks for a shutdown, it does not abort the operations
	// that are already running. It is cancelled below, once nothing is left but
	// handlers the grace period did not finish.
	httpCtx, cancelHTTP := context.WithCancel(context.Background())
	defer cancelHTTP()
	// controlCtx is the context of the control socket's handlers. It is
	// cancelled as soon as the shutdown begins, so that an events stream ends
	// instead of holding the shutdown open.
	controlCtx, cancelControl := context.WithCancel(context.Background())
	defer cancelControl()

	gate := &handlerGate{}
	newServer := func(handler http.Handler) *http.Server {
		return &http.Server{
			Handler:           gate.wrap(handler),
			ReadHeaderTimeout: 10 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return httpCtx },
		}
	}
	mcpMux := http.NewServeMux()
	mcpMux.Handle("/mcp", http.StripPrefix("/mcp", rt.Handler()))
	mcpSrv, dashSrv := newServer(mcpMux), newServer(box.Handler())
	var ctrlSrv *http.Server
	if ctrlLn != nil {
		ctrlSrv = &http.Server{
			Handler: gate.wrap(newControlWith(core, st, d.clock, live, logger, controlSettings{
				update:        statusOf,
				dashboardAddr: dashLn.Addr().String(),
				locked:        locker.Locked,
				unlock:        locker.Unlock,
			})),
			ReadHeaderTimeout: 10 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return controlCtx },
		}
	}

	// fatal carries the first error of a server that stopped for a reason of its
	// own. It is buffered, so the reporting goroutine never blocks after the
	// daemon has stopped reading it.
	fatal := make(chan error, 3)
	serve := func(srv *http.Server, ln net.Listener) {
		go func() {
			err := srv.Serve(ln)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				fatal <- err
			}
		}()
	}
	serve(mcpSrv, mcpLn)
	serve(dashSrv, dashLn)
	if ctrlSrv != nil {
		serve(ctrlSrv, ctrlLn)
	}

	// From here on the shutdown path below owns every resource.
	cleanup = nil

	ready(Info{
		MCPURL:       mcpURL,
		DashboardURL: "http://" + dashLn.Addr().String() + "/",
	})

	// housekeeping is the daemon's background pass: it trims the audit and
	// checks the store's health. It starts after ready, which is the order the
	// daemon is documented in, and it reports a store that is gone for good,
	// which stops the daemon with that error.
	hk := startHousekeeping(st, d.clock)
	if cards != nil {
		cards.start()
	}
	if up != nil {
		up.start()
	}

	var installed <-chan struct{}
	if up != nil {
		installed = up.installed()
	}
	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-fatal:
	case runErr = <-hk.fatal():
	case <-installed:
	}

	// The control socket's streams end now, before the servers are asked to
	// stop: a pending events stream would otherwise hold the shutdown open.
	cancelControl()
	// The card scanner stops admitting attempts and joins before the core and
	// the store shut down; an attempt it had running is cancelled by the core.
	if cards != nil {
		cards.stop()
	}

	// The core stops admitting operations first and waits for the ones that run,
	// at the same time as the servers wait for the handlers that are waiting for
	// those operations.
	coreDone := make(chan struct{})
	go func() {
		defer close(coreDone)
		core.Close()
	}()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(),
		tara.ShutdownGrace+5*time.Second)
	defer cancelShutdown()
	stopped := func(srv *http.Server) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Shutdown(shutdownCtx)
		}()
		return done
	}
	mcpStopped, dashStopped := stopped(mcpSrv), stopped(dashSrv)
	var ctrlStopped <-chan struct{}
	if ctrlSrv != nil {
		ctrlStopped = stopped(ctrlSrv)
	}
	<-coreDone
	<-mcpStopped
	<-dashStopped
	if ctrlStopped != nil {
		<-ctrlStopped
	}

	// Shutdown returns when its time is up, not only when every handler is
	// gone: the handlers' context is cancelled and the servers are closed, and
	// only when no handler is left may the store be closed.
	cancelHTTP()
	_ = mcpSrv.Close()
	_ = dashSrv.Close()
	if ctrlSrv != nil {
		_ = ctrlSrv.Close()
	}
	if ctrlLn != nil {
		_ = ctrlLn.Close()
		_ = os.Remove(ControlSocketPath(cfg.StateDir))
	}
	gate.close()
	live.Close()

	if up != nil {
		up.stop()
	}
	hk.stop()

	// The store is closed last, and its own error does not change the answer: the
	// result was decided by the signal that started the shutdown, and replacing
	// a cancelled context's nil with a close error would hide why it stopped.
	_ = st.Close()
	return runErr
}

// providerNames returns the service names of the providers, in order.
func providerNames(providers []service.Provider) []string {
	names := make([]string, len(providers))
	for i, p := range providers {
		names[i] = p.Name()
	}
	return names
}

// chooseAddr picks one listen address: the flagged one, else the saved one,
// else the default, which on a first start may move to another free port.
func chooseAddr(given bool, flagAddr, savedAddr, defaultAddr string, savedOK bool) (addr string, mayMove bool) {
	switch {
	case given:
		return flagAddr, false
	case savedOK:
		return savedAddr, false
	default:
		return defaultAddr, true
	}
}

// listenResolved opens the two listeners. An address chosen for the first
// time (mcpMayMove, dashMayMove) may move to the next free port by twos when
// its default is in use; a saved or flagged address that is in use is an
// error, as it is.
func listenResolved(mcpAddr, dashAddr string, mcpMayMove, dashMayMove bool) (net.Listener, net.Listener, error) {
	if mcpMayMove && !dashMayMove {
		// A flagged dashboard address may take the MCP default port on a first
		// start; bind the fixed address first so the movable one moves away.
		dashLn, err := listenOne(dashAddr, false)
		if err != nil {
			return nil, nil, err
		}
		mcpLn, err := listenOne(mcpAddr, true)
		if err != nil {
			_ = dashLn.Close()
			return nil, nil, err
		}
		return mcpLn, dashLn, nil
	}
	mcpLn, err := listenOne(mcpAddr, mcpMayMove)
	if err != nil {
		return nil, nil, err
	}
	dashLn, err := listenOne(dashAddr, dashMayMove)
	if err != nil {
		_ = mcpLn.Close()
		return nil, nil, err
	}
	return mcpLn, dashLn, nil
}

// listenOne opens one listener. When mayMove is true, a port already in use
// moves to default+2, default+4, and so on on the same host, up to 20 tries
// after the default.
func listenOne(addr string, mayMove bool) (net.Listener, error) {
	candidates := []string{addr}
	if mayMove {
		candidates = firstStartCandidates(addr)
	}
	var lastErr error
	for _, candidate := range candidates {
		if err := checkListenAddr(candidate); err != nil {
			return nil, err
		}
		ln, err := net.Listen("tcp", candidate)
		if err == nil {
			return ln, nil
		}
		lastErr = err
		if !mayMove || !errors.Is(err, syscall.EADDRINUSE) {
			return nil, err
		}
	}
	return nil, lastErr
}

// firstStartCandidates returns the ports a first start may try for
// defaultAddr: the default itself, then default+2, default+4, ... up to 20
// more tries on the same host.
func firstStartCandidates(defaultAddr string) []string {
	host, portStr, err := net.SplitHostPort(defaultAddr)
	if err != nil {
		return []string{defaultAddr}
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return []string{defaultAddr}
	}
	candidates := make([]string, 0, 21)
	candidates = append(candidates, defaultAddr)
	for i := 1; i <= 20; i++ {
		next := port + 2*i
		if next > 65535 {
			break
		}
		candidates = append(candidates, net.JoinHostPort(host, strconv.Itoa(next)))
	}
	return candidates
}
