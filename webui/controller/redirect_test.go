package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
)

// TestStatusCodes verifies that redirects and errors reach the browser through
// the whole handler, which adds the HTML header.
func TestStatusCodes(t *testing.T) {
	cg := &ControllerGroup{I2PTunnels: []Controller{{Config: &Config{
		I2PTunnel: &mockTunnel{name: "my-tunnel", status: i2ptunnel.I2PTunnelStatusStopped},
	}}}}

	tests := []struct {
		name, method, path, body string
		status                   int
		location                 string
	}{
		{"page", http.MethodGet, "/my-tunnel/control", "", http.StatusOK, ""},
		{"start", http.MethodPost, "/my-tunnel/control", "action=Start", http.StatusSeeOther, "/my-tunnel/control"},
		{"unknown action", http.MethodPost, "/my-tunnel/control", "action=Fly", http.StatusBadRequest, ""},
		{"unknown tunnel", http.MethodGet, "/other/control", "", http.StatusFound, "/home"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			cg.ServeHTTP(w, req)

			if w.Code != tt.status || w.Header().Get("Location") != tt.location {
				t.Errorf("got %d to %q, want %d to %q", w.Code, w.Header().Get("Location"), tt.status, tt.location)
			}
			if tt.location == "" && !strings.HasPrefix(w.Body.String(), "<!DOCTYPE html>") {
				t.Error("the page has no HTML header")
			}
		})
	}
}
