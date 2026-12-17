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
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestVenueControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Get("/venues", GetVenues)
	app.Get("/venues/:id", GetVenueByID)
	app.Post("/venues", CreateVenue)
	app.Put("/venues/:id", UpdateVenue)
	app.Patch("/venues/:id", PatchVenue)
	app.Delete("/venues/:id", DeleteVenue)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		// GET
		{
			name:         "GetVenues returns 500 when DB is nil",
			method:       "GET",
			path:         "/venues",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetVenueByID invalid id returns 400",
			method:       "GET",
			path:         "/venues/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueByID zero id returns 400",
			method:       "GET",
			path:         "/venues/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueByID negative id returns 400",
			method:       "GET",
			path:         "/venues/-1",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueByID valid id reaches DB guard 500",
			method:       "GET",
			path:         "/venues/1",
			expectedCode: fiber.StatusInternalServerError,
		},

		// POST
		{
			name:         "CreateVenue invalid JSON returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{invalid`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue blank nama returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"   ","alamat":"Jl. Sudirman","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue blank alamat returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":" ","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue blank kota returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue missing kapasitas_total returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue negative kapasitas_total returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":-1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue zero kapasitas_total reaches DB guard 500",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":0}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "CreateVenue valid payload reaches DB guard 500",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","provinsi":"DKI Jakarta","negara":"Indonesia","kapasitas_total":77000}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PUT
		{
			name:         "UpdateVenue invalid id returns 400",
			method:       "PUT",
			path:         "/venues/abc",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenue blank nama returns 400",
			method:       "PUT",
			path:         "/venues/1",
			body:         `{"nama":"  ","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenue negative kapasitas_total returns 400",
			method:       "PUT",
			path:         "/venues/1",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":-10}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenue valid payload reaches DB guard 500",
			method:       "PUT",
			path:         "/venues/1",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":77000}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PATCH
		{
			name:         "PatchVenue invalid id returns 400",
			method:       "PATCH",
			path:         "/venues/0",
			body:         `{"kota":"Bandung"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue empty body returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue blank nama returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"nama":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue blank alamat returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"alamat":""}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue blank kota returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"kota":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue negative kapasitas_total returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"kapasitas_total":-5}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue single field kota reaches DB guard 500",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"kota":"Bandung"}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// DELETE
		{
			name:         "DeleteVenue invalid id returns 400",
			method:       "DELETE",
			path:         "/venues/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenue zero id returns 400",
			method:       "DELETE",
			path:         "/venues/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenue valid id reaches DB guard 500",
			method:       "DELETE",
			path:         "/venues/1",
			expectedCode: fiber.StatusInternalServerError,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != tc.expectedCode {
				t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
			}
		})
	}
}

func TestVenueRoutes_Authorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected middleware rejects missing token on write routes", func(t *testing.T) {
		app := fiber.New()
		app.Post("/venues", middleware.Protected, middleware.AdminOnly, CreateVenue)
		app.Put("/venues/:id", middleware.Protected, middleware.AdminOnly, UpdateVenue)
		app.Patch("/venues/:id", middleware.Protected, middleware.AdminOnly, PatchVenue)
		app.Delete("/venues/:id", middleware.Protected, middleware.AdminOnly, DeleteVenue)

		reqs := []struct {
			method string
			path   string
			body   string
		}{
			{"POST", "/venues", `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`},
			{"PUT", "/venues/1", `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`},
			{"PATCH", "/venues/1", `{"kota":"Bandung"}`},
			{"DELETE", "/venues/1", ""},
		}

		for _, r := range reqs {
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			if r.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("%s %s without token = %d, expected 401", r.method, r.path, resp.StatusCode)
			}
		}
	})

	t.Run("AdminOnly enforces global admin roles", func(t *testing.T) {
		cases := []struct {
			name         string
			role         string
			method       string
			path         string
			body         string
			expectedCode int
		}{
			{"Customer POST forbidden 403", "customer", "POST", "/venues", `{}`, fiber.StatusForbidden},
			{"Organizer POST forbidden 403", "organizer", "POST", "/venues", `{}`, fiber.StatusForbidden},
			{"Organizer PATCH forbidden 403", "organizer", "PATCH", "/venues/1", `{}`, fiber.StatusForbidden},
			{"Customer DELETE forbidden 403", "customer", "DELETE", "/venues/1", "", fiber.StatusForbidden},
			{"Admin POST passes AdminOnly and hits validation 400", "admin", "POST", "/venues", `{}`, fiber.StatusBadRequest},
			{"Superadmin PATCH passes AdminOnly and hits validation 400", "superadmin", "PATCH", "/venues/1", `{}`, fiber.StatusBadRequest},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userRole", tc.role)
					return c.Next()
				})
				app.Post("/venues", middleware.AdminOnly, CreateVenue)
				app.Put("/venues/:id", middleware.AdminOnly, UpdateVenue)
				app.Patch("/venues/:id", middleware.AdminOnly, PatchVenue)
				app.Delete("/venues/:id", middleware.AdminOnly, DeleteVenue)

				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				if tc.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				resp, err := app.Test(req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}

type stubVenueLayoutRow struct {
	id             int64
	nama           string
	alamat         string
	kota           string
	kapasitasTotal int
	layoutImageURL *string
}

type stubVenueLayoutDBState struct {
	venues    map[int64]*stubVenueLayoutRow
	updateErr error
}

var stubVenueLayoutDriverCounter atomic.Int64

type stubVenueLayoutDriver struct {
	state *stubVenueLayoutDBState
}

func (d *stubVenueLayoutDriver) Open(_ string) (driver.Conn, error) {
	return &stubVenueLayoutConn{state: d.state}, nil
}

type stubVenueLayoutConn struct {
	state *stubVenueLayoutDBState
}

func (c *stubVenueLayoutConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubVenueLayoutConn) Close() error              { return nil }
func (c *stubVenueLayoutConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubVenueLayoutConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "venues"`) {
		if c.state.updateErr != nil {
			return nil, c.state.updateErr
		}
		cols := parseSetColumns(query, args)
		rawID, ok := parseWhereClauseArg(reWhereIDArg, query, args)
		if !ok && len(args) > 0 {
			rawID = args[len(args)-1].Value
		}
		vid, ok := extractInt64FromDriverValue(rawID)
		if !ok {
			return driver.RowsAffected(0), nil
		}
		v, exists := c.state.venues[vid]
		if !exists {
			return driver.RowsAffected(0), nil
		}
		if rawLayout, hasLayout := cols["layout_image_url"]; hasLayout {
			if rawLayout == nil {
				v.layoutImageURL = nil
			} else if s, ok := rawLayout.(string); ok {
				sCopy := s
				v.layoutImageURL = &sCopy
			}
		}
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

func (c *stubVenueLayoutConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "venues"`) {
		cols := []string{"id", "nama", "alamat", "kota", "layout_image_url", "kapasitas_total", "created_at", "updated_at"}
		var vid int64
		if len(args) >= 1 {
			vid, _ = extractInt64FromDriverValue(args[0].Value)
		}
		v, exists := c.state.venues[vid]
		if !exists {
			return &stubGenericRows{cols: cols}, nil
		}
		var layoutVal driver.Value
		if v.layoutImageURL != nil {
			layoutVal = *v.layoutImageURL
		}
		return &stubGenericRows{
			cols: cols,
			rows: [][]driver.Value{{v.id, v.nama, v.alamat, v.kota, layoutVal, int64(v.kapasitasTotal), time.Now(), time.Now()}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubVenueLayoutDB(t *testing.T, state *stubVenueLayoutDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_venue_layout_pg_%d", stubVenueLayoutDriverCounter.Add(1))
	sql.Register(driverName, &stubVenueLayoutDriver{state: state})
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

func TestVenueLayoutEndpoints(t *testing.T) {
	origUpload := uploadToSupabaseStorageFunc
	origDelete := deleteFromSupabaseStorageFunc
	origExtract := extractStorageObjectPathFunc
	defer func() {
		uploadToSupabaseStorageFunc = origUpload
		deleteFromSupabaseStorageFunc = origDelete
		extractStorageObjectPathFunc = origExtract
	}()

	t.Run("unauthorized and non-admin roles rejected (401/403)", func(t *testing.T) {
		appNoAuth := fiber.New()
		appNoAuth.Post("/api/venues/:id/layout", middleware.Protected, middleware.AdminOnly, UploadVenueLayout)
		appNoAuth.Delete("/api/venues/:id/layout", middleware.Protected, middleware.AdminOnly, DeleteVenueLayout)
		if resp, _ := appNoAuth.Test(httptest.NewRequest(http.MethodPost, "/api/venues/1/layout", nil)); resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("unauth POST layout = %d, expected 401", resp.StatusCode)
		}

		for _, role := range []string{"customer", "organizer"} {
			appRole := fiber.New()
			appRole.Use(func(c *fiber.Ctx) error {
				c.Locals("userID", 5)
				c.Locals("userRole", role)
				return c.Next()
			})
			appRole.Post("/api/venues/:id/layout", middleware.AdminOnly, UploadVenueLayout)
			appRole.Delete("/api/venues/:id/layout", middleware.AdminOnly, DeleteVenueLayout)

			req := buildMultipartUploadRequest(t, "/api/venues/1/layout", "file", "plan.png", samplePNGBytes(), nil)
			if resp, _ := appRole.Test(req); resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("role %q POST layout = %d, expected 403", role, resp.StatusCode)
			}
			if resp, _ := appRole.Test(httptest.NewRequest(http.MethodDelete, "/api/venues/1/layout", nil)); resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("role %q DELETE layout = %d, expected 403", role, resp.StatusCode)
			}
		}
	})

	newAdminVenueApp := func() *fiber.App {
		app := fiber.New(fiber.Config{BodyLimit: 6 * 1024 * 1024})
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Post("/api/venues/:id/layout", UploadVenueLayout)
		app.Put("/api/venues/:id/layout", UploadVenueLayout)
		app.Delete("/api/venues/:id/layout", DeleteVenueLayout)
		return app
	}

	t.Run("upload layout succeeds in venues/<slug>/ folder and returns updated venue", func(t *testing.T) {
		state := &stubVenueLayoutDBState{
			venues: map[int64]*stubVenueLayoutRow{
				1: {id: 1, nama: "Indonesia Arena", alamat: "Senayan", kota: "Jakarta", kapasitasTotal: 16500},
			},
		}
		setupStubVenueLayoutDB(t, state)

		var gotBucket, gotPath, gotMIME string
		uploadToSupabaseStorageFunc = func(_ context.Context, bucket, fileName, contentType string, _ []byte) (string, error) {
			gotBucket = bucket
			gotPath = fileName
			gotMIME = contentType
			return fmt.Sprintf("https://demo.supabase.co/storage/v1/object/public/%s/%s", bucket, fileName), nil
		}

		app := newAdminVenueApp()
		req := buildMultipartUploadRequest(t, "/api/venues/1/layout", "file", "seating-plan.png", samplePNGBytes(), nil)
		resp, _ := app.Test(req)
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(b))
		}
		if gotBucket != "venues" || !strings.HasPrefix(gotPath, "indonesia-arena/seating-plan-") || gotMIME != "image/png" {
			t.Errorf("unexpected upload params: bucket=%q path=%q mime=%q", gotBucket, gotPath, gotMIME)
		}
		if state.venues[1].layoutImageURL == nil || !strings.Contains(*state.venues[1].layoutImageURL, "venues/indonesia-arena/seating-plan-") {
			t.Errorf("venue layout_image_url not updated: %v", state.venues[1].layoutImageURL)
		}

		var parsed venueResponse
		_ = json.Unmarshal(b, &parsed)
		if parsed.Data == nil || parsed.Data.LayoutImageURL == nil || *parsed.Data.LayoutImageURL != *state.venues[1].layoutImageURL {
			t.Errorf("unexpected response: %+v", parsed)
		}
	})

	t.Run("replace layout updates URL and removes old file, delete removes layout cleanly", func(t *testing.T) {
		oldLayout := "https://demo.supabase.co/storage/v1/object/public/venues/indonesia-arena/seating-plan-old.png"
		state := &stubVenueLayoutDBState{
			venues: map[int64]*stubVenueLayoutRow{
				1: {id: 1, nama: "Indonesia Arena", alamat: "Senayan", kota: "Jakarta", kapasitasTotal: 16500, layoutImageURL: &oldLayout},
			},
		}
		setupStubVenueLayoutDB(t, state)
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

		app := newAdminVenueApp()
		req := buildMultipartUploadRequest(t, "/api/venues/1/layout", "file", "seating-plan-new.webp", sampleWEBPBytes(), nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("replace status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}
		if len(deleted) != 1 || deleted[0] != "venues/indonesia-arena/seating-plan-old.png" {
			t.Errorf("expected old layout deleted, got %v", deleted)
		}

		// Delete layout
		deleted = nil
		respDel, _ := app.Test(httptest.NewRequest(http.MethodDelete, "/api/venues/1/layout", nil))
		if respDel.StatusCode != fiber.StatusOK {
			t.Fatalf("delete layout status = %d, expected 200", respDel.StatusCode)
		}
		if state.venues[1].layoutImageURL != nil {
			t.Errorf("expected layoutImageURL nil after delete")
		}
		if len(deleted) != 1 || !strings.HasPrefix(deleted[0], "venues/indonesia-arena/seating-plan-") {
			t.Errorf("expected uploaded layout deleted on DELETE, got %v", deleted)
		}
	})

	t.Run("failed layout upload keeps old URL intact and invalid format/size rejected", func(t *testing.T) {
		oldLayout := "https://demo.supabase.co/storage/v1/object/public/venues/indonesia-arena/seating-plan-keep.png"
		state := &stubVenueLayoutDBState{
			venues: map[int64]*stubVenueLayoutRow{
				1: {id: 1, nama: "Indonesia Arena", alamat: "Senayan", kota: "Jakarta", kapasitasTotal: 16500, layoutImageURL: &oldLayout},
			},
		}
		setupStubVenueLayoutDB(t, state)
		t.Setenv("SUPABASE_URL", "https://demo.supabase.co")
		t.Setenv("SUPABASE_SERVICE_ROLE_KEY", "dummy-key")
		extractStorageObjectPathFunc = config.ExtractSupabaseObjectPathFromPublicURL

		deleteCalled := false
		uploadToSupabaseStorageFunc = func(_ context.Context, _, _, _ string, _ []byte) (string, error) {
			return "", errors.New("supabase upload failure")
		}
		deleteFromSupabaseStorageFunc = func(_ context.Context, _, _ string) error {
			deleteCalled = true
			return nil
		}

		app := newAdminVenueApp()
		reqFail := buildMultipartUploadRequest(t, "/api/venues/1/layout", "file", "new.jpg", sampleJPEGBytes(), nil)
		respFail, _ := app.Test(reqFail)
		if respFail.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("upload failure = %d, expected 500", respFail.StatusCode)
		}
		if deleteCalled || state.venues[1].layoutImageURL == nil || *state.venues[1].layoutImageURL != oldLayout {
			t.Errorf("old layout damaged after failed upload: deleteCalled=%v url=%v", deleteCalled, state.venues[1].layoutImageURL)
		}

		badMIME := buildMultipartUploadRequest(t, "/api/venues/1/layout", "file", "bad.png", []byte("plain text spoof"), nil)
		if respBad, _ := app.Test(badMIME); respBad.StatusCode != fiber.StatusBadRequest {
			t.Errorf("invalid MIME = %d, expected 400", respBad.StatusCode)
		}

		oversize := append(samplePNGBytes(), make([]byte, maxUploadFileSize)...)
		bigReq := buildMultipartUploadRequest(t, "/api/venues/1/layout", "file", "big.png", oversize, nil)
		if respBig, _ := app.Test(bigReq); respBig.StatusCode != fiber.StatusRequestEntityTooLarge {
			t.Errorf("oversized layout = %d, expected 413", respBig.StatusCode)
		}
	})
}
