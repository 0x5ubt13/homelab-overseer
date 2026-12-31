package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	qNode   = `up{job="node"}`
	qProm   = `up{job="prometheus"}`
	qCPU    = `100*(1-avg(rate(node_cpu_seconds_total{mode="idle"}[5m])))`
	qRAM    = `100*(1-node_memory_MemAvailable_bytes/node_memory_MemTotal_bytes)`
	qDisk   = `100*(1-node_filesystem_avail_bytes{mountpoint="/",fstype="ext4"}/node_filesystem_size_bytes{mountpoint="/",fstype="ext4"})`
	qTemp   = `max(node_hwmon_temp_celsius{chip="thermal_thermal_zone0"})`
	qPgUp   = `pg_up`
	qBroken = `broken(`
)

func allUp() map[string]string {
	return map[string]string{qProm: "1", qNode: "1", qCPU: "12.345", qRAM: "41.2", qDisk: "63", qTemp: "47.2", qPgUp: "1"}
}

// Fake Prometheus: empty vector for unknown queries, 400 for qBroken.
func fakePrometheus(t *testing.T, values map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/query" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query().Get("query")
		if q == qBroken {
			http.Error(w, `{"status":"error","errorType":"bad_data"}`, 400)
			return
		}
		result := "[]"
		if v, ok := values[q]; ok {
			result = fmt.Sprintf(`[{"metric":{},"value":[1767182400.123,%q]}]`, v)
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":%s}}`, result)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func deadURL() string {
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	return dead.URL
}

// Fake web app with a hostname allow-list: it rejects unexpected Host headers with 403.
func fakeApp(t *testing.T, body string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "localhost:3100" {
			http.Error(w, "forbidden", 403)
			return
		}
		if body == "hang" {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const healthyApp = `{"status":"ok","bootstrapStatus":"ready","databaseBackup":{"enabled":true,"status":"ok","warnings":[]}}`

func dnsOK(context.Context, string, string) ([]string, error) { return []string{"192.168.1.10"}, nil }

// A representative homelab: every check type, metrics, an event and degradedIf assertions.
const fixtureConfig = `{
  "prometheus": "http://prometheus:9090",
  "services": [
    {"id": "node", "name": "Home server", "host": "homeserver",
     "check": {"type": "prometheus", "query": "up{job=\"node\"}"},
     "metrics": {
       "cpu": "100*(1-avg(rate(node_cpu_seconds_total{mode=\"idle\"}[5m])))",
       "ram": "100*(1-node_memory_MemAvailable_bytes/node_memory_MemTotal_bytes)",
       "disk": "100*(1-node_filesystem_avail_bytes{mountpoint=\"/\",fstype=\"ext4\"}/node_filesystem_size_bytes{mountpoint=\"/\",fstype=\"ext4\"})"
     },
     "events": [{"id": "node-temp", "query": "max(node_hwmon_temp_celsius{chip=\"thermal_thermal_zone0\"})", "format": "SoC temperature: %.0f °C", "warnAbove": 80}]},
    {"id": "postgres", "name": "PostgreSQL", "host": "homeserver", "check": {"type": "prometheus", "query": "pg_up"}},
    {"id": "app", "name": "Web app", "host": "homeserver",
     "check": {"type": "http", "url": "http://host.docker.internal:3100/api/health", "hostHeader": "localhost:3100",
       "degradedIf": [
         {"field": "status", "notEquals": "ok", "message": "The app does not report a healthy status."},
         {"field": "databaseBackup.status", "notEquals": "ok", "message": "The database backup needs attention."},
         {"field": "databaseBackup.warnings", "empty": false, "message": "The database backup reports warnings."}
       ]}},
    {"id": "dns", "name": "Local DNS", "host": "homeserver", "check": {"type": "dns", "server": "host.docker.internal:53", "name": "router.lan"}},
    {"id": "prometheus", "name": "Prometheus", "host": "homeserver", "check": {"type": "prometheus", "query": "up{job=\"prometheus\"}"}}
  ]
}`

// The fixture homelab, pointed at fakes.
func fixture(t *testing.T, prom, appBody string) *LiveProvider {
	t.Helper()
	cfg, err := parseConfig([]byte(fixtureConfig))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Prometheus = strings.TrimRight(prom, "/") // as validate() normalises it
	cfg.Services[2].Check.URL = fakeApp(t, appBody).URL + "/api/health"
	p := newLiveProvider(cfg)
	p.lookup = dnsOK
	return p
}

func providerFor(t *testing.T, config string) *LiveProvider {
	t.Helper()
	cfg, err := parseConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	return newLiveProvider(cfg)
}

func liveSnapshot(t *testing.T, p *LiveProvider) (Snapshot, string) {
	t.Helper()
	w := request(newAPI(testToken, p), "GET", "/api/v1/services", testToken)
	if w.Code != 200 {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
	var s Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	return s, w.Body.String()
}
func byID(s Snapshot) map[string]Service {
	out := map[string]Service{}
	for _, v := range s.Services {
		out[v.ID] = v
	}
	return out
}
func services(t *testing.T, p *LiveProvider) map[string]Service {
	t.Helper()
	s, _ := liveSnapshot(t, p)
	return byID(s)
}
func hasEvent(s Service, id, contains string) bool {
	for _, e := range s.Events {
		if e.ID == id && strings.Contains(e.Message, contains) {
			return true
		}
	}
	return false
}

func TestExampleConfigIsValid(t *testing.T) {
	if _, err := loadConfig("config.example.json"); err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfig([]byte(fixtureConfig))
	if err != nil {
		t.Fatal(err)
	}
	if q := cfg.Services[0].Metrics; q.CPU != qCPU || q.RAM != qRAM || q.Disk != qDisk || cfg.Services[0].Events[0].Query != qTemp {
		t.Fatal("queries drifted")
	}
}

// Optional: validates any deployment configs kept in a sibling ../deploy directory.
func TestDeploymentConfigsAreValid(t *testing.T) {
	paths, _ := filepath.Glob("../deploy/*.json")
	if len(paths) == 0 {
		t.Skip("no ../deploy/*.json configs present")
	}
	for _, path := range paths {
		if _, err := loadConfig(path); err != nil {
			t.Fatalf("%s: %v", filepath.Base(path), err)
		}
	}
}

func TestConfigValidation(t *testing.T) {
	svc := func(check string) string {
		return `{"prometheus":"http://prom:9090","services":[{"id":"a","name":"A","host":"h","check":` + check + `}]}`
	}
	if _, err := parseConfig([]byte(svc(`{"type":"tcp","address":"nas.lan:22"}`))); err != nil {
		t.Fatal(err)
	}
	for name, config := range map[string]string{
		"unknown field":        `{"services":[{"id":"a","name":"A","host":"h","check":{"type":"tcp","address":"x:1"},"colour":"red"}]}`,
		"unknown check field":  svc(`{"type":"tcp","address":"x:1","port":22}`),
		"field for other type": svc(`{"type":"tcp","address":"x:1","url":"http://x"}`),
		"trailing data":        svc(`{"type":"tcp","address":"x:1"}`) + `{}`,
		"wrong type":           svc(`{"type":"http","url":"http://x","expectStatus":"200"}`),
		"no services":          `{"services":[]}`,
		"bad id":               `{"services":[{"id":"Bad_ID","name":"A","host":"h","check":{"type":"tcp","address":"x:1"}}]}`,
		"duplicate id":         `{"services":[{"id":"a","name":"A","host":"h","check":{"type":"tcp","address":"x:1"}},{"id":"a","name":"B","host":"h","check":{"type":"tcp","address":"x:2"}}]}`,
		"missing name":         `{"services":[{"id":"a","host":"h","check":{"type":"tcp","address":"x:1"}}]}`,
		"unknown type":         svc(`{"type":"ping","address":"x:1"}`),
		"file URL":             svc(`{"type":"http","url":"file:///etc/passwd"}`),
		"userinfo URL":         svc(`{"type":"http","url":"http://admin:hunter2@x/health"}`),
		"bad status":           svc(`{"type":"http","url":"http://x","expectStatus":999}`),
		"two operators":        svc(`{"type":"http","url":"http://x","json":[{"field":"a","equals":1,"empty":true}]}`),
		"no operator":          svc(`{"type":"http","url":"http://x","json":[{"field":"a"}]}`),
		"object operand":       svc(`{"type":"http","url":"http://x","json":[{"field":"a","equals":{"b":1}}]}`),
		"bad field path":       svc(`{"type":"http","url":"http://x","degradedIf":[{"field":"a..b","empty":true}]}`),
		"dns without port":     svc(`{"type":"dns","server":"10.0.0.1","name":"x.lan"}`),
		"dns IP name":          svc(`{"type":"dns","server":"10.0.0.1:53","name":"10.0.0.2"}`),
		"tcp bad port":         svc(`{"type":"tcp","address":"x:70000"}`),
		"empty prom query":     svc(`{"type":"prometheus"}`),
		"metrics w/o prom":     `{"services":[{"id":"a","name":"A","host":"h","check":{"type":"tcp","address":"x:1"},"metrics":{"cpu":"up"}}]}`,
		"prom check w/o prom":  `{"services":[{"id":"a","name":"A","host":"h","check":{"type":"prometheus","query":"up"}}]}`,
		"empty metrics":        `{"prometheus":"http://p:9090","services":[{"id":"a","name":"A","host":"h","check":{"type":"tcp","address":"x:1"},"metrics":{}}]}`,
		"prom URL with query":  `{"prometheus":"http://p:9090/?x=1","services":[{"id":"a","name":"A","host":"h","check":{"type":"prometheus","query":"up"}}]}`,
		"two verbs":            `{"prometheus":"http://p:9090","services":[{"id":"a","name":"A","host":"h","check":{"type":"prometheus","query":"up"},"events":[{"id":"e","query":"up","format":"%v and %v"}]}]}`,
		"string verb":          `{"prometheus":"http://p:9090","services":[{"id":"a","name":"A","host":"h","check":{"type":"prometheus","query":"up"},"events":[{"id":"e","query":"up","format":"%s"}]}]}`,
		"reserved event id":    `{"prometheus":"http://p:9090","services":[{"id":"a","name":"A","host":"h","check":{"type":"prometheus","query":"up"},"events":[{"id":"a-probe","query":"up","format":"%v"}]}]}`,
		"too many events":      `{"prometheus":"http://p:9090","services":[{"id":"a","name":"A","host":"h","check":{"type":"prometheus","query":"up"},"events":[` + strings.Repeat(`{"id":"e","query":"up","format":"%v"},`, 5) + `{"id":"f","query":"up","format":"%v"}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig([]byte(config))
			if err == nil {
				t.Fatal("accepted")
			}
			if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "/etc/passwd") {
				t.Fatal("error echoes configured value:", err)
			}
		})
	}
}

func TestFormatValidation(t *testing.T) {
	for f, ok := range map[string]bool{"%v": true, "Temp: %.0f °C": true, "%f%%": true, "Load %.2f": true, "100%% %v": true,
		"": false, "none": false, "%v %v": false, "%d": false, "%s": false, "%x": false, "%.f": false, "%.10f": false, "%": false, "%[1]v": false, "%*v": false} {
		if validFormat(f) != ok {
			t.Errorf("%q: want %v", f, ok)
		}
	}
}

func TestAssertions(t *testing.T) {
	var doc any
	_ = json.Unmarshal([]byte(`{"a":{"b":[{"c":"ok"}],"n":3,"z":null,"e":[],"t":true}}`), &doc)
	for config, want := range map[string]bool{
		`{"field":"a.b.0.c","equals":"ok"}`: true, `{"field":"a.b.1.c","equals":"ok"}`: false,
		`{"field":"a.n","equals":3}`: true, `{"field":"a.n","equals":"3"}`: false, `{"field":"a.t","equals":true}`: true,
		`{"field":"a.z","equals":null}`: true, `{"field":"a.missing","notEquals":"ok"}`: true, `{"field":"a.b.0.c","notEquals":"ok"}`: false,
		`{"field":"a.e","empty":true}`: true, `{"field":"a.missing","empty":true}`: true, `{"field":"a.z","empty":true}`: true,
		`{"field":"a.b","empty":false}`: true, `{"field":"a.n","empty":true}`: false, `{"field":"a.b","equals":"x"}`: false,
	} {
		var a Assertion
		if err := json.Unmarshal([]byte(config), &a); err != nil || a.compile() != nil {
			t.Fatal(config)
		}
		if a.holds(doc) != want {
			t.Errorf("%s: want %v", config, want)
		}
	}
}

func TestLiveAllUp(t *testing.T) {
	snap, _ := liveSnapshot(t, fixture(t, fakePrometheus(t, allUp()).URL+"/", healthyApp))
	got := byID(snap)
	if snap.Source != "live" || len(snap.Services) != 5 || snap.ObservedAt.Location() != time.UTC || snap.Services[0].ID != "node" {
		t.Fatal("snapshot")
	}
	for _, id := range []string{"node", "postgres", "app", "dns", "prometheus"} {
		if s := got[id]; s.Status != "healthy" || len(s.Alerts) != 0 || s.UpdatedAt.IsZero() {
			t.Fatalf("%s: %+v", id, s)
		}
	}
	node := got["node"]
	if node.Metrics.CPU == nil || *node.Metrics.CPU != 12.3 || *node.Metrics.RAM != 41.2 || *node.Metrics.Disk != 63 {
		t.Fatal("metrics")
	}
	if len(node.Events) != 1 || node.Events[0].Message != "SoC temperature: 47 °C" || got["postgres"].Metrics.CPU != nil {
		t.Fatalf("events %+v", node.Events)
	}
	values := allUp()
	values[qTemp] = "85.4"
	node = services(t, fixture(t, fakePrometheus(t, values).URL, healthyApp))["node"]
	if !hasEvent(node, "node-temp", "SoC temperature: 85 °C (warning: at or above 80)") || node.Status != "healthy" {
		t.Fatalf("%+v", node.Events)
	}
}

func TestLivePrometheusDown(t *testing.T) {
	p := fixture(t, deadURL(), healthyApp)
	p.cfg.Services = append(p.cfg.Services, ServiceConfig{ID: "nas", Name: "NAS", Host: "nas", Metrics: &MetricQueries{Disk: qDisk},
		Check: CheckConfig{Type: "tcp", Address: listen(t)}})
	snap, raw := liveSnapshot(t, p)
	got := byID(snap)
	for _, id := range []string{"node", "postgres", "prometheus"} {
		if s := got[id]; s.Status != "unknown" || len(s.Alerts) != 0 || !hasEvent(s, id+"-prometheus", "Prometheus is not responding; status unknown.") {
			t.Fatalf("%s: %+v", id, s)
		}
	}
	if !strings.Contains(raw, `"metrics":{"cpu":null,"ram":null,"disk":null}`) || got["app"].Status != "healthy" || got["dns"].Status != "healthy" {
		t.Fatal(raw)
	}
	if s := got["nas"]; s.Status != "healthy" || s.Metrics.Disk != nil || !hasEvent(s, "nas-prometheus", "metrics unavailable") {
		t.Fatalf("%+v", s)
	}
}

func TestLiveNullMetricsAndPrometheusValues(t *testing.T) {
	values := allUp()
	delete(values, qCPU)
	values[qRAM] = "NaN"
	values[qPgUp] = "0"
	values[qProm] = "2"
	delete(values, qNode)
	p := fixture(t, fakePrometheus(t, values).URL, healthyApp)
	p.cfg.Services = append(p.cfg.Services, ServiceConfig{ID: "bad", Name: "Bad", Host: "h", Check: CheckConfig{Type: "prometheus", Query: qBroken}})
	snap, raw := liveSnapshot(t, p)
	got := byID(snap)
	if !strings.Contains(raw, `"metrics":{"cpu":null,"ram":null,"disk":63}`) || len(got["node"].Alerts) != 0 {
		t.Fatal(raw)
	}
	for id, event := range map[string]string{"node": "node-nodata", "prometheus": "prometheus-value", "bad": "bad-query"} {
		if s := got[id]; s.Status != "unknown" || !hasEvent(s, event, "status unknown") {
			t.Fatalf("%s: %+v", id, s)
		}
	}
	if s := got["postgres"]; s.Status != "down" || len(s.Alerts) != 1 || s.Alerts[0].Rule != "service_down" {
		t.Fatalf("%+v", s)
	}
}

func TestLiveHTTPFailures(t *testing.T) {
	prom := fakePrometheus(t, allUp()).URL
	for _, tc := range []struct {
		name, body, host, want string
		expect                 int
	}{
		{"forbidden", healthyApp, "evil.example", "HTTP probe failed: HTTP 403.", 0},
		{"timeout", "hang", "localhost:3100", "HTTP probe failed: timeout.", 0},
		{"bad-json", "<html>", "localhost:3100", "HTTP probe failed: invalid response.", 0},
		{"unexpected-status", healthyApp, "localhost:3100", "HTTP probe failed: HTTP 200.", 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixture(t, prom, tc.body)
			p.cfg.Services[2].Check.HostHeader = tc.host
			p.cfg.Services[2].Check.ExpectStatus = tc.expect
			p.timeout = 200 * time.Millisecond
			started := time.Now()
			s := services(t, p)["app"]
			if s.Status != "down" || len(s.Alerts) != 1 || len(s.Events) != 1 || s.Events[0].ID != "app-probe" || s.Events[0].Message != tc.want {
				t.Fatalf("%+v", s)
			}
			if time.Since(started) > time.Second {
				t.Fatal("probe deadline not enforced")
			}
		})
	}
	p := providerFor(t, `{"services":[{"id":"app","name":"App","host":"h","check":{"type":"http","url":"`+fakeApp(t, `{"status":"starting"}`).URL+
		`","hostHeader":"localhost:3100","json":[{"field":"status","equals":"ok"}]}}]}`)
	if s := services(t, p)["app"]; s.Status != "down" || !hasEvent(s, "app-probe", `field "status" has an unexpected value`) {
		t.Fatalf("%+v", s)
	}
}

func TestLiveDegradedIf(t *testing.T) {
	body := `{"status":"ok","bootstrapStatus":"ready","databaseBackup":{"enabled":true,"status":"ok","warnings":["backup older than 24h"]}}`
	s := services(t, fixture(t, fakePrometheus(t, allUp()).URL, body))["app"]
	if s.Status != "degraded" || len(s.Alerts) != 0 || len(s.Events) != 1 || !hasEvent(s, "app-degraded-3", "backup reports warnings") {
		t.Fatalf("%+v", s)
	}
	body = `{"status":"degraded","databaseBackup":{"status":"failed","warnings":[]}}`
	s = services(t, fixture(t, fakePrometheus(t, allUp()).URL, body))["app"]
	if s.Status != "degraded" || len(s.Events) != 2 || !hasEvent(s, "app-degraded-1", "") || !hasEvent(s, "app-degraded-2", "") {
		t.Fatalf("%+v", s)
	}
}

func TestLiveDNS(t *testing.T) {
	prom := fakePrometheus(t, allUp()).URL
	p := fixture(t, prom, healthyApp)
	var server, name string
	p.lookup = func(_ context.Context, s, n string) ([]string, error) {
		server, name = s, n
		return []string{"10.0.0.1"}, nil
	}
	if s := services(t, p)["dns"]; s.Status != "healthy" || server != "host.docker.internal:53" || name != "router.lan." {
		t.Fatalf("%+v %s %s", s, server, name)
	}
	for want, lookup := range map[string]func(context.Context, string, string) ([]string, error){
		"DNS lookup of router.lan failed: unreachable.":      func(context.Context, string, string) ([]string, error) { return nil, errors.New("connection refused") },
		"DNS lookup of router.lan failed: name not found.":   func(context.Context, string, string) ([]string, error) { return nil, &net.DNSError{IsNotFound: true} },
		"DNS lookup of router.lan failed: invalid response.": func(context.Context, string, string) ([]string, error) { return nil, nil },
	} {
		p.lookup = lookup
		if s := services(t, p)["dns"]; s.Status != "down" || !hasEvent(s, "dns-probe", want) {
			t.Fatalf("%+v", s)
		}
	}
}

func listen(t *testing.T) string {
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
			c.Close()
		}
	}()
	return l.Addr().String()
}

func TestLiveTCP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	l.Close() // nothing listens here any more
	p := providerFor(t, `{"services":[{"id":"open","name":"Open","host":"h","check":{"type":"tcp","address":"`+listen(t)+`"}},`+
		`{"id":"closed","name":"Closed","host":"h","check":{"type":"tcp","address":"`+closed+`"}}]}`)
	got := services(t, p)
	if s := got["open"]; s.Status != "healthy" || len(s.Events) != 0 {
		t.Fatalf("%+v", s)
	}
	if s := got["closed"]; s.Status != "down" || len(s.Alerts) != 1 || !hasEvent(s, "closed-probe", "TCP connection failed: unreachable.") {
		t.Fatalf("%+v", s)
	}
}

// A large inventory of hanging targets still answers within one probe deadline.
func TestLiveSharedDeadline(t *testing.T) {
	hang := fakeApp(t, "hang").URL
	var list []string
	for i := range 3 * parallelProbes {
		list = append(list, fmt.Sprintf(`{"id":"s%d","name":"S","host":"h","check":{"type":"http","url":"%s","hostHeader":"localhost:3100"}}`, i, hang))
	}
	p := providerFor(t, `{"services":[`+strings.Join(list, ",")+`]}`)
	p.timeout = 200 * time.Millisecond
	started := time.Now()
	for id, s := range services(t, p) {
		if s.Status != "down" || !hasEvent(s, id+"-probe", "timeout") {
			t.Fatalf("%s: %+v", id, s)
		}
	}
	if time.Since(started) > time.Second {
		t.Fatal("snapshot exceeded the shared deadline")
	}
}

func TestLiveProviderFromEnv(t *testing.T) {
	t.Setenv("HOMELAB_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	if _, err := liveProviderFromEnv(); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "overseer.json")
	if err := os.WriteFile(path, []byte(`{"services":[{"id":"a","name":"A","host":"h","check":{"type":"tcp","address":"x:1"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMELAB_CONFIG", path)
	if p, err := liveProviderFromEnv(); err != nil || len(p.cfg.Services) != 1 {
		t.Fatal(err)
	}
}
