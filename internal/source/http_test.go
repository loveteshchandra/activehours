/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/
package source

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// serve starts a throwaway HTTP server that always answers the same way.
func serve(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPFetchReadsTheValue(t *testing.T) {
	tests := []struct {
		body string
		want Value
	}{
		{"on", On},
		{"off", Off},
		{"auto", Auto},
		{"ON", On},
		{"  Off\n", Off},
	}
	for _, tc := range tests {
		t.Run(tc.body, func(t *testing.T) {
			src := &HTTP{URL: serve(t, http.StatusOK, tc.body).URL}
			got, err := src.Fetch(context.Background())
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHTTPFetchRejectsBadAnswers(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"server error", http.StatusInternalServerError, "on"},
		{"not found", http.StatusNotFound, "on"},
		{"unknown word", http.StatusOK, "maybe"},
		{"empty body", http.StatusOK, ""},
		{"json instead of plain text", http.StatusOK, `{"state":"on"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := &HTTP{URL: serve(t, tc.status, tc.body).URL}
			if _, err := src.Fetch(context.Background()); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func TestHTTPFetchDoesNotLeakTheBodyIntoTheError(t *testing.T) {
	src := &HTTP{URL: serve(t, http.StatusOK, "top-secret-internal-data").URL}
	_, err := src.Fetch(context.Background())
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "top-secret") {
		t.Errorf("error contains the response body: %v", err)
	}
}

func TestHTTPFetchSendsTheToken(t *testing.T) {
	var gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("on"))
	}))
	t.Cleanup(srv.Close)

	if _, err := (&HTTP{URL: srv.URL, Token: "s3cret"}).Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotHeader != "Bearer s3cret" {
		t.Errorf("Authorization header = %q, want %q", gotHeader, "Bearer s3cret")
	}

	if _, err := (&HTTP{URL: srv.URL}).Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotHeader != "" {
		t.Errorf("Authorization header = %q, want none when no token is set", gotHeader)
	}
}

func TestHTTPFetchFailsWhenTheEndpointIsDown(t *testing.T) {
	srv := serve(t, http.StatusOK, "on")
	url := srv.URL
	srv.Close()

	if _, err := (&HTTP{URL: url}).Fetch(context.Background()); err == nil {
		t.Error("want an error when nothing is listening")
	}
}

func TestHTTPFetchGivesUpOnASlowEndpoint(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		<-release
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	src := &HTTP{URL: srv.URL, Client: &http.Client{Timeout: 50 * time.Millisecond}}
	if _, err := src.Fetch(context.Background()); err == nil {
		t.Error("want a timeout error")
	}
}
