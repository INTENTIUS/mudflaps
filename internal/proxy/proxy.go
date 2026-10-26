// Package proxy is mudflaps' Fly Proxy: an HTTP front door that routes each
// request, by its Host header, to a machine of the app it names — the way
// Fly's edge routes <app>.fly.dev and custom domains — and forwards it as a
// stream (server-sent events, large uploads and protocol upgrades such as
// WebSocket pass through).
package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// Config configures the proxy.
type Config struct {
	// Addr is the address the proxy listens on; empty turns it off.
	Addr string
	// Domain makes app <name> answer on <name>.<Domain> (default
	// "localhost"). Hostnames with a certificate on an app route to it too.
	Domain string
	// IdleConnTimeout closes a client connection after this long without
	// traffic in either direction (default 60s, as Fly's proxy).
	IdleConnTimeout time.Duration
}

// DefaultDomain and DefaultIdleConnTimeout fill in a zero Config.
const (
	DefaultDomain          = "localhost"
	DefaultIdleConnTimeout = 60 * time.Second
)

// dialTimeout bounds connecting to a machine.
const dialTimeout = 5 * time.Second

// Proxy routes HTTP requests to machines.
type Proxy struct {
	cfg       Config
	store     *store.Store
	addr      backend.Addresser
	log       *slog.Logger
	transport *http.Transport

	mu sync.Mutex
	rr map[string]int // round-robin position per app
}

// New returns a proxy over the store's apps and machines, reaching machines
// where addr says they listen.
func New(cfg Config, st *store.Store, addr backend.Addresser, log *slog.Logger) *Proxy {
	if cfg.Domain == "" {
		cfg.Domain = DefaultDomain
	}
	if cfg.IdleConnTimeout <= 0 {
		cfg.IdleConnTimeout = DefaultIdleConnTimeout
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Proxy{
		cfg:   cfg,
		store: st,
		addr:  addr,
		log:   log,
		transport: &http.Transport{
			Proxy:              nil,
			DialContext:        (&net.Dialer{Timeout: dialTimeout}).DialContext,
			IdleConnTimeout:    cfg.IdleConnTimeout,
			DisableCompression: true,
		},
		rr: map[string]int{},
	}
}

// Domain is the domain apps answer under.
func (p *Proxy) Domain() string { return p.cfg.Domain }

// ---- routing ----

// target is where one request goes.
type target struct {
	app     string
	machine flaps.Machine
	port    int // the machine's internal port
}

// errorResponse is a proxy failure: an HTTP status and a body that starts with
// Fly's proxy error code when there is one.
type errorResponse struct {
	status int
	body   string
}

func (e *errorResponse) Error() string { return e.body }

func proxyError(status int, format string, args ...any) *errorResponse {
	return &errorResponse{status: status, body: fmt.Sprintf(format, args...)}
}

// appForHost resolves the Host header to an app: <app>.<domain>, or a
// hostname with a certificate on an app.
func (p *Proxy) appForHost(host string) (string, bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if name, ok := strings.CutSuffix(host, "."+p.cfg.Domain); ok && !strings.Contains(name, ".") {
		if _, err := p.store.GetApp(name); err == nil {
			return name, true
		}
	}
	return p.store.AppForHostname(host)
}

// httpPort returns the internal port of the machine's HTTP service: the first
// service with a port that has the "http" handler, preferring one published on
// port 80. ok is false when the machine has no HTTP service.
func httpPort(m flaps.Machine) (int, bool) {
	if m.Config == nil {
		return 0, false
	}
	found := 0
	for _, svc := range m.Config.Services {
		for _, port := range svc.Ports {
			if !slices.Contains(port.Handlers, "http") {
				continue
			}
			if port.Port == 80 {
				return svc.InternalPort, true
			}
			if found == 0 {
				found = svc.InternalPort
			}
		}
	}
	return found, found != 0
}

// candidates returns the app's machines that serve HTTP and that the proxy
// may route to (not cordoned), in ID order.
func (p *Proxy) candidates(app string) ([]flaps.Machine, error) {
	machines, err := p.store.ListMachines(app)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(machines, func(m flaps.Machine) bool {
		_, ok := httpPort(m)
		return !ok || m.Cordoned
	}), nil
}

// pick chooses a started machine for app, round-robin.
func (p *Proxy) pick(app string, machines []flaps.Machine) (flaps.Machine, bool) {
	var started []flaps.Machine
	for _, m := range machines {
		if m.State == flaps.StateStarted {
			started = append(started, m)
		}
	}
	if len(started) == 0 {
		return flaps.Machine{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.rr[app] % len(started)
	p.rr[app] = i + 1
	return started[i], true
}

// route finds where the request goes.
func (p *Proxy) route(r *http.Request) (target, error) {
	app, ok := p.appForHost(r.Host)
	if !ok {
		return target{}, proxyError(http.StatusNotFound, "mudflaps proxy: no app answers for host %q", r.Host)
	}
	machines, err := p.candidates(app)
	if err != nil {
		return target{}, proxyError(http.StatusNotFound, "mudflaps proxy: no app answers for host %q", r.Host)
	}
	if len(machines) == 0 {
		return target{}, proxyError(http.StatusServiceUnavailable, "PR04: no candidate machines found: app %s has no machine with an HTTP service", app)
	}
	m, ok := p.pick(app, machines)
	if !ok {
		return target{}, proxyError(http.StatusServiceUnavailable, "PR04: no candidate machines found: no machine of app %s is started", app)
	}
	port, _ := httpPort(m)
	return target{app: app, machine: m, port: port}, nil
}

// ---- forwarding ----

// ServeHTTP routes and forwards one request.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t, err := p.route(r)
	if err != nil {
		p.fail(w, err)
		return
	}
	host, err := p.addr.MachineAddr(r.Context(), t.app, t.machine.ID)
	if err != nil {
		p.fail(w, proxyError(http.StatusBadGateway, "PM05: machine connection failed: %v", err))
		return
	}
	p.forward(w, r, t, host)
}

// forward streams the request to host:port and the answer back.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, t target, host string) {
	dest := &url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(t.port))}
	rp := &httputil.ReverseProxy{
		Transport:     p.transport,
		FlushInterval: -1, // flush every write: server-sent events stream through
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(dest)
			pr.Out.Host = pr.In.Host // the app sees the host the client asked for
			setForwardedHeaders(pr, t.machine.Region)
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Add("Via", "1.1 fly.io")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, syscall.ECONNREFUSED) {
				p.fail(w, proxyError(http.StatusBadGateway, "PC01: machine %s refused connection on port %d", t.machine.ID, t.port))
				return
			}
			if r.Context().Err() != nil {
				return // the client went away
			}
			p.fail(w, proxyError(http.StatusBadGateway, "PU02: failed to complete HTTP request to machine %s: %v", t.machine.ID, err))
		},
	}
	rp.ServeHTTP(w, r)
}

// setForwardedHeaders adds the request headers Fly's proxy sets.
func setForwardedHeaders(pr *httputil.ProxyRequest, region string) {
	in, out := pr.In, pr.Out
	clientIP := in.RemoteAddr
	if h, _, err := net.SplitHostPort(clientIP); err == nil {
		clientIP = h
	}
	edgePort := ""
	edgeIP := ""
	if la, ok := in.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if h, port, err := net.SplitHostPort(la.String()); err == nil {
			edgeIP, edgePort = h, port
		}
	}
	xff := []string{}
	if prior := in.Header.Values("X-Forwarded-For"); len(prior) > 0 {
		xff = append(xff, strings.Join(prior, ", "))
	}
	xff = append(xff, clientIP)
	if edgeIP != "" {
		xff = append(xff, edgeIP)
	}
	out.Header.Set("X-Forwarded-For", strings.Join(xff, ", "))
	out.Header.Set("Fly-Client-IP", clientIP)
	out.Header.Set("X-Forwarded-Proto", "http")
	out.Header.Set("X-Forwarded-SSL", "off")
	out.Header.Set("Fly-Forwarded-Port", edgePort)
	if in.Header.Get("X-Forwarded-Port") == "" {
		out.Header.Set("X-Forwarded-Port", edgePort)
	} else {
		out.Header.Set("X-Forwarded-Port", in.Header.Get("X-Forwarded-Port"))
	}
	if region != "" {
		out.Header.Set("Fly-Region", region)
	}
	out.Header.Add("Via", "1.1 fly.io")
}

// fail writes a proxy error as plain text.
func (p *Proxy) fail(w http.ResponseWriter, err error) {
	var pe *errorResponse
	if !errors.As(err, &pe) {
		pe = proxyError(http.StatusBadGateway, "%v", err)
	}
	p.log.Debug("proxy error", "status", pe.status, "err", pe.body)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(pe.status)
	_, _ = fmt.Fprintln(w, pe.body)
}

// ---- serving ----

// Serve answers on ln until ctx ends, then shuts down: idle connections close
// at once, and connections still busy (or upgraded) are cut.
func (p *Proxy) Serve(ctx context.Context, ln net.Listener) error {
	il := &idleListener{Listener: ln, timeout: p.cfg.IdleConnTimeout, conns: map[*idleConn]struct{}{}}
	srv := &http.Server{
		Handler:           p,
		IdleTimeout:       p.cfg.IdleConnTimeout,
		ReadHeaderTimeout: p.cfg.IdleConnTimeout,
		ErrorLog:          slog.NewLogLogger(p.log.Handler(), slog.LevelDebug),
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(il) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	il.closeAll()
	return nil
}
