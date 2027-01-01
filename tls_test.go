package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newCA(t *testing.T) testCA {
	t.Helper()
	key := newKey(t)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test root"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour * 3650)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return testCA{cert, key, pool}
}

// Issues a leaf for localhost and 127.0.0.1 (or names), signed by ca (nil: self-signed).
func (ca *testCA) leaf(t *testing.T, notBefore, notAfter time.Time, names ...string) tls.Certificate {
	t.Helper()
	if len(names) == 0 {
		names = []string{"localhost"}
	}
	key := newKey(t)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	parent, signer := tmpl, key
	if ca != nil {
		parent, signer = ca.cert, ca.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// A TLS server that completes handshakes and closes; "hang" accepts and never answers.
func tlsServer(t *testing.T, cert *tls.Certificate) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if cert == nil {
					time.Sleep(time.Second)
					return
				}
				s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*cert}})
				_ = s.SetDeadline(time.Now().Add(2 * time.Second))
				_ = s.Handshake()
			}()
		}
	}()
	return l.Addr().String()
}

func tlsProvider(t *testing.T, roots *x509.CertPool, checks ...string) *LiveProvider {
	t.Helper()
	var list []string
	for i, c := range checks {
		list = append(list, `{"id":"s`+string(rune('a'+i))+`","name":"S","host":"h","check":`+c+`}`)
	}
	p := providerFor(t, `{"services":[`+strings.Join(list, ",")+`]}`)
	p.roots = roots
	return p
}

func TestLiveTLS(t *testing.T) {
	ca := newCA(t)
	now, day := time.Now(), 24*time.Hour
	valid := ca.leaf(t, now.Add(-day), now.Add(90*day))
	expiring := ca.leaf(t, now.Add(-day), now.Add(5*day+time.Hour))
	expired := ca.leaf(t, now.Add(-30*day), now.Add(-day))
	future := ca.leaf(t, now.Add(day), now.Add(90*day))
	other := ca.leaf(t, now.Add(-day), now.Add(90*day), "other.example")
	self := (*testCA)(nil).leaf(t, now.Add(-day), now.Add(90*day))
	closed := deadURL()[len("http://"):]
	date := func(c tls.Certificate) string {
		leaf, _ := x509.ParseCertificate(c.Certificate[0])
		return leaf.NotAfter.UTC().Format(time.DateOnly)
	}
	_, port, _ := net.SplitHostPort(tlsServer(t, &valid))
	cases := []struct {
		check, status, probe, cert string
	}{
		{`{"type":"tls","address":"` + tlsServer(t, &valid) + `","serverName":"localhost"}`, "healthy", "", "Certificate valid until " + date(valid) + "."},
		{`{"type":"tls","address":"localhost:` + port + `"}`, "healthy", "", "Certificate valid until"},
		{`{"type":"tls","address":"` + tlsServer(t, &valid) + `"}`, "healthy", "", "Certificate valid until"}, // IP SAN, no SNI
		{`{"type":"tls","address":"` + tlsServer(t, &expiring) + `","serverName":"localhost"}`, "degraded", "", "Certificate expires in 5 days (" + date(expiring) + ")."},
		{`{"type":"tls","address":"` + tlsServer(t, &valid) + `","serverName":"localhost","warnDays":365}`, "degraded", "", "Certificate expires in 89 days"},
		{`{"type":"tls","address":"` + tlsServer(t, &expiring) + `","serverName":"localhost","warnDays":3}`, "healthy", "", "Certificate valid until"},
		{`{"type":"tls","address":"` + tlsServer(t, &expired) + `","serverName":"localhost"}`, "down", "TLS check failed: certificate expired.", "Certificate expired on " + date(expired) + "."},
		{`{"type":"tls","address":"` + tlsServer(t, &future) + `","serverName":"localhost"}`, "down", "TLS check failed: certificate not yet valid.", "Certificate valid until"},
		{`{"type":"tls","address":"` + tlsServer(t, &other) + `","serverName":"localhost"}`, "down", "TLS check failed: name mismatch.", "Certificate valid until"},
		{`{"type":"tls","address":"` + tlsServer(t, &self) + `","serverName":"localhost"}`, "down", "TLS check failed: untrusted certificate.", "Certificate valid until"},
		{`{"type":"tls","address":"` + closed + `"}`, "down", "TLS check failed: connection failed.", ""},
		{`{"type":"tls","address":"` + tlsServer(t, nil) + `"}`, "down", "TLS check failed: timeout.", ""},
	}
	var checks []string
	for _, tc := range cases {
		checks = append(checks, tc.check)
	}
	p := tlsProvider(t, ca.pool, checks...)
	p.timeout = 300 * time.Millisecond
	started := time.Now()
	got := services(t, p)
	if time.Since(started) > time.Second {
		t.Fatal("TLS checks exceeded the shared deadline")
	}
	for i, tc := range cases {
		id := "s" + string(rune('a'+i))
		s := got[id]
		if s.Status != tc.status || (tc.status == "down") != (len(s.Alerts) == 1) {
			t.Errorf("%d %s: %+v", i, tc.check, s)
		}
		if tc.probe != "" && !hasEvent(s, id+"-probe", tc.probe) {
			t.Errorf("%d: missing probe event %q: %+v", i, tc.probe, s.Events)
		}
		if tc.cert != "" && !hasEvent(s, id+"-cert", tc.cert) {
			t.Errorf("%d: missing cert event %q: %+v", i, tc.cert, s.Events)
		}
		if tc.cert == "" && hasEvent(s, id+"-cert", "") {
			t.Errorf("%d: unexpected cert event: %+v", i, s.Events)
		}
	}
}

// httptest's certificate is trusted only through the injected pool, never the system roots.
func TestLiveTLSRootsInjection(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	for roots, want := range map[*x509.CertPool]string{pool: "healthy", x509.NewCertPool(): "down"} {
		p := tlsProvider(t, roots, `{"type":"tls","address":"`+addr+`","serverName":"example.com"}`)
		if s := services(t, p)["sa"]; s.Status != want || !hasEvent(s, "sa-cert", "") {
			t.Fatalf("%s: %+v", want, s)
		}
	}
}

func TestTLSConfigValidation(t *testing.T) {
	svc := func(check string) string {
		return `{"services":[{"id":"a","name":"A","host":"h","check":` + check + `}]}`
	}
	cfg, err := parseConfig([]byte(svc(`{"type":"tls","address":"homelab.example.com:443","serverName":"homelab.example.com","warnDays":21}`)))
	if err != nil || cfg.Services[0].Check.warnDays() != 21 {
		t.Fatal(err)
	}
	if cfg, err = parseConfig([]byte(svc(`{"type":"tls","address":"10.0.0.1:443"}`))); err != nil || cfg.Services[0].Check.warnDays() != defaultWarnDays {
		t.Fatal(err)
	}
	for name, check := range map[string]string{
		"no address":         `{"type":"tls"}`,
		"no port":            `{"type":"tls","address":"homelab.example.com"}`,
		"port 0":             `{"type":"tls","address":"x:0"}`,
		"port 65536":         `{"type":"tls","address":"x:65536"}`,
		"URL address":        `{"type":"tls","address":"https://x:443"}`,
		"IP serverName":      `{"type":"tls","address":"x:443","serverName":"10.0.0.1"}`,
		"bad serverName":     `{"type":"tls","address":"x:443","serverName":"bad name"}`,
		"long serverName":    `{"type":"tls","address":"x:443","serverName":"` + strings.Repeat("a.", 127) + `a"}`,
		"warnDays 0":         `{"type":"tls","address":"x:443","warnDays":0}`,
		"warnDays 366":       `{"type":"tls","address":"x:443","warnDays":366}`,
		"warnDays string":    `{"type":"tls","address":"x:443","warnDays":"14"}`,
		"warnDays for tcp":   `{"type":"tcp","address":"x:443","warnDays":14}`,
		"serverName for tcp": `{"type":"tcp","address":"x:443","serverName":"x"}`,
		"url for tls":        `{"type":"tls","address":"x:443","url":"https://x"}`,
		"insecure":           `{"type":"tls","address":"x:443","insecureSkipVerify":true}`,
	} {
		if _, err := parseConfig([]byte(svc(check))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	reserved := `{"prometheus":"http://p:9090","services":[{"id":"a","name":"A","host":"h","check":{"type":"tls","address":"x:443"},"events":[{"id":"a-cert","query":"up","format":"%v"}]}]}`
	if _, err := parseConfig([]byte(reserved)); err == nil {
		t.Error("reserved cert event id accepted")
	}
}
