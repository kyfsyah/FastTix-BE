package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type SupabaseStorageConfig struct {
	URL            string
	ServiceRoleKey string
}

var storageHTTPClient = &http.Client{
	Timeout: 30 * time.Second,
}

// LoadSupabaseStorageConfig membaca dan memvalidasi konfigurasi Supabase Storage dari environment variables.
func LoadSupabaseStorageConfig() (*SupabaseStorageConfig, error) {
	rawURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SUPABASE_URL")), "/")
	serviceRoleKey := strings.TrimSpace(os.Getenv("SUPABASE_SERVICE_ROLE_KEY"))

	var missing []string
	if rawURL == "" {
		missing = append(missing, "SUPABASE_URL")
	}
	if serviceRoleKey == "" {
		missing = append(missing, "SUPABASE_SERVICE_ROLE_KEY")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("konfigurasi Supabase Storage belum lengkap: %s wajib diatur", strings.Join(missing, ", "))
	}

	lowerURL := strings.ToLower(rawURL)
	if !strings.HasPrefix(lowerURL, "http://") && !strings.HasPrefix(lowerURL, "https://") {
		return nil, errors.New("SUPABASE_URL harus diawali http:// atau https://")
	}

	return &SupabaseStorageConfig{
		URL:            rawURL,
		ServiceRoleKey: serviceRoleKey,
	}, nil
}

// UploadToSupabaseStorage mengunggah file byte ke bucket Supabase Storage dan mengembalikan URL publiknya.
func UploadToSupabaseStorage(ctx context.Context, bucket, fileName, contentType string, data []byte) (string, error) {
	cfg, err := LoadSupabaseStorageConfig()
	if err != nil {
		return "", err
	}

	cleanBucket := strings.Trim(strings.TrimSpace(bucket), "/")
	cleanFileName := strings.TrimLeft(strings.TrimSpace(fileName), "/")
	if cleanBucket == "" || cleanFileName == "" {
		return "", errors.New("bucket dan nama file upload wajib diisi")
	}

	uploadURL := fmt.Sprintf(
		"%s/storage/v1/object/%s/%s",
		cfg.URL,
		url.PathEscape(cleanBucket),
		url.PathEscape(cleanFileName),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(data))
	if err != nil {
		return "", errors.New("gagal menyiapkan permintaan upload ke Supabase Storage")
	}
	req.Header.Set("Authorization", "Bearer "+cfg.ServiceRoleKey)
	req.Header.Set("apikey", cfg.ServiceRoleKey)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("x-upsert", "false")

	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("gagal menghubungi layanan Supabase Storage: %v", err)
	}
	defer resp.Body.Close()
	respBodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		safeBody := strings.TrimSpace(string(respBodyBytes))
		if cfg.ServiceRoleKey != "" {
			safeBody = strings.ReplaceAll(safeBody, cfg.ServiceRoleKey, "[REDACTED]")
		}
		if safeBody != "" {
			return "", fmt.Errorf("gagal mengunggah file ke Supabase Storage (status %d): %s", resp.StatusCode, safeBody)
		}
		return "", fmt.Errorf("gagal mengunggah file ke Supabase Storage (status %d)", resp.StatusCode)
	}

	publicURL := fmt.Sprintf(
		"%s/storage/v1/object/public/%s/%s",
		cfg.URL,
		url.PathEscape(cleanBucket),
		url.PathEscape(cleanFileName),
	)
	return publicURL, nil
}
