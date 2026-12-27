package controller

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startTunnel reports on started when it is started, and then blocks like the
// tunnels with an accept loop do.
type startTunnel struct {
	mockTunnel
	started chan string
}

func (s *startTunnel) Start() error {
	s.started <- s.name
	select {}
}

// TestStartOnLoad verifies that only the tunnels with startOnLoad start, and
// that StartOnLoad does not wait for them.
func TestStartOnLoad(t *testing.T) {
	started := make(chan string, 3)
	cg := &ControllerGroup{}
	for name, startOnLoad := range map[string]bool{"first": true, "manual": false, "second": true} {
		tunnel := &startTunnel{mockTunnel: mockTunnel{name: name}, started: started}
		cg.I2PTunnels = append(cg.I2PTunnels, Controller{&Config{I2PTunnel: tunnel, startOnLoad: startOnLoad}})
	}

	cg.StartOnLoad()

	names := make(map[string]bool)
	for range 2 {
		select {
		case name := <-started:
			names[name] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("Expected 2 tunnels to start, got %v", names)
		}
	}
	if !names["first"] || !names["second"] {
		t.Errorf("Expected the tunnels first and second to start, got %v", names)
	}
	select {
	case name := <-started:
		t.Errorf("Tunnel %s started without startOnLoad", name)
	case <-time.After(50 * time.Millisecond):
	}
}

// TestStartOnLoadFromFile verifies that startOnLoad is read from all config formats.
func TestStartOnLoadFromFile(t *testing.T) {
	const yamlConfig = "tunnels:\n  proxy:\n    name: proxy\n    type: httpclient\n    interface: 127.0.0.1\n    port: 4444\n"
	const propConfig = "name=proxy\ntype=httpclient\ninterface=127.0.0.1\nlistenPort=4444\n"
	tests := []struct {
		name, file, content string
		want                bool
	}{
		{"not set", "proxy.yaml", yamlConfig, false},
		{"yaml true", "proxy.yaml", yamlConfig + "    options:\n      startOnLoad: true\n", true},
		{"yaml string", "proxy.yaml", yamlConfig + "    options:\n      startOnLoad: \"true\"\n", true},
		{"yaml false", "proxy.yaml", yamlConfig + "    options:\n      startOnLoad: false\n", false},
		{"properties true", "proxy.properties", propConfig + "startOnLoad=true\n", true},
		{"properties false", "proxy.properties", propConfig + "startOnLoad=false\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tt.file)
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatalf("Failed to write config file: %v", err)
			}
			got, err := readStartOnLoad(path)
			if err != nil {
				t.Fatalf("readStartOnLoad failed: %v", err)
			}
			if got != tt.want {
				t.Errorf("startOnLoad = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestStartOnLoadSaved verifies that the config page changes startOnLoad in the
// file, and that a form without the field leaves it alone.
func TestStartOnLoadSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.yaml")
	config := &Config{
		I2PTunnel:  &mockTunnel{name: "saved", id: "saved", kind: "httpclient", options: map[string]string{}},
		configPath: path,
	}

	for _, step := range []struct {
		value string
		want  bool
	}{{"true", true}, {"", true}, {"false", false}, {"", false}} {
		form := url.Values{"port": {"4444"}}
		if step.value != "" {
			form.Set("startOnLoad", step.value)
		}
		req := httptest.NewRequest(http.MethodPost, "/saved/config", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		config.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("Expected status 303, got %d: %s", w.Code, w.Body.String())
		}

		got, err := readStartOnLoad(path)
		if err != nil {
			t.Fatalf("readStartOnLoad failed after saving: %v", err)
		}
		if got != step.want {
			t.Errorf("After saving %q: startOnLoad = %v, want %v", step.value, got, step.want)
		}

		w = httptest.NewRecorder()
		config.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/saved/config", nil))
		if got := strings.Contains(w.Body.String(), `<option value="true" selected>Yes</option>`); got != step.want {
			t.Errorf("After saving %q: page shows Yes = %v, want %v", step.value, got, step.want)
		}
	}
}

// TestNewTunnelStartOnLoad verifies that a new tunnel keeps the choice.
func TestNewTunnelStartOnLoad(t *testing.T) {
	for value, want := range map[string]bool{"true": true, "false": false} {
		form := url.Values{"port": {"4444"}, "startOnLoad": {value}}
		req := httptest.NewRequest(http.MethodPost, "/new", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		path := filepath.Join(t.TempDir(), "new.yaml")
		if err := writeTunnelConfigYAML(req, "new", "httpclient", path); err != nil {
			t.Fatalf("writeTunnelConfigYAML failed: %v", err)
		}
		got, err := readStartOnLoad(path)
		if err != nil {
			t.Fatalf("readStartOnLoad failed: %v", err)
		}
		if got != want {
			t.Errorf("startOnLoad = %v after choosing %q", got, value)
		}
	}
}
