package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Nil means "not observed" and serialises as JSON null; never report 0 for unknown.
type Metrics struct {
	CPU  *float64 `json:"cpu"`
	RAM  *float64 `json:"ram"`
	Disk *float64 `json:"disk"`
}

func percent(v float64) *float64 { return &v }

type Alert struct {
	ID      string `json:"id"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}
type Event struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Message string    `json:"message"`
}
type Service struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Host      string    `json:"host"`
	Status    string    `json:"status"`
	Metrics   Metrics   `json:"metrics"`
	UpdatedAt time.Time `json:"updatedAt"`
	Alerts    []Alert   `json:"alerts"`
	Events    []Event   `json:"events"`
}
type Snapshot struct {
	Source     string    `json:"source"`
	ObservedAt time.Time `json:"observedAt"`
	Services   []Service `json:"services"`
}

// Providers only collect observations. Rules remain deterministic and server-owned.
type Provider interface {
	Snapshot(context.Context) (Snapshot, error)
}
type MockProvider struct{}

func (MockProvider) Snapshot(ctx context.Context) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	stamp := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	return Snapshot{Source: "simulated", ObservedAt: stamp, Services: []Service{
		{ID: "nas", Name: "Storage", Host: "lab-storage", Status: "degraded", Metrics: Metrics{percent(22), percent(64), percent(91)}, UpdatedAt: stamp, Events: []Event{{"nas-1", stamp, "Data volume usage reached 91%."}}},
		{ID: "dns", Name: "Private DNS", Host: "lab-edge", Status: "healthy", Metrics: Metrics{percent(8), percent(21), percent(35)}, UpdatedAt: stamp, Events: []Event{{"dns-1", stamp, "The DNS check answered correctly."}}},
		{ID: "registry", Name: "Image registry", Host: "lab-compute", Status: "down", Metrics: Metrics{percent(0), percent(42), percent(58)}, UpdatedAt: stamp, Events: []Event{{"registry-1", stamp, "HTTP probe failed: timeout."}}},
	}}, nil
}
func applyRules(s *Service) {
	s.Alerts = []Alert{}
	if s.Metrics.Disk != nil && *s.Metrics.Disk >= 85 {
		s.Alerts = append(s.Alerts, Alert{s.ID + "-disk", "disk_percent_gte_85", "Disk usage at or above the 85% threshold."})
	}
	if s.Metrics.CPU != nil && *s.Metrics.CPU >= 90 {
		s.Alerts = append(s.Alerts, Alert{s.ID + "-cpu", "cpu_percent_gte_90", "CPU usage at or above the 90% threshold."})
	}
	if s.Metrics.RAM != nil && *s.Metrics.RAM >= 90 {
		s.Alerts = append(s.Alerts, Alert{s.ID + "-ram", "ram_percent_gte_90", "RAM usage at or above the 90% threshold."})
	}
	if s.Status == "down" {
		s.Alerts = append(s.Alerts, Alert{s.ID + "-down", "service_down", "The service did not respond to its probe."})
	}
	if s.Status == "healthy" && len(s.Alerts) > 0 {
		s.Status = "degraded"
	}
}

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Reject invalid connector output rather than presenting fabricated or unbounded data.
func validateSnapshot(s Snapshot) error {
	if (s.Source != "simulated" && s.Source != "live") || s.ObservedAt.IsZero() || len(s.Services) > 100 {
		return errors.New("invalid snapshot")
	}
	seen := map[string]bool{}
	for _, v := range s.Services {
		if !identifier.MatchString(v.ID) || seen[v.ID] || v.UpdatedAt.IsZero() || len(v.Name) == 0 || len(v.Name) > 128 || len(v.Host) == 0 || len(v.Host) > 128 || len(v.Events) > 20 {
			return errors.New("invalid service")
		}
		seen[v.ID] = true
		if v.Status != "healthy" && v.Status != "degraded" && v.Status != "down" && v.Status != "unknown" {
			return errors.New("invalid status")
		}
		for _, n := range []*float64{v.Metrics.CPU, v.Metrics.RAM, v.Metrics.Disk} {
			if n != nil && !(*n >= 0 && *n <= 100) { // also rejects NaN and ±Inf
				return errors.New("invalid metric")
			}
		}
		ids := map[string]bool{}
		for _, e := range v.Events {
			if !identifier.MatchString(e.ID) || ids[e.ID] || e.Time.IsZero() || len(e.Message) > 512 {
				return errors.New("invalid event")
			}
			ids[e.ID] = true
		}
	}
	return nil
}

type API struct {
	provider Provider
	token    [32]byte
	mu       sync.Mutex
	window   time.Time
	count    int
	now      func() time.Time
}

func newAPI(token string, provider Provider) *API {
	return &API{provider: provider, token: sha256.Sum256([]byte(token)), now: time.Now}
}
func writeJSON(w http.ResponseWriter, code int, value any) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > 256*1024 {
		code = 500
		data = []byte(`{"error":"invalid_response"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = w.Write(data)
}
func fail(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]string{"error": message})
}
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A bounded, global budget is sufficient for one user and doesn't trust proxy headers.
	a.mu.Lock()
	now := a.now()
	if now.Sub(a.window) >= time.Minute {
		a.window = now
		a.count = 0
	}
	a.count++
	allowed := a.count <= 120
	a.mu.Unlock()
	if !allowed {
		w.Header().Set("Retry-After", "60")
		fail(w, 429, "rate_limited")
		return
	}
	if len(r.URL.RequestURI()) > 2048 {
		fail(w, 414, "uri_too_long")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		fail(w, 405, "method_not_allowed")
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		fail(w, 413, "body_not_allowed")
		return
	}
	if r.URL.Path == "/healthz" {
		if r.URL.RawQuery != "" {
			fail(w, 400, "invalid_query")
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	auth := r.Header.Get("Authorization")
	candidate := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
	if len(auth) > 512 || !strings.HasPrefix(auth, "Bearer ") || subtle.ConstantTimeCompare(candidate[:], a.token[:]) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, 401, "unauthorized")
		return
	}
	isList := r.URL.Path == "/api/v1/services"
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/services/")
	if !isList && (!strings.HasPrefix(r.URL.Path, "/api/v1/services/") || !identifier.MatchString(id)) {
		fail(w, 404, "not_found")
		return
	}
	query, err := parseLimit(r, isList)
	if err != nil {
		fail(w, 400, "invalid_query")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	snapshot, err := a.provider.Snapshot(ctx)
	if err != nil || ctx.Err() != nil {
		fail(w, 503, "provider_unavailable")
		return
	}
	if validateSnapshot(snapshot) != nil {
		fail(w, 502, "invalid_provider_data")
		return
	}
	if snapshot.Services == nil {
		snapshot.Services = []Service{}
	}
	for i := range snapshot.Services {
		applyRules(&snapshot.Services[i])
		if snapshot.Services[i].Events == nil {
			snapshot.Services[i].Events = []Event{}
		}
	}
	if !isList {
		for _, service := range snapshot.Services {
			if service.ID == id {
				snapshot.Services = []Service{service}
				writeJSON(w, 200, snapshot)
				return
			}
		}
		fail(w, 404, "not_found")
		return
	}
	// Never silently truncate the inventory: clients must raise the explicit bound.
	if len(snapshot.Services) > query {
		fail(w, 422, "limit_too_small")
		return
	}
	writeJSON(w, 200, snapshot)
}
func parseLimit(r *http.Request, list bool) (int, error) {
	values, err := netQuery(r.URL.RawQuery)
	if err != nil {
		return 0, err
	}
	limit := 100
	for key, vals := range values {
		if !list || key != "limit" || len(vals) != 1 {
			return 0, errors.New("query")
		}
		limit, err = strconv.Atoi(vals[0])
		if err != nil || limit < 1 || limit > 100 {
			return 0, errors.New("limit")
		}
	}
	return limit, nil
}

// Set at build time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

func validToken(token string) bool {
	return len(token) >= 32 && len(token) <= 256 && !strings.ContainsAny(token, " \t\r\n")
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "pair" {
		os.Exit(runPair(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	}
	token := os.Getenv("HOMELAB_TOKEN")
	if !validToken(token) {
		log.Fatal("HOMELAB_TOKEN must contain 32–256 non-whitespace characters")
	}
	addr := os.Getenv("HOMELAB_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	var provider Provider = MockProvider{}
	switch name := os.Getenv("HOMELAB_PROVIDER"); name {
	case "", "simulated":
	case "live":
		live, err := liveProviderFromEnv()
		if err != nil {
			log.Fatal("live provider configuration is invalid: ", err)
		}
		provider = live
	default:
		log.Fatal("HOMELAB_PROVIDER must be \"simulated\" or \"live\"")
	}
	server := &http.Server{Addr: addr, Handler: newAPI(token, provider), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 8 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if live, ok := provider.(*LiveProvider); ok {
		log.Printf("homelab API %s started; provider=live services=%d", version, len(live.cfg.Services))
	} else {
		log.Printf("homelab API %s started; provider=simulated", version)
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("HTTP server stopped unexpectedly")
	}
}
