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

// ErrStorageObjectNotFound menandakan objek tidak ditemukan di Supabase Storage (HTTP 404).
var ErrStorageObjectNotFound = errors.New("objek tidak ditemukan di Supabase Storage")

var storageHTTPClient = &http.Client{
	Timeout: 30 * time.Second,
}

func escapeSupabaseObjectPath(rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.Contains(trimmed, `\`) {
		return "", errors.New("path file upload tidak valid")
	}

	cleaned := strings.Trim(trimmed, "/")
	if cleaned == "" {
		return "", errors.New("path file upload tidak valid")
	}

	segments := strings.Split(cleaned, "/")
	escapedSegments := make([]string, 0, len(segments))
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("path file upload mengandung segmen tidak valid")
		}
		escapedSegments = append(escapedSegments, url.PathEscape(seg))
	}

	return strings.Join(escapedSegments, "/"), nil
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
	if cleanBucket == "" {
		return "", errors.New("bucket dan nama file upload wajib diisi")
	}
	escapedPath, err := escapeSupabaseObjectPath(fileName)
	if err != nil {
		return "", err
	}

	uploadURL := fmt.Sprintf(
		"%s/storage/v1/object/%s/%s",
		cfg.URL,
		url.PathEscape(cleanBucket),
		escapedPath,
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
		escapedPath,
	)
	return publicURL, nil
}

// DeleteFromSupabaseStorage menghapus objek dari bucket Supabase Storage.
func DeleteFromSupabaseStorage(ctx context.Context, bucket, objectPath string) error {
	cfg, err := LoadSupabaseStorageConfig()
	if err != nil {
		return err
	}

	cleanBucket := strings.Trim(strings.TrimSpace(bucket), "/")
	if cleanBucket == "" {
		return errors.New("bucket dan path objek wajib diisi")
	}
	escapedPath, err := escapeSupabaseObjectPath(objectPath)
	if err != nil {
		return err
	}

	deleteURL := fmt.Sprintf(
		"%s/storage/v1/object/%s/%s",
		cfg.URL,
		url.PathEscape(cleanBucket),
		escapedPath,
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, deleteURL, nil)
	if err != nil {
		return errors.New("gagal menyiapkan permintaan hapus ke Supabase Storage")
	}
	req.Header.Set("Authorization", "Bearer "+cfg.ServiceRoleKey)
	req.Header.Set("apikey", cfg.ServiceRoleKey)

	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("gagal menghubungi layanan Supabase Storage: %v", err)
	}
	defer resp.Body.Close()
	respBodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))

	if resp.StatusCode == http.StatusNotFound {
		return ErrStorageObjectNotFound
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		safeBody := strings.TrimSpace(string(respBodyBytes))
		if cfg.ServiceRoleKey != "" {
			safeBody = strings.ReplaceAll(safeBody, cfg.ServiceRoleKey, "[REDACTED]")
		}
		if safeBody != "" {
			return fmt.Errorf("gagal menghapus file di Supabase Storage (status %d): %s", resp.StatusCode, safeBody)
		}
		return fmt.Errorf("gagal menghapus file di Supabase Storage (status %d)", resp.StatusCode)
	}

	return nil
}

// ExtractSupabaseObjectPathFromPublicURL mengekstrak path relatif objek di dalam bucket
// apabila URL publik berasal dari bucket Supabase Storage milik aplikasi.
func ExtractSupabaseObjectPathFromPublicURL(rawURL, bucket string) (string, bool) {
	trimmed := strings.TrimSpace(rawURL)
	cleanBucket := strings.Trim(strings.TrimSpace(bucket), "/")
	if trimmed == "" || cleanBucket == "" {
		return "", false
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}

	if cfg, err := LoadSupabaseStorageConfig(); err == nil {
		if cfgURL, parseErr := url.Parse(cfg.URL); parseErr == nil && !strings.EqualFold(parsed.Host, cfgURL.Host) {
			return "", false
		}
	}

	prefix := "/storage/v1/object/public/" + url.PathEscape(cleanBucket) + "/"
	rawPath := parsed.EscapedPath()
	if !strings.HasPrefix(rawPath, prefix) {
		plainPrefix := "/storage/v1/object/public/" + cleanBucket + "/"
		if !strings.HasPrefix(parsed.Path, plainPrefix) {
			return "", false
		}
		rawPath = strings.TrimPrefix(parsed.Path, plainPrefix)
	} else {
		rawPath = strings.TrimPrefix(rawPath, prefix)
	}

	if rawPath == "" {
		return "", false
	}
	rawSegments := strings.Split(rawPath, "/")
	unescapedSegments := make([]string, 0, len(rawSegments))
	for _, seg := range rawSegments {
		unescaped, err := url.PathUnescape(seg)
		if err != nil || unescaped == "" || unescaped == "." || unescaped == ".." || strings.Contains(unescaped, "/") || strings.Contains(unescaped, `\`) {
			return "", false
		}
		unescapedSegments = append(unescapedSegments, unescaped)
	}

	return strings.Join(unescapedSegments, "/"), true
}
