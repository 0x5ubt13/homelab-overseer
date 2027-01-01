package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Live provider configuration: a JSON file (HOMELAB_CONFIG, default /config/overseer.json),
// decoded strictly (unknown fields are rejected) and validated once at startup.
//
//	{
//	  "prometheus": "http://prometheus:9090",   // optional; required by prometheus checks, metrics and events
//	  "services": [{                            // 1–100 services, shown in this order
//	    "id": "nas",                            // ^[a-z0-9][a-z0-9-]{0,63}$, unique
//	    "name": "NAS", "host": "homeserver",    // display text, ≤128 characters
//	    "check": {"type": "tcp", "address": "192.168.1.10:22"},
//	    "metrics": {"cpu": "<PromQL>", "ram": "<PromQL>", "disk": "<PromQL>"},          // optional, percentages 0–100
//	    "events": [{"id": "nas-temp", "query": "<PromQL>", "format": "CPU: %.0f °C", "warnAbove": 80}] // optional, ≤5
//	  }]
//	}
//
// Check types (fields not listed for a type are rejected):
//
//	prometheus  query                     instant query; 1 ⇒ healthy, 0 ⇒ down, no single value ⇒ unknown
//	http        url, hostHeader,          GET without redirects; status must equal expectStatus (default: any 2xx);
//	            expectStatus, json,       every "json" assertion must hold (else down); each "degradedIf"
//	            degradedIf                assertion that holds marks the service degraded (≤10 each)
//	dns         server, name              resolve name through server (host:port); no answer ⇒ down
//	tcp         address                   TCP connect to host:port
//	tls         address, serverName,      TLS handshake with host:port, verified against the system roots
//	            warnDays                  (SSL_CERT_FILE is honoured); SNI defaults to the address host;
//	                                      expiring within warnDays (1–365, default 14) ⇒ degraded
//
// An assertion is {"field": "a.b.0.c", <one of "equals": scalar, "notEquals": scalar, "empty": bool>,
// "message": optional event text}. "empty": true holds for missing, null, "", [] and {}.
// Event "format" contains exactly one value verb (%v, %f or %.Nf; %% for a literal percent sign);
// when the value is >= warnAbove a warning suffix is appended. Events with no value are omitted.
// If Prometheus does not answer, prometheus checks report unknown (never down) with an event.

const (
	defaultConfigPath = "/config/overseer.json"
	maxConfigBytes    = 1 << 20
	maxServices       = 100
	maxServiceEvents  = 5
	maxAssertions     = 10
	defaultWarnDays   = 14
)

type Config struct {
	Prometheus string          `json:"prometheus"`
	Services   []ServiceConfig `json:"services"`
}
type ServiceConfig struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Host    string         `json:"host"`
	Check   CheckConfig    `json:"check"`
	Metrics *MetricQueries `json:"metrics"`
	Events  []EventConfig  `json:"events"`
}
type CheckConfig struct {
	Type         string      `json:"type"`
	Query        string      `json:"query"`
	URL          string      `json:"url"`
	HostHeader   string      `json:"hostHeader"`
	ExpectStatus int         `json:"expectStatus"`
	JSON         []Assertion `json:"json"`
	DegradedIf   []Assertion `json:"degradedIf"`
	Server       string      `json:"server"`
	Name         string      `json:"name"`
	Address      string      `json:"address"`
	ServerName   string      `json:"serverName"`
	WarnDays     *int        `json:"warnDays"`
}
type MetricQueries struct {
	CPU  string `json:"cpu"`
	RAM  string `json:"ram"`
	Disk string `json:"disk"`
}
type EventConfig struct {
	ID        string   `json:"id"`
	Query     string   `json:"query"`
	Format    string   `json:"format"`
	WarnAbove *float64 `json:"warnAbove"`
}
type Assertion struct {
	Field     string          `json:"field"`
	Equals    json.RawMessage `json:"equals"`
	NotEquals json.RawMessage `json:"notEquals"`
	Empty     *bool           `json:"empty"`
	Message   string          `json:"message"`
	path      []string
	want      any
}

func (s ServiceConfig) usesPrometheus() bool {
	return s.Check.Type == "prometheus" || s.Metrics != nil || len(s.Events) > 0
}

// Errors name the offending field, never its value: URLs and headers may carry secrets.
func loadConfig(path string) (*Config, error) {
	f, err := os.Open(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("config file %q not found (set HOMELAB_CONFIG)", path)
	case err != nil:
		return nil, fmt.Errorf("config file %q cannot be opened", path)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes {
		return nil, fmt.Errorf("config file %q cannot be read or exceeds 1 MiB", path)
	}
	return parseConfig(data)
}

func parseConfig(data []byte) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		var syntax *json.SyntaxError
		var typ *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syntax):
			return nil, fmt.Errorf("config: invalid JSON near byte %d", syntax.Offset)
		case errors.As(err, &typ):
			return nil, fmt.Errorf("config: %s has the wrong type", typ.Field)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return nil, errors.New("config: " + strings.TrimPrefix(err.Error(), "json: "))
		}
		return nil, errors.New("config: invalid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("config: unexpected data after the JSON object")
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &c, nil
}

var (
	fieldPath  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}(\.[A-Za-z0-9_-]{1,64}){0,7}$`)
	hostHeader = regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]{1,255}$`)
	dnsLabel   = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?$`)
)

func (c *Config) validate() error {
	if c.Prometheus != "" {
		if !validURL(c.Prometheus, false) {
			return errors.New("prometheus: must be an http(s) base URL without credentials, query or fragment")
		}
		c.Prometheus = strings.TrimRight(c.Prometheus, "/")
	}
	if len(c.Services) == 0 || len(c.Services) > maxServices {
		return fmt.Errorf("services: between 1 and %d entries are required", maxServices)
	}
	seen := map[string]bool{}
	for i := range c.Services {
		s := &c.Services[i]
		if err := s.validate(c.Prometheus != ""); err != nil {
			return fmt.Errorf("services[%d].%w", i, err)
		}
		if seen[s.ID] {
			return fmt.Errorf("services[%d].id: duplicate", i)
		}
		seen[s.ID] = true
	}
	return nil
}

func (s *ServiceConfig) validate(havePrometheus bool) error {
	switch {
	case !identifier.MatchString(s.ID):
		return errors.New("id: must match ^[a-z0-9][a-z0-9-]{0,63}$")
	case !cleanText(s.Name, 128):
		return errors.New("name: required, ≤128 characters, no control characters")
	case !cleanText(s.Host, 128):
		return errors.New("host: required, ≤128 characters, no control characters")
	case s.usesPrometheus() && !havePrometheus:
		return errors.New("check/metrics/events: Prometheus queries require the top-level \"prometheus\" URL")
	}
	if err := s.Check.validate(); err != nil {
		return fmt.Errorf("check.%w", err)
	}
	if m := s.Metrics; m != nil {
		if m.CPU == "" && m.RAM == "" && m.Disk == "" {
			return errors.New("metrics: set at least one of cpu, ram, disk")
		}
		for name, q := range map[string]string{"cpu": m.CPU, "ram": m.RAM, "disk": m.Disk} {
			if q != "" && !validQuery(q) {
				return fmt.Errorf("metrics.%s: must be a single-line query of ≤1024 characters", name)
			}
		}
	}
	if len(s.Events) > maxServiceEvents {
		return fmt.Errorf("events: at most %d entries", maxServiceEvents)
	}
	ids := map[string]bool{}
	for j, e := range s.Events {
		switch {
		case !identifier.MatchString(e.ID) || ids[e.ID] || reservedEventID(s.ID, e.ID):
			return fmt.Errorf("events[%d].id: must be a unique identifier not reserved for probe events", j)
		case !validQuery(e.Query):
			return fmt.Errorf("events[%d].query: must be a single-line query of ≤1024 characters", j)
		case !validFormat(e.Format):
			return fmt.Errorf("events[%d].format: must contain exactly one %%v, %%f or %%.Nf verb (≤128 characters)", j)
		}
		ids[e.ID] = true
	}
	return nil
}

// Probe events use these IDs; configured events must not collide with them.
func reservedEventID(service, id string) bool {
	suffix, ok := strings.CutPrefix(id, service+"-")
	if !ok {
		return false
	}
	switch suffix {
	case "probe", "prometheus", "query", "nodata", "value", "cert":
		return true
	}
	return strings.HasPrefix(suffix, "degraded-")
}

func (c CheckConfig) warnDays() int {
	if c.WarnDays == nil {
		return defaultWarnDays
	}
	return *c.WarnDays
}

func (c *CheckConfig) validate() error {
	allowed := map[string]string{"prometheus": " query ", "http": " url hostHeader expectStatus json degradedIf ", "dns": " server name ", "tcp": " address ", "tls": " address serverName warnDays "}[c.Type]
	if allowed == "" {
		return errors.New("type: must be one of prometheus, http, dns, tcp, tls")
	}
	for _, f := range []struct {
		name string
		set  bool
	}{{"query", c.Query != ""}, {"url", c.URL != ""}, {"hostHeader", c.HostHeader != ""}, {"expectStatus", c.ExpectStatus != 0},
		{"json", c.JSON != nil}, {"degradedIf", c.DegradedIf != nil}, {"server", c.Server != ""}, {"name", c.Name != ""}, {"address", c.Address != ""},
		{"serverName", c.ServerName != ""}, {"warnDays", c.WarnDays != nil}} {
		if f.set && !strings.Contains(allowed, " "+f.name+" ") {
			return fmt.Errorf("%s: not valid for type %q", f.name, c.Type)
		}
	}
	switch c.Type {
	case "prometheus":
		if !validQuery(c.Query) {
			return errors.New("query: required single-line query of ≤1024 characters")
		}
	case "http":
		switch {
		case !validURL(c.URL, true):
			return errors.New("url: must be an http(s) URL without credentials or fragment, ≤512 characters")
		case c.HostHeader != "" && !hostHeader.MatchString(c.HostHeader):
			return errors.New("hostHeader: must be host[:port]")
		case c.ExpectStatus != 0 && (c.ExpectStatus < 100 || c.ExpectStatus > 599):
			return errors.New("expectStatus: must be 100–599")
		case len(c.JSON) > maxAssertions || len(c.DegradedIf) > maxAssertions:
			return fmt.Errorf("json/degradedIf: at most %d assertions each", maxAssertions)
		}
		for name, list := range map[string][]Assertion{"json": c.JSON, "degradedIf": c.DegradedIf} {
			for j := range list {
				if err := list[j].compile(); err != nil {
					return fmt.Errorf("%s[%d].%w", name, j, err)
				}
			}
		}
	case "dns":
		if !validHostPort(c.Server) {
			return errors.New("server: must be host:port")
		}
		if !validDNSName(c.Name) {
			return errors.New("name: must be a DNS name (not an IP address)")
		}
	case "tcp":
		if !validHostPort(c.Address) {
			return errors.New("address: must be host:port")
		}
	case "tls":
		switch {
		case !validHostPort(c.Address):
			return errors.New("address: must be host:port")
		case c.ServerName != "" && !validDNSName(c.ServerName):
			return errors.New("serverName: must be a DNS name (not an IP address)")
		case c.WarnDays != nil && (*c.WarnDays < 1 || *c.WarnDays > 365):
			return errors.New("warnDays: must be 1–365")
		}
	}
	return nil
}

func (a *Assertion) compile() error {
	if !fieldPath.MatchString(a.Field) {
		return errors.New("field: must be a dotted path of [A-Za-z0-9_-] segments (≤8)")
	}
	if a.Message != "" && !cleanText(a.Message, 200) {
		return errors.New("message: ≤200 characters, no control characters")
	}
	operators, raw := 0, a.Equals
	if a.Equals != nil {
		operators++
	}
	if a.NotEquals != nil {
		operators++
		raw = a.NotEquals
	}
	if a.Empty != nil {
		operators++
	}
	if operators != 1 {
		return errors.New("field: exactly one of equals, notEquals, empty is required")
	}
	if raw != nil {
		if json.Unmarshal(raw, &a.want) != nil {
			return errors.New("equals/notEquals: invalid value")
		}
		switch a.want.(type) {
		case nil, string, float64, bool:
		default:
			return errors.New("equals/notEquals: must be a string, number, boolean or null")
		}
	}
	a.path = strings.Split(a.Field, ".")
	return nil
}

// Missing fields never equal anything; values compare by JSON type and value.
func (a *Assertion) holds(doc any) bool {
	v, ok := lookupPath(doc, a.path)
	switch {
	case a.Empty != nil:
		return isEmpty(v, ok) == *a.Empty
	case a.Equals != nil:
		return ok && v == a.want // want is a scalar, so this never compares uncomparable values
	}
	return !ok || v != a.want
}

func lookupPath(doc any, path []string) (any, bool) {
	cur := doc
	for _, seg := range path {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[seg]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

func isEmpty(v any, ok bool) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return !ok
}

func cleanText(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func validQuery(q string) bool { return cleanText(q, 1024) }

func validURL(raw string, allowQuery bool) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 512 && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Hostname() != "" &&
		u.User == nil && u.Fragment == "" && !strings.Contains(raw, "#") && (allowQuery || (u.RawQuery == "" && !u.ForceQuery)) && cleanText(raw, 512)
}

func validHostPort(s string) bool {
	host, port, err := net.SplitHostPort(s)
	n, perr := strconv.Atoi(port)
	return err == nil && perr == nil && n >= 1 && n <= 65535 && len(s) <= 255 && host != "" && hostHeader.MatchString(host)
}

func validDNSName(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 || net.ParseIP(s) != nil {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// Exactly one numeric verb keeps fmt from printing %!(EXTRA) or %!v(MISSING) noise.
func validFormat(f string) bool {
	if !cleanText(f, 128) {
		return false
	}
	verbs := 0
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			continue
		}
		rest := f[i+1:]
		switch {
		case strings.HasPrefix(rest, "%"):
			i++
			continue
		case strings.HasPrefix(rest, "v"), strings.HasPrefix(rest, "f"):
			i++
		case len(rest) >= 3 && rest[0] == '.' && rest[1] >= '0' && rest[1] <= '9' && rest[2] == 'f':
			i += 3
		default:
			return false
		}
		verbs++
	}
	return verbs == 1
}

func (e EventConfig) message(v float64) string {
	msg := fmt.Sprintf(e.Format, v)
	if e.WarnAbove != nil && v >= *e.WarnAbove {
		msg += fmt.Sprintf(" (warning: at or above %g)", *e.WarnAbove)
	}
	return msg
}
