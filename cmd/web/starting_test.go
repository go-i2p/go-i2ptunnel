package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestStartingHandler verifies that there is an answer while the tunnels load,
// and that the console takes over after that.
func TestStartingHandler(t *testing.T) {
	handler := &startingHandler{}
	server := httptest.NewServer(handler)
	defer server.Close()
	get := func() (int, string) {
		resp, err := http.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	status, body := get()
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `http-equiv="refresh"`) {
		t.Errorf("before the console is ready: got %d %q", status, body)
	}

	handler.Ready(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "console")
	}))
	if status, body = get(); status != http.StatusOK || body != "console" {
		t.Errorf("after the console is ready: got %d %q", status, body)
	}
}
