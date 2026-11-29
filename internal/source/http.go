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
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxBodyBytes caps how much of the response we read. The answer is one short word.
const maxBodyBytes = 1024

// defaultHTTPClient gives up after 10 seconds so a hung endpoint cannot stall the operator.
var defaultHTTPClient = &http.Client{Timeout: 10 * time.Second}

// HTTP reads the switch with a GET request.
//
// The endpoint must answer with status 200 and a plain-text body of "on",
// "off" or "auto". Upper/lower case and surrounding whitespace are ignored.
type HTTP struct {
	// URL to request.
	URL string
	// Token, when not empty, is sent as "Authorization: Bearer <token>".
	Token string
	// Client is the HTTP client to use. Leave nil for a sensible default.
	Client *http.Client
}

// Fetch implements Source.
func (h *HTTP) Fetch(ctx context.Context) (Value, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL, nil)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if h.Token != "" {
		req.Header.Set("Authorization", "Bearer "+h.Token)
	}

	httpClient := h.Client
	if httpClient == nil {
		httpClient = defaultHTTPClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("endpoint answered with status %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return "", fmt.Errorf("could not read response: %w", err)
	}

	switch value := Value(strings.ToLower(strings.TrimSpace(string(body)))); value {
	case On, Off, Auto:
		return value, nil
	default:
		// The body is deliberately left out of the error: it ends up in the
		// object's status, and the endpoint could be something private.
		return "", fmt.Errorf("endpoint answered with an unexpected body, want on, off or auto")
	}
}
