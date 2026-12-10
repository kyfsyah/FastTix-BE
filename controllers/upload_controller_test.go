package controllers

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func buildMultipartUploadRequest(t *testing.T, urlPath, fieldName, fileName string, content []byte, extraFields map[string]string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for k, v := range extraFields {
		if err := writer.WriteField(k, v); err != nil {
			t.Fatalf("WriteField error: %v", err)
		}
	}
	if fieldName != "" {
		part, err := writer.CreateFormFile(fieldName, fileName)
		if err != nil {
			t.Fatalf("CreateFormFile error: %v", err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatalf("part.Write error: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close error: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, urlPath, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func sampleJPEGBytes() []byte {
	return []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
}

func samplePNGBytes() []byte {
	return []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
}

func sampleWEBPBytes() []byte {
	return []byte{'R', 'I', 'F', 'F', 0x24, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' '}
}

type stubUploadDBState struct {
	memberExists      bool
	memberRole        string
	memberStatus      string
	orgStatus         string
	activeMemberCount int64
}

var stubUploadDriverCounter atomic.Int64

type stubUploadDriver struct {
	state *stubUploadDBState
}

func (d *stubUploadDriver) Open(_ string) (driver.Conn, error) {
	return &stubUploadConn{state: d.state}, nil
}

type stubUploadConn struct {
	state *stubUploadDBState
}

func (c *stubUploadConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubUploadConn) Close() error              { return nil }
func (c *stubUploadConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubUploadConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "organizer_members"`) {
		if strings.Contains(qLower, "count(") {
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.activeMemberCount}}}, nil
		}
		if !c.state.memberExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "organizer_id", "user_id", "role", "status"},
			rows: [][]driver.Value{{int64(1), int64(5), int64(10), c.state.memberRole, c.state.memberStatus}},
		}, nil
	}
	if strings.Contains(qLower, `from "organizers"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama_organizer", "status"},
			rows: [][]driver.Value{{int64(5), "FastTix Org", c.state.orgStatus}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubUploadDB(t *testing.T, state *stubUploadDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_upload_pg_%d", stubUploadDriverCounter.Add(1))
	sql.Register(driverName, &stubUploadDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("failed opening stub sql DB: %v", err)
	}
	gormDB, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("failed opening stub gorm DB: %v", err)
	}
	config.DB = gormDB
	t.Cleanup(func() { _ = sqlDB.Close() })
}

func TestUploadEndpoints_Authorization(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token", func(t *testing.T) {
		app := fiber.New()
		app.Post("/api/uploads/event-photo", middleware.Protected, middleware.AdminOrOrganizer, UploadEventPhoto)
		app.Post("/api/uploads/organizer-photo", middleware.Protected, middleware.AdminOrOrganizer, UploadOrganizerPhoto)
		app.Post("/api/uploads/band-photo", middleware.Protected, middleware.AdminOrOrganizer, UploadBandPhoto)
		app.Post("/api/uploads/singer-photo", middleware.Protected, middleware.AdminOrOrganizer, UploadSingerPhoto)

		for _, path := range []string{
			"/api/uploads/event-photo",
			"/api/uploads/organizer-photo",
			"/api/uploads/band-photo",
			"/api/uploads/singer-photo",
		} {
			resp, _ := app.Test(httptest.NewRequest(http.MethodPost, path, nil))
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("%s without token = %d, expected 401", path, resp.StatusCode)
			}
		}
	})

	t.Run("Customer rejected 403 by AdminOrOrganizer", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Post("/api/uploads/event-photo", middleware.AdminOrOrganizer, UploadEventPhoto)

		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/uploads/event-photo", nil))
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("customer upload = %d, expected 403", resp.StatusCode)
		}
	})

	t.Run("Organizer without active membership or wrong organizer_id returns 403", func(t *testing.T) {
		setupStubUploadDB(t, &stubUploadDBState{activeMemberCount: 0, memberExists: false})

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "organizer")
			return c.Next()
		})
		app.Post("/api/uploads/event-photo", UploadEventPhoto)
		app.Post("/api/uploads/organizer-photo", UploadOrganizerPhoto)
		app.Post("/api/uploads/band-photo", UploadBandPhoto)
		app.Post("/api/uploads/singer-photo", UploadSingerPhoto)

		for _, path := range []string{"/api/uploads/event-photo", "/api/uploads/band-photo", "/api/uploads/singer-photo"} {
			req := buildMultipartUploadRequest(t, path, "file", "a.jpg", sampleJPEGBytes(), nil)
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("organizer without active membership on %s = %d, expected 403", path, resp.StatusCode)
			}
		}

		req2 := buildMultipartUploadRequest(t, "/api/uploads/organizer-photo", "file", "a.jpg", sampleJPEGBytes(), map[string]string{"organizer_id": "99"})
		resp2, _ := app.Test(req2)
		if resp2.StatusCode != fiber.StatusForbidden {
			t.Errorf("organizer with non-member organizer_id = %d, expected 403", resp2.StatusCode)
		}
	})

	t.Run("Active organizer with event_manager role can upload band and singer photos", func(t *testing.T) {
		origUpload := uploadToSupabaseStorageFunc
		defer func() { uploadToSupabaseStorageFunc = origUpload }()
		uploadToSupabaseStorageFunc = func(_ context.Context, bucket, fileName, _ string, _ []byte) (string, error) {
			return fmt.Sprintf("https://demo.supabase.co/storage/v1/object/public/%s/%s", bucket, fileName), nil
		}

		setupStubUploadDB(t, &stubUploadDBState{
			activeMemberCount: 1,
			memberExists:      true,
			memberRole:        "event_manager",
			memberStatus:      "active",
			orgStatus:         "active",
		})

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "organizer")
			return c.Next()
		})
		app.Post("/api/uploads/band-photo", UploadBandPhoto)
		app.Post("/api/uploads/singer-photo", UploadSingerPhoto)

		for _, path := range []string{"/api/uploads/band-photo", "/api/uploads/singer-photo"} {
			req := buildMultipartUploadRequest(t, path, "file", "photo.jpg", sampleJPEGBytes(), nil)
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusCreated {
				t.Errorf("active organizer upload %s = %d, expected 201", path, resp.StatusCode)
			}
		}
	})

	t.Run("Suspended organizer returns 403 on upload", func(t *testing.T) {
		setupStubUploadDB(t, &stubUploadDBState{
			memberExists: true,
			memberRole:   "owner",
			memberStatus: "active",
			orgStatus:    "suspended",
		})

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "organizer")
			return c.Next()
		})
		app.Post("/api/uploads/organizer-photo", UploadOrganizerPhoto)

		req := buildMultipartUploadRequest(t, "/api/uploads/organizer-photo", "file", "logo.png", samplePNGBytes(), map[string]string{"organizer_id": "5"})
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("suspended organizer upload = %d, expected 403", resp.StatusCode)
		}
	})
}

func TestUploadEndpoints_FileValidationAndStorageUpload(t *testing.T) {
	savedDB := config.DB
	origUpload := uploadToSupabaseStorageFunc
	defer func() {
		config.DB = savedDB
		uploadToSupabaseStorageFunc = origUpload
	}()

	newAdminApp := func() *fiber.App {
		app := fiber.New(fiber.Config{BodyLimit: 6 * 1024 * 1024})
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Post("/api/uploads/event-photo", UploadEventPhoto)
		app.Post("/api/uploads/organizer-photo", UploadOrganizerPhoto)
		app.Post("/api/uploads/band-photo", UploadBandPhoto)
		app.Post("/api/uploads/singer-photo", UploadSingerPhoto)
		return app
	}

	t.Run("missing file field returns 400", func(t *testing.T) {
		app := newAdminApp()
		req := buildMultipartUploadRequest(t, "/api/uploads/event-photo", "", "", nil, map[string]string{"note": "no-file"})
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("missing file = %d, expected 400", resp.StatusCode)
		}
	})

	t.Run("empty file returns 400", func(t *testing.T) {
		app := newAdminApp()
		req := buildMultipartUploadRequest(t, "/api/uploads/event-photo", "file", "empty.jpg", []byte{}, nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("empty file = %d, expected 400", resp.StatusCode)
		}
	})

	t.Run("file exceeding 5 MB returns 413", func(t *testing.T) {
		app := newAdminApp()
		oversize := append(sampleJPEGBytes(), make([]byte, maxUploadFileSize)...)
		req := buildMultipartUploadRequest(t, "/api/uploads/event-photo", "file", "big.jpg", oversize, nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusRequestEntityTooLarge {
			t.Errorf("oversized file = %d, expected 413", resp.StatusCode)
		}
	})

	t.Run("non-image file with fake .jpg extension returns 400", func(t *testing.T) {
		app := newAdminApp()
		req := buildMultipartUploadRequest(t, "/api/uploads/event-photo", "file", "fake.jpg", []byte("not an image, just plain text"), nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("fake jpg = %d, expected 400", resp.StatusCode)
		}
	})

	t.Run("storage upload failure returns 500 without leaking credentials", func(t *testing.T) {
		uploadToSupabaseStorageFunc = func(_ context.Context, _, _, _ string, _ []byte) (string, error) {
			return "", errors.New("supabase error with secret-service-key")
		}
		app := newAdminApp()
		req := buildMultipartUploadRequest(t, "/api/uploads/event-photo", "file", "poster.jpg", sampleJPEGBytes(), nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("storage error = %d, expected 500", resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(b), "secret-service-key") {
			t.Errorf("response leaked error secret: %s", string(b))
		}
	})

	t.Run("valid JPEG, PNG, and WebP upload to correct buckets and return 201", func(t *testing.T) {
		cases := []struct {
			name           string
			path           string
			expectedBucket string
			fileName       string
			content        []byte
			expectedExt    string
			expectedMIME   string
		}{
			{
				name:           "event photo JPEG",
				path:           "/api/uploads/event-photo",
				expectedBucket: "event-photos",
				fileName:       "poster.jpg",
				content:        sampleJPEGBytes(),
				expectedExt:    ".jpg",
				expectedMIME:   "image/jpeg",
			},
			{
				name:           "event photo PNG",
				path:           "/api/uploads/event-photo",
				expectedBucket: "event-photos",
				fileName:       "poster.png",
				content:        samplePNGBytes(),
				expectedExt:    ".png",
				expectedMIME:   "image/png",
			},
			{
				name:           "organizer photo WebP",
				path:           "/api/uploads/organizer-photo",
				expectedBucket: "organizer-photos",
				fileName:       "logo.webp",
				content:        sampleWEBPBytes(),
				expectedExt:    ".webp",
				expectedMIME:   "image/webp",
			},
			{
				name:           "band photo JPEG",
				path:           "/api/uploads/band-photo",
				expectedBucket: "band-photos",
				fileName:       "band.jpg",
				content:        sampleJPEGBytes(),
				expectedExt:    ".jpg",
				expectedMIME:   "image/jpeg",
			},
			{
				name:           "singer photo PNG",
				path:           "/api/uploads/singer-photo",
				expectedBucket: "singer-photos",
				fileName:       "singer.png",
				content:        samplePNGBytes(),
				expectedExt:    ".png",
				expectedMIME:   "image/png",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var gotBucket, gotFileName, gotMIME string
				uploadToSupabaseStorageFunc = func(_ context.Context, bucket, fileName, contentType string, _ []byte) (string, error) {
					gotBucket = bucket
					gotFileName = fileName
					gotMIME = contentType
					return fmt.Sprintf("https://demo.supabase.co/storage/v1/object/public/%s/%s", bucket, fileName), nil
				}

				app := newAdminApp()
				req := buildMultipartUploadRequest(t, tc.path, "file", tc.fileName, tc.content, nil)
				resp, err := app.Test(req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				b, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != fiber.StatusCreated {
					t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(b))
				}

				if gotBucket != tc.expectedBucket || gotMIME != tc.expectedMIME || !strings.HasSuffix(gotFileName, tc.expectedExt) {
					t.Errorf("unexpected upload params: bucket=%q file=%q mime=%q", gotBucket, gotFileName, gotMIME)
				}

				var parsed uploadPhotoResponse
				if err := json.Unmarshal(b, &parsed); err != nil {
					t.Fatalf("unmarshal error: %v", err)
				}
				if parsed.Bucket != tc.expectedBucket || parsed.FileName != gotFileName || !strings.Contains(parsed.URL, tc.expectedBucket+"/"+gotFileName) {
					t.Errorf("unexpected upload response: %+v", parsed)
				}
			})
		}
	})
}
