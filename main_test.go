package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

const testToken = "test-only-not-a-real-secret-0123456789"

func request(a *API, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	return w
}
func TestAuthenticationAndErrors(t *testing.T) {
	for _, tc := range []struct {
		method, path, token string
		status              int
	}{
		{"GET", "/healthz", "", 200}, {"GET", "/api/v1/services", "", 401},
		{"GET", "/api/v1/services", "incorrect", 401}, {"GET", "/api/v1/services", testToken, 200},
		{"POST", "/api/v1/services", testToken, 405}, {"GET", "/api/v1/services/missing", testToken, 404},
		{"GET", "/api/v1/services?limit=0", testToken, 400}, {"GET", "/api/v1/services?limit=101", testToken, 400},
		{"GET", "/api/v1/services?limit=1", testToken, 422}, {"GET", "/api/v1/services?limit=3", testToken, 200},
		{"GET", "/api/v1/services?limit=3&limit=4", testToken, 400}, {"GET", "/api/v1/services?x=1", testToken, 400},
		{"GET", "/api/v1/services/nas?limit=1", testToken, 400},
	} {
		t.Run(tc.method+tc.path+tc.token, func(t *testing.T) {
			w := request(newAPI(testToken, MockProvider{}), tc.method, tc.path, tc.token)
			if w.Code != tc.status {
				t.Fatalf("got %d want %d", w.Code, tc.status)
			}
			if !json.Valid(w.Body.Bytes()) {
				t.Fatal("non-JSON response")
			}
		})
	}
	a := newAPI("replacement-token-for-revocation-test", MockProvider{})
	if request(a, "GET", "/api/v1/services", testToken).Code != 401 {
		t.Fatal("old token still works")
	}
}
func TestRateLimitAndReset(t *testing.T) {
	a := newAPI(testToken, MockProvider{})
	now := time.Now()
	a.now = func() time.Time { return now }
	for range 120 {
		if request(a, "GET", "/healthz", "").Code != 200 {
			t.Fatal("early limit")
		}
	}
	if request(a, "GET", "/healthz", "").Code != 429 {
		t.Fatal("missing limit")
	}
	now = now.Add(time.Minute)
	if request(a, "GET", "/healthz", "").Code != 200 {
		t.Fatal("not reset")
	}
}

type failingProvider struct{}

func (failingProvider) Snapshot(context.Context) (Snapshot, error) {
	return Snapshot{}, errors.New("private connector error")
}
func TestProviderFailure(t *testing.T) {
	w := request(newAPI(testToken, failingProvider{}), "GET", "/api/v1/services", testToken)
	if w.Code != 503 || w.Body.String() != `{"error":"provider_unavailable"}` {
		t.Fatal(w.Body.String())
	}
}
func TestRulesAndReproducibility(t *testing.T) {
	a := newAPI(testToken, MockProvider{})
	first := request(a, "GET", "/api/v1/services", testToken).Body.Bytes()
	second := request(a, "GET", "/api/v1/services", testToken).Body.Bytes()
	if string(first) != string(second) {
		t.Fatal("mock changed")
	}
	var snapshot Snapshot
	if err := json.Unmarshal(first, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Source != "simulated" || len(snapshot.Services[0].Alerts) != 1 || len(snapshot.Services[1].Alerts) != 0 || len(snapshot.Services[2].Alerts) != 1 {
		t.Fatal("rules")
	}
	for _, value := range []float64{84.99, 85, 100} {
		s := Service{ID: "test", Status: "healthy", Metrics: Metrics{Disk: &value}}
		applyRules(&s)
		if (len(s.Alerts) > 0) != (value >= 85) {
			t.Fatal("threshold")
		}
	}
	detail := request(a, "GET", "/api/v1/services/nas", testToken)
	var single Snapshot
	_ = json.Unmarshal(detail.Body.Bytes(), &single)
	if len(single.Services) != 1 || single.Services[0].ID != "nas" {
		t.Fatal("detail mapping")
	}
}
func TestNilMetricIsNullAndSilent(t *testing.T) {
	s := Service{ID: "test", Name: "Test", Host: "lab", Status: "healthy", UpdatedAt: time.Now()}
	applyRules(&s)
	data, _ := json.Marshal(s.Metrics)
	if string(data) != `{"cpu":null,"ram":null,"disk":null}` || len(s.Alerts) != 0 || s.Status != "healthy" {
		t.Fatal(string(data))
	}
	snap := Snapshot{Source: "live", ObservedAt: time.Now(), Services: []Service{s}}
	if validateSnapshot(snap) != nil {
		t.Fatal("nil metric rejected")
	}
	for _, bad := range []float64{-0.1, 100.1, math.NaN(), math.Inf(1)} {
		snap.Services[0].Metrics.CPU = &bad
		if validateSnapshot(snap) == nil {
			t.Fatal("accepted", bad)
		}
	}
}

// Validate actual wire responses against the shipped OpenAPI schema subset.
// Fails closed on unknown schema types; no second hand-written model of the contract.
func checkSchema(t *testing.T, root map[string]any, schema map[string]any, value any) {
	t.Helper()
	if ref, ok := schema["$ref"].(string); ok {
		const prefix = "#/components/schemas/"
		schemas := root["components"].(map[string]any)["schemas"].(map[string]any)
		checkSchema(t, root, schemas[ref[len(prefix):]].(map[string]any), value)
		return
	}
	if value == nil && schema["nullable"] == true {
		return
	}
	switch schema["type"] {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			t.Fatal("expected object")
		}
		props := schema["properties"].(map[string]any)
		for _, key := range schema["required"].([]any) {
			if _, ok := obj[key.(string)]; !ok {
				t.Fatalf("missing %s", key)
			}
		}
		for key, v := range obj {
			p, ok := props[key]
			if !ok {
				t.Fatalf("unexpected %s", key)
			}
			checkSchema(t, root, p.(map[string]any), v)
		}
	case "array":
		values, ok := value.([]any)
		if !ok {
			t.Fatal("expected array")
		}
		if max, ok := schema["maxItems"].(float64); ok && len(values) > int(max) {
			t.Fatal("too many items")
		}
		for _, v := range values {
			checkSchema(t, root, schema["items"].(map[string]any), v)
		}
	case "string":
		s, ok := value.(string)
		if !ok {
			t.Fatal("expected string")
		}
		if schema["format"] == "date-time" {
			if _, err := time.Parse(time.RFC3339, s); err != nil {
				t.Fatal(err)
			}
		}
		if enums, ok := schema["enum"].([]any); ok {
			found := false
			for _, e := range enums {
				found = found || e == s
			}
			if !found {
				t.Fatal("invalid enum")
			}
		}
	case "number":
		n, ok := value.(float64)
		if !ok {
			t.Fatal("expected number")
		}
		if n < schema["minimum"].(float64) || n > schema["maximum"].(float64) {
			t.Fatal("out of range")
		}
	default:
		t.Fatalf("unsupported schema %v", schema)
	}
}
func TestOpenAPIContract(t *testing.T) {
	raw, err := os.ReadFile("docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/services", "/api/v1/services/nas"} {
		route := path
		if path != "/api/v1/services" {
			route = "/api/v1/services/{id}"
		}
		schema := spec["paths"].(map[string]any)[route].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		var value any
		w := request(newAPI(testToken, MockProvider{}), "GET", path, testToken)
		if err = json.Unmarshal(w.Body.Bytes(), &value); err != nil {
			t.Fatal(err)
		}
		checkSchema(t, spec, schema, value)
	}
}
