package glance

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestAppForPageContent(t *testing.T, baseURL string, requiresAuth bool) *application {
	t.Helper()

	cfg := &config{
		Pages: []page{
			{
				Title: "AWS Bench",
				Slug:  "aws-bench",
			},
		},
	}
	cfg.Server.BaseURL = baseURL
	if requiresAuth {
		secret, err := makeAuthSecretKey(AUTH_SECRET_KEY_LENGTH)
		if err != nil {
			t.Fatalf("makeAuthSecretKey: %v", err)
		}
		cfg.Auth.SecretKey = secret
		cfg.Auth.Users = map[string]*user{
			"admin": {Password: "secret123"},
		}
	}

	app, err := newApplication(cfg)
	if err != nil {
		t.Fatalf("newApplication: %v", err)
	}
	return app
}

func TestHandlePageRequestSetsNoStore(t *testing.T) {
	app := newTestAppForPageContent(t, "", false)

	req := httptest.NewRequest(http.MethodGet, "/aws-bench", nil)
	req.SetPathValue("page", "aws-bench")
	rec := httptest.NewRecorder()

	app.handlePageRequest(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", got)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("expected text/html Content-Type, got %q", got)
	}
}

func TestHandlePageContentRequestRedirectsDirectBrowserNavigation(t *testing.T) {
	tests := []struct {
		name         string
		baseURL      string
		target       string
		headers      map[string]string
		wantLocation string
	}{
		{
			name:    "Sec-Fetch-Mode navigate",
			target:  "/api/pages/aws-bench/content/",
			headers: map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"},
			wantLocation: "/aws-bench",
		},
		{
			name:    "Sec-Fetch-Dest document with query and baseURL",
			baseURL: "/lab",
			target:  "/api/pages/aws-bench/content/?theme=nord",
			headers: map[string]string{"Sec-Fetch-Dest": "document"},
			wantLocation: "/lab/aws-bench?theme=nord",
		},
		{
			name:    "Legacy browser Accept text/html without Sec-Fetch headers",
			target:  "/api/pages/aws-bench/content/",
			headers: map[string]string{"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"},
			wantLocation: "/aws-bench",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app := newTestAppForPageContent(t, tc.baseURL, false)
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.SetPathValue("page", "aws-bench")
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()

			app.handlePageContentRequest(rec, req)

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("expected 303 redirect, got %d (body: %s)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Location"); got != tc.wantLocation {
				t.Fatalf("expected Location %q, got %q", tc.wantLocation, got)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("expected Cache-Control: no-store, got %q", got)
			}
		})
	}
}

func TestHandlePageContentRequestServesFragmentForFetchAndAPI(t *testing.T) {
	app := newTestAppForPageContent(t, "", false)

	tests := []struct {
		name    string
		headers map[string]string
	}{
		{
			name:    "New page.js fetch with custom header",
			headers: map[string]string{"X-Glance-Page-Content": "1", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Accept": "*/*"},
		},
		{
			name:    "Cached older page.js fetch without custom header",
			headers: map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Accept": "*/*"},
		},
		{
			name:    "Plain API/curl client",
			headers: map[string]string{"Accept": "*/*"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/pages/aws-bench/content/", nil)
			req.SetPathValue("page", "aws-bench")
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()

			app.handlePageContentRequest(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", rec.Code)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("expected Cache-Control: no-store, got %q", got)
			}
			if !strings.Contains(rec.Body.String(), "page-columns") {
				t.Fatalf("expected page-columns fragment, got %q", rec.Body.String())
			}
		})
	}
}

func TestHandlePageContentRequestDirectNavigationRequiresAuth(t *testing.T) {
	app := newTestAppForPageContent(t, "", true)

	req := httptest.NewRequest(http.MethodGet, "/api/pages/nonexistent/content/", nil)
	req.SetPathValue("page", "nonexistent")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	rec := httptest.NewRecorder()

	app.handlePageContentRequest(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to login, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/login" {
		t.Fatalf("expected Location /login, got %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", got)
	}
}

func TestHandlePageContentRequestDirectNavigationNotFound(t *testing.T) {
	app := newTestAppForPageContent(t, "", false)

	req := httptest.NewRequest(http.MethodGet, "/api/pages/missing/content/", nil)
	req.SetPathValue("page", "missing")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	rec := httptest.NewRecorder()

	app.handlePageContentRequest(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}
