package config

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoadSupabaseStorageConfig(t *testing.T) {
	t.Run("missing env vars returns error without leaking key", func(t *testing.T) {
		t.Setenv("SUPABASE_URL", "")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "")

		_, err := LoadSupabaseStorageConfig()
		if err == nil {
			t.Fatal("expected error for missing Supabase Storage env vars")
		}
		for _, k := range []string{"SUPABASE_URL", "SUPABASE_SERVICE_ROLE_KEY"} {
			if !strings.Contains(err.Error(), k) {
				t.Errorf("expected error to mention %s, got: %v", k, err)
			}
		}
	})

	t.Run("invalid URL scheme returns error", func(t *testing.T) {
		t.Setenv("SUPABASE_URL", "ftp://project.supabase.co")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "dummy-service-role-key")

		if _, err := LoadSupabaseStorageConfig(); err == nil {
			t.Fatal("expected error for invalid SUPABASE_URL scheme")
		}
	})

	t.Run("valid config parses and trims trailing slash", func(t *testing.T) {
		t.Setenv("SUPABASE_URL", "https://demo.supabase.co/")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "dummy-service-role-key")

		cfg, err := LoadSupabaseStorageConfig()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.URL != "https://demo.supabase.co" || cfg.ServiceRoleKey != "dummy-service-role-key" {
			t.Errorf("unexpected config: %+v", cfg)
		}
	})
}

func TestUploadToSupabaseStorage(t *testing.T) {
	t.Run("uploads file with service role headers and returns public URL", func(t *testing.T) {
		var gotMethod, gotPath, gotAuth, gotAPIKey, gotContentType, gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotAPIKey = r.Header.Get("apikey")
			gotContentType = r.Header.Get("Content-Type")
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"Key":"event-photos/test.jpg"}`))
		}))
		defer srv.Close()

		t.Setenv("SUPABASE_URL", srv.URL)
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "secret-service-role-key")

		publicURL, err := UploadToSupabaseStorage(context.Background(), "event-photos", "test.jpg", "image/jpeg", []byte("fake-jpeg-bytes"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotMethod != http.MethodPost || gotPath != "/storage/v1/object/event-photos/test.jpg" {
			t.Errorf("unexpected request %s %s", gotMethod, gotPath)
		}
		if gotAuth != "Bearer secret-service-role-key" || gotAPIKey != "secret-service-role-key" {
			t.Errorf("unexpected auth headers: auth=%q apikey=%q", gotAuth, gotAPIKey)
		}
		if gotContentType != "image/jpeg" || gotBody != "fake-jpeg-bytes" {
			t.Errorf("unexpected contentType=%q body=%q", gotContentType, gotBody)
		}
		expectedURL := srv.URL + "/storage/v1/object/public/event-photos/test.jpg"
		if publicURL != expectedURL {
			t.Errorf("publicURL = %q, expected %q", publicURL, expectedURL)
		}
	})

	t.Run("non-2xx response returns error without leaking service role key", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer srv.Close()

		t.Setenv("SUPABASE_URL", srv.URL)
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "secret-service-role-key")

		_, err := UploadToSupabaseStorage(context.Background(), "event-photos", "test.jpg", "image/jpeg", []byte("x"))
		if err == nil {
			t.Fatal("expected error for 400 response")
		}
		if strings.Contains(err.Error(), "secret-service-role-key") {
			t.Fatalf("error must never leak service role key: %v", err)
		}
	})
}
