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

	t.Run("uploads nested folder path without escaping slash and rejects path traversal", func(t *testing.T) {
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"Key":"venues/indonesia-arena/seating-plan.png"}`))
		}))
		defer srv.Close()

		t.Setenv("SUPABASE_URL", srv.URL)
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "secret-service-role-key")

		publicURL, err := UploadToSupabaseStorage(context.Background(), "venues", "indonesia-arena/seating-plan.png", "image/png", []byte("png"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotPath != "/storage/v1/object/venues/indonesia-arena/seating-plan.png" {
			t.Errorf("unexpected nested request path: %q", gotPath)
		}
		if publicURL != srv.URL+"/storage/v1/object/public/venues/indonesia-arena/seating-plan.png" {
			t.Errorf("unexpected nested public URL: %q", publicURL)
		}

		for _, badPath := range []string{"../secret.jpg", "user-1/../other/a.jpg", `a\b.jpg`, ""} {
			if _, err := UploadToSupabaseStorage(context.Background(), "venues", badPath, "image/png", []byte("x")); err == nil {
				t.Errorf("expected path traversal/invalid path error for %q", badPath)
			}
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

func TestDeleteFromSupabaseStorageAndPathExtraction(t *testing.T) {
	t.Run("deletes object cleanly, maps 404 to ErrStorageObjectNotFound, and never leaks secrets", func(t *testing.T) {
		var gotMethod, gotPath string
		var respStatus int = http.StatusOK
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			w.WriteHeader(respStatus)
		}))
		defer srv.Close()

		t.Setenv("SUPABASE_URL", srv.URL)
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "secret-delete-key")

		if err := DeleteFromSupabaseStorage(context.Background(), "avatars", "user-1/profile-old.jpg"); err != nil {
			t.Fatalf("unexpected delete error: %v", err)
		}
		if gotMethod != http.MethodDelete || gotPath != "/storage/v1/object/avatars/user-1/profile-old.jpg" {
			t.Errorf("unexpected delete request: %s %s", gotMethod, gotPath)
		}

		respStatus = http.StatusNotFound
		if err := DeleteFromSupabaseStorage(context.Background(), "avatars", "user-1/missing.jpg"); err != ErrStorageObjectNotFound {
			t.Errorf("expected ErrStorageObjectNotFound on 404, got %v", err)
		}

		respStatus = http.StatusInternalServerError
		err500 := DeleteFromSupabaseStorage(context.Background(), "avatars", "user-1/err.jpg")
		if err500 == nil || strings.Contains(err500.Error(), "secret-delete-key") {
			t.Errorf("expected safe error without secret leak, got %v", err500)
		}
	})

	t.Run("ExtractSupabaseObjectPathFromPublicURL validates host, bucket, and traversal", func(t *testing.T) {
		t.Setenv("SUPABASE_URL", "https://demo.supabase.co")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "dummy-key")

		p, ok := ExtractSupabaseObjectPathFromPublicURL("https://demo.supabase.co/storage/v1/object/public/venues/indonesia-arena/seating-plan.png", "venues")
		if !ok || p != "indonesia-arena/seating-plan.png" {
			t.Errorf("unexpected extract result: ok=%v path=%q", ok, p)
		}

		for _, badURL := range []string{
			"https://evil.example.com/storage/v1/object/public/venues/indonesia-arena/seating-plan.png",
			"https://demo.supabase.co/storage/v1/object/public/avatars/user-1/profile.jpg",
			"https://demo.supabase.co/storage/v1/object/public/venues/../avatars/user-1/profile.jpg",
		} {
			if _, ok := ExtractSupabaseObjectPathFromPublicURL(badURL, "venues"); ok {
				t.Errorf("expected invalid/foreign URL %q to be rejected", badURL)
			}
		}
	})
}
