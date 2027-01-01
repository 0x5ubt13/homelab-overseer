package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	probeTimeout   = 2 * time.Second
	maxProbeBody   = 1 << 20
	parallelProbes = 16
)

var errInvalidBody = errors.New("invalid body")

type httpStatusError int

func (e httpStatusError) Error() string { return "HTTP " + strconv.Itoa(int(e)) }

// LiveProvider runs the administrator-configured, read-only probes. Nothing from
// the incoming request ever reaches a probe.
type LiveProvider struct {
	cfg     *Config
	client  *http.Client
	lookup  func(ctx context.Context, server, name string) ([]string, error)
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
	roots   *x509.CertPool // nil: system roots (tests inject their own)
	timeout time.Duration
	now     func() time.Time
}

func newLiveProvider(cfg *Config) *LiveProvider {
	transport := &http.Transport{
		Proxy:                  nil, // never route probes through environment proxies
		DialContext:            (&net.Dialer{Timeout: probeTimeout}).DialContext,
		TLSHandshakeTimeout:    probeTimeout,
		ResponseHeaderTimeout:  probeTimeout,
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConns:           2 * parallelProbes,
		MaxIdleConnsPerHost:    parallelProbes,
		IdleConnTimeout:        30 * time.Second,
	}
	client := &http.Client{Transport: transport, Timeout: probeTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &LiveProvider{cfg: cfg, client: client, lookup: lookupVia, dial: (&net.Dialer{Timeout: probeTimeout}).DialContext,
		timeout: probeTimeout, now: func() time.Time { return time.Now().UTC() }}
}

func liveProviderFromEnv() (*LiveProvider, error) {
	path := strings.TrimSpace(os.Getenv("HOMELAB_CONFIG"))
	if path == "" {
		path = defaultConfigPath
	}
	cfg, err := loadConfig(path)
	if err != nil {
		return nil, err
	}
	return newLiveProvider(cfg), nil
}

// Always ask the configured server, never the container's resolver.
func lookupVia(ctx context.Context, server, name string) ([]string, error) {
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, server)
	}}
	return resolver.LookupHost(ctx, name)
}

type probeResult struct {
	status string
	events []Event
	done   time.Time
}

// All probes share one deadline, so a snapshot never takes longer than p.timeout
// however many services are configured; at most parallelProbes run at once.
func (p *LiveProvider) Snapshot(parent context.Context) (Snapshot, error) {
	observed := p.now()
	ctx, cancel := context.WithTimeout(parent, p.timeout)
	defer cancel()
	index := map[string]int{} // identical queries are sent once
	var queries []string
	for _, s := range p.cfg.Services {
		for _, q := range s.queries() {
			if _, ok := index[q]; !ok {
				index[q] = len(queries)
				queries = append(queries, q)
			}
		}
	}
	prom := make([]promResult, len(queries))
	checks := make([]probeResult, len(p.cfg.Services))
	sem := make(chan struct{}, parallelProbes)
	var wg sync.WaitGroup
	run := func(f func()) {
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done(): // f fails fast on the expired context
			}
			f()
		})
	}
	for i, q := range queries {
		run(func() { prom[i] = p.promQuery(ctx, q) })
	}
	for i, s := range p.cfg.Services {
		if s.Check.Type != "prometheus" {
			run(func() { checks[i] = p.probe(ctx, s) })
		}
	}
	wg.Wait()
	if err := parent.Err(); err != nil {
		return Snapshot{}, err
	}
	reachable := false
	for _, r := range prom {
		reachable = reachable || r.answered
	}

	services := make([]Service, 0, len(p.cfg.Services))
	for i, sc := range p.cfg.Services {
		s := Service{ID: sc.ID, Name: sc.Name, Host: sc.Host}
		var times []time.Time
		result := func(q string) promResult {
			r := prom[index[q]]
			times = append(times, r.done)
			return r
		}
		if sc.Check.Type == "prometheus" {
			s.Status, s.Events = promStatus(sc.ID, reachable, result(sc.Check.Query))
		} else {
			s.Status, s.Events = checks[i].status, checks[i].events
			times = append(times, checks[i].done)
		}
		if m := sc.Metrics; m != nil {
			metric := func(q string) *float64 {
				if q == "" {
					return nil
				}
				return toPercent(result(q).value)
			}
			s.Metrics = Metrics{metric(m.CPU), metric(m.RAM), metric(m.Disk)}
		}
		for _, ec := range sc.Events {
			if r := result(ec.Query); r.value != nil {
				s.Events = append(s.Events, Event{ec.ID, r.done, ec.message(*r.value)})
			}
		}
		s.UpdatedAt = latest(times...)
		if !reachable && sc.usesPrometheus() && sc.Check.Type != "prometheus" {
			s.Events = append(s.Events, Event{sc.ID + "-prometheus", s.UpdatedAt, "Prometheus is not responding; metrics unavailable."})
		}
		services = append(services, s)
	}
	return Snapshot{Source: "live", ObservedAt: observed, Services: services}, nil
}

func (s ServiceConfig) queries() []string {
	var out []string
	if s.Check.Type == "prometheus" {
		out = append(out, s.Check.Query)
	}
	if m := s.Metrics; m != nil {
		for _, q := range []string{m.CPU, m.RAM, m.Disk} {
			if q != "" {
				out = append(out, q)
			}
		}
	}
	for _, e := range s.Events {
		out = append(out, e.Query)
	}
	return out
}

// Without Prometheus we cannot observe exporter-backed services, so "unknown" beats a false "down".
func promStatus(id string, reachable bool, r promResult) (string, []Event) {
	unknown := func(suffix, msg string) (string, []Event) {
		return "unknown", []Event{{id + "-" + suffix, r.done, msg}}
	}
	switch {
	case !reachable:
		return unknown("prometheus", "Prometheus is not responding; status unknown.")
	case !r.answered:
		return unknown("query", "Prometheus query failed; status unknown.")
	case r.value == nil:
		return unknown("nodata", "Prometheus returned no single value; status unknown.")
	case *r.value == 1:
		return "healthy", nil
	case *r.value == 0:
		return "down", nil
	}
	return unknown("value", "Prometheus returned a value other than 0 or 1; status unknown.")
}

type promResult struct {
	value    *float64 // nil when the query failed, was empty, ambiguous or non-finite
	answered bool     // Prometheus API returned a well-formed success response
	done     time.Time
}

func (p *LiveProvider) promQuery(ctx context.Context, query string) (r promResult) {
	defer func() { r.done = p.now() }()
	body, err := p.get(ctx, p.cfg.Prometheus+"/api/v1/query?query="+url.QueryEscape(query), "", 0)
	if err != nil {
		return
	}
	var out struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &out) != nil || out.Status != "success" || out.Data.ResultType != "vector" {
		return
	}
	r.answered = true
	if len(out.Data.Result) != 1 || len(out.Data.Result[0].Value) != 2 {
		return
	}
	raw, ok := out.Data.Result[0].Value[1].(string)
	if !ok {
		return
	}
	if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		r.value = &v
	}
	return
}

// Runs one non-Prometheus check; event times are stamped when it finishes.
func (p *LiveProvider) probe(ctx context.Context, s ServiceConfig) probeResult {
	var status string
	var events []Event
	switch c := s.Check; c.Type {
	case "http":
		status, events = p.probeHTTP(ctx, s.ID, c)
	case "dns":
		status, events = p.probeDNS(ctx, s.ID, c)
	case "tcp":
		status, events = p.probeTCP(ctx, s.ID, c)
	case "tls":
		status, events = p.probeTLS(ctx, s.ID, c)
	default:
		status = "unknown"
	}
	done := p.now()
	for i := range events {
		events[i].Time = done
	}
	return probeResult{status, events, done}
}

func failed(id, msg string) (string, []Event) {
	return "down", []Event{{ID: id + "-probe", Message: msg}}
}

func (p *LiveProvider) probeHTTP(ctx context.Context, id string, c CheckConfig) (string, []Event) {
	body, err := p.get(ctx, c.URL, c.HostHeader, c.ExpectStatus)
	var doc any
	if err == nil && (len(c.JSON) > 0 || len(c.DegradedIf) > 0) && json.Unmarshal(body, &doc) != nil {
		err = errInvalidBody
	}
	if err != nil {
		return failed(id, "HTTP probe failed: "+describe(err)+".")
	}
	for _, a := range c.JSON {
		if !a.holds(doc) {
			return failed(id, a.text(fmt.Sprintf("HTTP probe failed: field %q has an unexpected value.", a.Field)))
		}
	}
	status, events := "healthy", []Event(nil)
	for i, a := range c.DegradedIf {
		if a.holds(doc) {
			status = "degraded"
			events = append(events, Event{ID: id + "-degraded-" + strconv.Itoa(i+1), Message: a.text(fmt.Sprintf("Degraded: field %q matched a degraded condition.", a.Field))})
		}
	}
	return status, events
}

func (a Assertion) text(fallback string) string {
	if a.Message != "" {
		return a.Message
	}
	return fallback
}

func (p *LiveProvider) probeDNS(ctx context.Context, id string, c CheckConfig) (string, []Event) {
	name := strings.TrimSuffix(c.Name, ".")
	addrs, err := p.lookup(ctx, c.Server, name+".") // fully qualified: no search domains
	if err == nil && len(addrs) == 0 {
		err = errInvalidBody
	}
	if err != nil {
		return failed(id, "DNS lookup of "+name+" failed: "+describe(err)+".")
	}
	return "healthy", nil
}

func (p *LiveProvider) probeTCP(ctx context.Context, id string, c CheckConfig) (string, []Event) {
	conn, err := p.dial(ctx, "tcp", c.Address)
	if err != nil {
		return failed(id, "TCP connection failed: "+describe(err)+".")
	}
	_ = conn.Close()
	return "healthy", nil
}

// tlsFailure carries a fixed, short reason out of the handshake's verification callback.
type tlsFailure string

func (e tlsFailure) Error() string { return string(e) }

// Verifies exactly as crypto/tls would (chain to the roots, then the name), but inside
// VerifyConnection so the leaf is still available to report its expiry when verification
// fails. No application data is ever sent.
func (p *LiveProvider) probeTLS(ctx context.Context, id string, c CheckConfig) (string, []Event) {
	host, _, _ := net.SplitHostPort(c.Address)
	name := c.ServerName
	if name == "" {
		name = host
	}
	conn, err := p.dial(ctx, "tcp", c.Address)
	if err != nil {
		if reason := describe(err); reason == "timeout" {
			return failed(id, "TLS check failed: timeout.")
		}
		return failed(id, "TLS check failed: connection failed.")
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	now := p.now()
	var leaf *x509.Certificate
	client := tls.Client(conn, &tls.Config{
		ServerName:         name,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // replaced by VerifyConnection below, which always runs
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return tlsFailure("handshake failed")
			}
			leaf = cs.PeerCertificates[0]
			switch {
			case now.After(leaf.NotAfter):
				return tlsFailure("certificate expired")
			case now.Before(leaf.NotBefore):
				return tlsFailure("certificate not yet valid")
			}
			intermediates := x509.NewCertPool()
			for _, cert := range cs.PeerCertificates[1:] {
				intermediates.AddCert(cert)
			}
			_, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: p.roots, Intermediates: intermediates, CurrentTime: now})
			var hostErr x509.HostnameError
			var invalid x509.CertificateInvalidError
			switch {
			case err == nil:
				return nil
			case errors.As(err, &hostErr):
				return tlsFailure("name mismatch")
			case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
				return tlsFailure("certificate expired") // an expired intermediate
			}
			return tlsFailure("untrusted certificate")
		},
	})
	err = client.HandshakeContext(ctx)
	var events []Event
	if leaf != nil {
		date := leaf.NotAfter.UTC().Format(time.DateOnly)
		msg := "Certificate valid until " + date + "."
		if now.After(leaf.NotAfter) {
			msg = "Certificate expired on " + date + "."
		}
		events = []Event{{ID: id + "-cert", Message: msg}}
	}
	if err != nil {
		var reason tlsFailure
		switch {
		case errors.As(err, &reason):
		case errors.Is(err, context.DeadlineExceeded) || describe(err) == "timeout":
			reason = "timeout"
		default:
			reason = "handshake failed"
		}
		status, probe := failed(id, "TLS check failed: "+string(reason)+".")
		return status, append(probe, events...)
	}
	_ = client.Close()
	left := leaf.NotAfter.Sub(now)
	if left > time.Duration(c.warnDays())*24*time.Hour {
		return "healthy", events
	}
	days := int(left / (24 * time.Hour))
	when := "in " + strconv.Itoa(days) + " days"
	switch days {
	case 0:
		when = "within a day"
	case 1:
		when = "in 1 day"
	}
	events[0].Message = "Certificate expires " + when + " (" + leaf.NotAfter.UTC().Format(time.DateOnly) + ")."
	return "degraded", events
}

// Bodies are bounded, redirects are not followed and unexpected statuses are errors
// (expect 0 accepts any 2xx).
func (p *LiveProvider) get(ctx context.Context, target, host string, expect int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Accept", "application/json, */*;q=0.5")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if (expect == 0 && (resp.StatusCode < 200 || resp.StatusCode > 299)) || (expect != 0 && resp.StatusCode != expect) {
		return nil, httpStatusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxProbeBody {
		return nil, errInvalidBody
	}
	return body, nil
}

// Short, fixed descriptions: raw errors can contain URLs or internal addresses.
func describe(err error) string {
	var status httpStatusError
	var dnsErr *net.DNSError
	var netErr net.Error
	switch {
	case errors.As(err, &status):
		return status.Error()
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return "timeout"
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return "name not found"
	case errors.Is(err, errInvalidBody):
		return "invalid response"
	}
	return "unreachable"
}

// Clamp rounding noise around the bounds; anything further out is treated as unknown.
func toPercent(v *float64) *float64 {
	if v == nil || *v < -1 || *v > 101 {
		return nil
	}
	return percent(math.Round(min(max(*v, 0), 100)*10) / 10)
}

func latest(times ...time.Time) time.Time {
	var out time.Time
	for _, t := range times {
		if t.After(out) {
			out = t
		}
	}
	return out
}
