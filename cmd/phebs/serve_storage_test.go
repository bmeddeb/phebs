package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
)

type livenessStore struct {
	serveStore
	probes int
	err    error
}

func (s *livenessStore) Probe(context.Context) error {
	s.probes++
	return s.err
}

func TestSurrealLivenessDuringStoreOutage(t *testing.T) {
	st := &livenessStore{err: errors.New("child restarting")}
	deps := &serveDeps{ctx: t.Context(), cfg: &config.Config{}, st: st}
	handler := deps.admitStoreRequests(api.New(api.Options{Version: "test"}))
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		return w
	}
	health := get("/api/health")
	var body struct {
		Status string `json:"status"`
	}
	if health.Code != http.StatusOK || json.Unmarshal(health.Body.Bytes(), &body) != nil || body.Status != "ok" || st.probes != 0 {
		t.Errorf("liveness during outage: status=%d body=%q probes=%d", health.Code, health.Body.String(), st.probes)
	}
	if w := get("/readyz"); w.Code != http.StatusServiceUnavailable || st.probes != 1 {
		t.Errorf("readiness during outage: status=%d probes=%d", w.Code, st.probes)
	}
	st.err = nil
	if w := get("/readyz"); w.Code != http.StatusOK || w.Body.Len() != 0 || st.probes != 2 {
		t.Errorf("readiness after recovery: status=%d body=%q probes=%d", w.Code, w.Body.String(), st.probes)
	}
}
