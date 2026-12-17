package controllers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type stubAvatarUserRow struct {
	id        int
	nama      string
	email     string
	noHP      *string
	avatarURL *string
	roleID    int
	roleName  string
}

type stubAvatarDBState struct {
	users          map[int]*stubAvatarUserRow
	updateErr      error
	updatedUserIDs []int
}

var stubAvatarDriverCounter atomic.Int64

type stubAvatarDriver struct {
	state *stubAvatarDBState
}

func (d *stubAvatarDriver) Open(_ string) (driver.Conn, error) {
	return &stubAvatarConn{state: d.state}, nil
}

type stubAvatarConn struct {
	state *stubAvatarDBState
}

func (c *stubAvatarConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubAvatarConn) Close() error              { return nil }
func (c *stubAvatarConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubAvatarConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "users"`) {
		if c.state.updateErr != nil {
			return nil, c.state.updateErr
		}
		cols := parseSetColumns(query, args)
		rawID, ok := parseWhereClauseArg(reWhereIDArg, query, args)
		if !ok && len(args) > 0 {
			rawID = args[len(args)-1].Value
		}
		uid, ok := extractIntFromDriverValue(rawID)
		if !ok {
			return driver.RowsAffected(0), nil
		}
		c.state.updatedUserIDs = append(c.state.updatedUserIDs, uid)
		u, exists := c.state.users[uid]
		if !exists {
			return driver.RowsAffected(0), nil
		}
		if rawAvatar, hasAvatar := cols["avatar_url"]; hasAvatar {
			if rawAvatar == nil {
				u.avatarURL = nil
			} else if s, ok := rawAvatar.(string); ok {
				sCopy := s
				u.avatarURL = &sCopy
			}
		}
		if rawNama, hasNama := cols["nama"]; hasNama {
			if s, ok := rawNama.(string); ok {
				u.nama = s
			}
		}
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

func (c *stubAvatarConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from users`) || strings.Contains(qLower, `from "users"`) {
		cols := []string{"id", "nama", "email", "no_hp", "avatar_url", "role_id", "role", "created_at", "updated_at"}
		var uid int
		if len(args) >= 1 {
			uid, _ = extractIntFromDriverValue(args[0].Value)
		}
		u, exists := c.state.users[uid]
		if !exists {
			return &stubGenericRows{cols: cols}, nil
		}
		var noHPVal, avatarVal driver.Value
		if u.noHP != nil {
			noHPVal = *u.noHP
		}
		if u.avatarURL != nil {
			avatarVal = *u.avatarURL
		}
		return &stubGenericRows{
			cols: cols,
			rows: [][]driver.Value{{
				int64(u.id), u.nama, u.email, noHPVal, avatarVal, int64(u.roleID), u.roleName, time.Now(), time.Now(),
			}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubAvatarDB(t *testing.T, state *stubAvatarDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_avatar_pg_%d", stubAvatarDriverCounter.Add(1))
	sql.Register(driverName, &stubAvatarDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("open sql.DB: %v", err)
	}
	gormDB, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("open gorm.DB: %v", err)
	}
	prevDB := config.DB
	config.DB = gormDB
	t.Cleanup(func() {
		config.DB = prevDB
		_ = sqlDB.Close()
	})
}

func TestProfileAvatarEndpoints(t *testing.T) {
	origUpload := uploadToSupabaseStorageFunc
	origDelete := deleteFromSupabaseStorageFunc
	origExtract := extractStorageObjectPathFunc
	defer func() {
		uploadToSupabaseStorageFunc = origUpload
		deleteFromSupabaseStorageFunc = origDelete
		extractStorageObjectPathFunc = origExtract
	}()

	setupAppForUser := func(userID int, role string) *fiber.App {
		app := fiber.New(fiber.Config{BodyLimit: 6 * 1024 * 1024})
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", role)
			return c.Next()
		})
		app.Post("/api/profile/avatar", UploadMyAvatar)
		app.Put("/api/profile/avatar", UploadMyAvatar)
		app.Delete("/api/profile/avatar", DeleteMyAvatar)
		return app
	}

	t.Run("unauthenticated requests rejected with 401", func(t *testing.T) {
		app := fiber.New()
		app.Post("/api/profile/avatar", middleware.Protected, UploadMyAvatar)
		app.Put("/api/profile/avatar", middleware.Protected, UploadMyAvatar)
		app.Delete("/api/profile/avatar", middleware.Protected, DeleteMyAvatar)

		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			resp, _ := app.Test(httptest.NewRequest(method, "/api/profile/avatar", nil))
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("%s /api/profile/avatar without token = %d, expected 401", method, resp.StatusCode)
			}
		}
	})

	t.Run("successful initial avatar upload stores in avatars/user-id and updates only JWT owner", func(t *testing.T) {
		otherOldURL := "https://demo.supabase.co/storage/v1/object/public/avatars/user-20/other.jpg"
		state := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {id: 10, nama: "Budi", email: "budi@example.com", roleID: 3, roleName: "customer"},
				20: {id: 20, nama: "Ani", email: "ani@example.com", avatarURL: &otherOldURL, roleID: 3, roleName: "customer"},
			},
		}
		setupStubAvatarDB(t, state)

		var uploadedBucket, uploadedPath, uploadedMIME string
		var deletedPaths []string
		uploadToSupabaseStorageFunc = func(_ context.Context, bucket, fileName, contentType string, _ []byte) (string, error) {
			uploadedBucket = bucket
			uploadedPath = fileName
			uploadedMIME = contentType
			return fmt.Sprintf("https://demo.supabase.co/storage/v1/object/public/%s/%s", bucket, fileName), nil
		}
		deleteFromSupabaseStorageFunc = func(_ context.Context, bucket, objectPath string) error {
			deletedPaths = append(deletedPaths, bucket+"/"+objectPath)
			return nil
		}

		app := setupAppForUser(10, "customer")
		// Attempt to spoof user_id=20 in multipart form body; backend must ignore it and use JWT userID=10
		req := buildMultipartUploadRequest(t, "/api/profile/avatar", "file", "me.jpg", sampleJPEGBytes(), map[string]string{"user_id": "20"})
		resp, _ := app.Test(req)
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(b))
		}
		if uploadedBucket != "avatars" || !strings.HasPrefix(uploadedPath, "user-10/profile-") || uploadedMIME != "image/jpeg" {
			t.Errorf("unexpected upload target: bucket=%q path=%q mime=%q", uploadedBucket, uploadedPath, uploadedMIME)
		}
		if len(deletedPaths) != 0 {
			t.Errorf("unexpected deletes on initial upload: %v", deletedPaths)
		}
		if len(state.updatedUserIDs) != 1 || state.updatedUserIDs[0] != 10 {
			t.Errorf("expected only user 10 updated, got %v", state.updatedUserIDs)
		}
		if state.users[20].avatarURL == nil || *state.users[20].avatarURL != otherOldURL {
			t.Errorf("other user's avatar must remain untouched")
		}
		if state.users[10].avatarURL == nil || !strings.Contains(*state.users[10].avatarURL, "avatars/user-10/") {
			t.Errorf("user 10 avatarURL not saved properly: %v", state.users[10].avatarURL)
		}

		var parsed models.ProfileResponse
		_ = json.Unmarshal(b, &parsed)
		if parsed.User.ID != 10 || parsed.User.AvatarURL == nil || *parsed.User.AvatarURL != *state.users[10].avatarURL {
			t.Errorf("unexpected profile response: %+v", parsed)
		}
	})

	t.Run("replacing avatar cleans up old file only after DB update succeeds", func(t *testing.T) {
		oldAvatar := "https://demo.supabase.co/storage/v1/object/public/avatars/user-10/profile-old.png"
		state := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {id: 10, nama: "Budi", email: "budi@example.com", avatarURL: &oldAvatar, roleID: 3, roleName: "customer"},
			},
		}
		setupStubAvatarDB(t, state)
		t.Setenv("SUPABASE_URL", "https://demo.supabase.co")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "dummy-key")
		extractStorageObjectPathFunc = config.ExtractSupabaseObjectPathFromPublicURL

		var deleted []string
		uploadToSupabaseStorageFunc = func(_ context.Context, bucket, fileName, _ string, _ []byte) (string, error) {
			return fmt.Sprintf("https://demo.supabase.co/storage/v1/object/public/%s/%s", bucket, fileName), nil
		}
		deleteFromSupabaseStorageFunc = func(_ context.Context, bucket, objectPath string) error {
			deleted = append(deleted, bucket+"/"+objectPath)
			return nil
		}

		app := setupAppForUser(10, "customer")
		req := buildMultipartUploadRequest(t, "/api/profile/avatar", "file", "new.webp", sampleWEBPBytes(), nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}
		if len(deleted) != 1 || deleted[0] != "avatars/user-10/profile-old.png" {
			t.Errorf("expected old avatar cleanup, got %v", deleted)
		}
	})

	t.Run("upload failure preserves existing avatar URL and does not delete old file", func(t *testing.T) {
		oldAvatar := "https://demo.supabase.co/storage/v1/object/public/avatars/user-10/profile-keep.png"
		state := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {id: 10, nama: "Budi", email: "budi@example.com", avatarURL: &oldAvatar, roleID: 3, roleName: "customer"},
			},
		}
		setupStubAvatarDB(t, state)
		t.Setenv("SUPABASE_URL", "https://demo.supabase.co")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "dummy-key")
		extractStorageObjectPathFunc = config.ExtractSupabaseObjectPathFromPublicURL

		deleteCalled := false
		uploadToSupabaseStorageFunc = func(_ context.Context, _, _, _ string, _ []byte) (string, error) {
			return "", errors.New("storage down")
		}
		deleteFromSupabaseStorageFunc = func(_ context.Context, _, _ string) error {
			deleteCalled = true
			return nil
		}

		app := setupAppForUser(10, "customer")
		req := buildMultipartUploadRequest(t, "/api/profile/avatar", "file", "next.jpg", sampleJPEGBytes(), nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Fatalf("status = %d, expected 500", resp.StatusCode)
		}
		if deleteCalled {
			t.Errorf("must NOT delete old avatar when new upload fails")
		}
		if state.users[10].avatarURL == nil || *state.users[10].avatarURL != oldAvatar {
			t.Errorf("existing avatar_url corrupted after failed upload: %v", state.users[10].avatarURL)
		}
	})

	t.Run("deleting avatar clears DB avatar_url and removes file from avatars bucket", func(t *testing.T) {
		oldAvatar := "https://demo.supabase.co/storage/v1/object/public/avatars/user-10/profile-del.jpg"
		state := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {id: 10, nama: "Budi", email: "budi@example.com", avatarURL: &oldAvatar, roleID: 2, roleName: "organizer"},
			},
		}
		setupStubAvatarDB(t, state)
		t.Setenv("SUPABASE_URL", "https://demo.supabase.co")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "dummy-key")
		extractStorageObjectPathFunc = config.ExtractSupabaseObjectPathFromPublicURL

		var deleted []string
		deleteFromSupabaseStorageFunc = func(_ context.Context, bucket, objectPath string) error {
			deleted = append(deleted, bucket+"/"+objectPath)
			return nil
		}

		app := setupAppForUser(10, "organizer")
		resp, _ := app.Test(httptest.NewRequest(http.MethodDelete, "/api/profile/avatar", nil))
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("delete status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}
		if state.users[10].avatarURL != nil {
			t.Errorf("expected DB avatar_url cleared to nil, got %v", *state.users[10].avatarURL)
		}
		if len(deleted) != 1 || deleted[0] != "avatars/user-10/profile-del.jpg" {
			t.Errorf("expected avatar object deletion, got %v", deleted)
		}

		var parsed models.ProfileResponse
		_ = json.Unmarshal(b, &parsed)
		if parsed.User.AvatarURL != nil {
			t.Errorf("expected response avatar_url nil after delete, got %v", *parsed.User.AvatarURL)
		}
	})

	t.Run("invalid MIME and >5MB files rejected cleanly on avatar endpoint", func(t *testing.T) {
		state := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {id: 10, nama: "Budi", email: "budi@example.com", roleID: 3, roleName: "customer"},
			},
		}
		setupStubAvatarDB(t, state)
		app := setupAppForUser(10, "customer")

		badExtReq := buildMultipartUploadRequest(t, "/api/profile/avatar", "file", "evil.png", []byte("<html>not png</html>"), nil)
		badExtResp, _ := app.Test(badExtReq)
		if badExtResp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("spoofed png = %d, expected 400", badExtResp.StatusCode)
		}

		oversize := append(samplePNGBytes(), make([]byte, maxUploadFileSize)...)
		bigReq := buildMultipartUploadRequest(t, "/api/profile/avatar", "file", "huge.png", oversize, nil)
		bigResp, _ := app.Test(bigReq)
		if bigResp.StatusCode != fiber.StatusRequestEntityTooLarge {
			t.Errorf("oversized avatar = %d, expected 413", bigResp.StatusCode)
		}
	})
}
