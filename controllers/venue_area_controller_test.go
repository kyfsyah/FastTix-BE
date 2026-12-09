package controllers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

func TestVenueAreaControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Get("/venues/:venueId/areas", GetVenueAreas)
	app.Get("/venue-areas/:id", GetVenueAreaByID)
	app.Post("/venues/:venueId/areas", CreateVenueArea)
	app.Put("/venue-areas/:id", UpdateVenueArea)
	app.Patch("/venue-areas/:id", PatchVenueArea)
	app.Delete("/venue-areas/:id", DeleteVenueArea)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		// GET
		{
			name:         "GetVenueAreas invalid venueId returns 400",
			method:       "GET",
			path:         "/venues/abc/areas",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueAreas zero venueId returns 400",
			method:       "GET",
			path:         "/venues/0/areas",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueAreas negative venueId returns 400",
			method:       "GET",
			path:         "/venues/-1/areas",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueAreas valid venueId reaches DB guard 500",
			method:       "GET",
			path:         "/venues/1/areas",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetVenueAreaByID invalid id returns 400",
			method:       "GET",
			path:         "/venue-areas/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueAreaByID zero id returns 400",
			method:       "GET",
			path:         "/venue-areas/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueAreaByID valid id reaches DB guard 500",
			method:       "GET",
			path:         "/venue-areas/1",
			expectedCode: fiber.StatusInternalServerError,
		},

		// POST
		{
			name:         "CreateVenueArea invalid venueId returns 400",
			method:       "POST",
			path:         "/venues/abc/areas",
			body:         `{"nama_area":"Festival A","tipe":"standing","kapasitas":500}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea invalid JSON returns 400",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{invalid`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea blank nama_area returns 400",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{"nama_area":"   ","tipe":"standing","kapasitas":500}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea invalid tipe vip returns 400",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{"nama_area":"VIP","tipe":"vip","kapasitas":100}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea empty tipe returns 400",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{"nama_area":"VIP","tipe":"","kapasitas":100}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea missing kapasitas returns 400",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{"nama_area":"VIP","tipe":"seating"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea zero kapasitas returns 400",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{"nama_area":"VIP","tipe":"seating","kapasitas":0}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea negative kapasitas returns 400",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{"nama_area":"VIP","tipe":"seating","kapasitas":-10}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueArea uppercase STANDING normalized and reaches DB guard 500",
			method:       "POST",
			path:         "/venues/1/areas",
			body:         `{"nama_area":"Festival A","tipe":" STANDING ","kapasitas":500}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PUT
		{
			name:         "UpdateVenueArea invalid id returns 400",
			method:       "PUT",
			path:         "/venue-areas/0",
			body:         `{"nama_area":"Tribun","tipe":"seating","kapasitas":300}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenueArea blank nama_area returns 400",
			method:       "PUT",
			path:         "/venue-areas/1",
			body:         `{"nama_area":" ","tipe":"seating","kapasitas":300}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenueArea invalid tipe returns 400",
			method:       "PUT",
			path:         "/venue-areas/1",
			body:         `{"nama_area":"Tribun","tipe":"seated","kapasitas":300}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenueArea zero kapasitas returns 400",
			method:       "PUT",
			path:         "/venue-areas/1",
			body:         `{"nama_area":"Tribun","tipe":"seating","kapasitas":0}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenueArea valid payload reaches DB guard 500",
			method:       "PUT",
			path:         "/venue-areas/1",
			body:         `{"nama_area":"Tribun","tipe":"Seating","kapasitas":300}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PATCH
		{
			name:         "PatchVenueArea invalid id returns 400",
			method:       "PATCH",
			path:         "/venue-areas/-2",
			body:         `{"kapasitas":200}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueArea empty body returns 400",
			method:       "PATCH",
			path:         "/venue-areas/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueArea blank nama_area returns 400",
			method:       "PATCH",
			path:         "/venue-areas/1",
			body:         `{"nama_area":"  "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueArea invalid tipe returns 400",
			method:       "PATCH",
			path:         "/venue-areas/1",
			body:         `{"tipe":"balcony"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueArea zero kapasitas returns 400",
			method:       "PATCH",
			path:         "/venue-areas/1",
			body:         `{"kapasitas":0}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueArea negative kapasitas returns 400",
			method:       "PATCH",
			path:         "/venue-areas/1",
			body:         `{"kapasitas":-1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueArea partial kapasitas reaches DB guard 500",
			method:       "PATCH",
			path:         "/venue-areas/1",
			body:         `{"kapasitas":250}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// DELETE
		{
			name:         "DeleteVenueArea invalid id returns 400",
			method:       "DELETE",
			path:         "/venue-areas/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenueArea zero id returns 400",
			method:       "DELETE",
			path:         "/venue-areas/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenueArea valid id reaches DB guard 500",
			method:       "DELETE",
			path:         "/venue-areas/1",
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

type stubVenueAreaDBState struct {
	venueExists         bool
	areaExists          bool
	dupAreaCount        int64
	eventTicketCount    int64
	maxEventTicketKuota int64
	seatCount           int64
	deleteCalled        atomic.Int64
	lastUpdate          string
}

var stubVenueAreaDriverCounter atomic.Int64

type stubVenueAreaDriver struct {
	state *stubVenueAreaDBState
}

func (d *stubVenueAreaDriver) Open(_ string) (driver.Conn, error) {
	return &stubVenueAreaConn{state: d.state}, nil
}

type stubVenueAreaConn struct {
	state *stubVenueAreaDBState
}

func (c *stubVenueAreaConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubVenueAreaConn) Close() error              { return nil }
func (c *stubVenueAreaConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

type stubVenueAreaTx struct{}

func (t *stubVenueAreaTx) Commit() error   { return nil }
func (t *stubVenueAreaTx) Rollback() error { return nil }

func (c *stubVenueAreaConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "delete from") {
		c.state.deleteCalled.Add(1)
	}
	if strings.Contains(qLower, "update ") {
		c.state.lastUpdate = query
	}
	return driver.RowsAffected(1), nil
}

func (c *stubVenueAreaConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "venues"`) {
		if !c.state.venueExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "nama", "alamat", "kota", "kapasitas_total", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "GBK", "Jl. Pintu Satu", "Jakarta", int64(77000), time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) {
		if strings.Contains(qLower, "max(") {
			return &stubGenericRows{cols: []string{"coalesce"}, rows: [][]driver.Value{{c.state.maxEventTicketKuota}}}, nil
		}
		if strings.Contains(qLower, "count(") {
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.eventTicketCount}}}, nil
		}
		return &stubGenericRows{cols: []string{"id"}}, nil
	}
	if strings.Contains(qLower, `from "venue_seats"`) {
		if strings.Contains(qLower, "count(") {
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.seatCount}}}, nil
		}
		return &stubGenericRows{cols: []string{"id", "venue_area_id", "nomor_kursi", "baris", "created_at"}}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		if strings.Contains(qLower, "count(") {
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.dupAreaCount}}}, nil
		}
		if !c.state.areaExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas", "created_at"},
			rows: [][]driver.Value{{int64(1), int64(1), "Festival A", "standing", int64(500), time.Now()}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

type stubGenericRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubGenericRows) Columns() []string { return r.cols }
func (r *stubGenericRows) Close() error      { return nil }
func (r *stubGenericRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func setupStubVenueAreaDB(t *testing.T, state *stubVenueAreaDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_venue_area_pg_%d", stubVenueAreaDriverCounter.Add(1))
	sql.Register(driverName, &stubVenueAreaDriver{state: state})

	sqlDB, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("failed to open stub sql.DB: %v", err)
	}

	gormDB, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("failed to open stub gorm.DB: %v", err)
	}

	prevDB := config.DB
	config.DB = gormDB
	t.Cleanup(func() {
		config.DB = prevDB
		_ = sqlDB.Close()
	})
}

func TestVenueAreaControllers_BranchingWithStubDB(t *testing.T) {
	t.Run("Venue not found returns 404 on GetVenueAreas and CreateVenueArea", func(t *testing.T) {
		setupStubVenueAreaDB(t, &stubVenueAreaDBState{venueExists: false})

		app := fiber.New()
		app.Get("/venues/:venueId/areas", GetVenueAreas)
		app.Post("/venues/:venueId/areas", CreateVenueArea)

		respGet, _ := app.Test(httptest.NewRequest("GET", "/venues/999/areas", nil))
		if respGet.StatusCode != fiber.StatusNotFound {
			t.Errorf("GetVenueAreas missing venue = %d, expected 404", respGet.StatusCode)
		}

		reqPost := httptest.NewRequest("POST", "/venues/999/areas", strings.NewReader(`{"nama_area":"VIP","tipe":"seating","kapasitas":100}`))
		reqPost.Header.Set("Content-Type", "application/json")
		respPost, _ := app.Test(reqPost)
		if respPost.StatusCode != fiber.StatusNotFound {
			t.Errorf("CreateVenueArea missing venue = %d, expected 404", respPost.StatusCode)
		}
	})

	t.Run("Area not found returns 404 on GET/PUT/PATCH/DELETE", func(t *testing.T) {
		setupStubVenueAreaDB(t, &stubVenueAreaDBState{areaExists: false})

		app := fiber.New()
		app.Get("/venue-areas/:id", GetVenueAreaByID)
		app.Put("/venue-areas/:id", UpdateVenueArea)
		app.Patch("/venue-areas/:id", PatchVenueArea)
		app.Delete("/venue-areas/:id", DeleteVenueArea)

		reqs := []struct {
			method string
			path   string
			body   string
		}{
			{"GET", "/venue-areas/999", ""},
			{"PUT", "/venue-areas/999", `{"nama_area":"VIP","tipe":"seating","kapasitas":100}`},
			{"PATCH", "/venue-areas/999", `{"kapasitas":200}`},
			{"DELETE", "/venue-areas/999", ""},
		}
		for _, r := range reqs {
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			if r.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusNotFound {
				t.Errorf("%s %s missing area = %d, expected 404", r.method, r.path, resp.StatusCode)
			}
		}
	})

	t.Run("Duplicate nama_area returns 409 on CreateVenueArea and PatchVenueArea", func(t *testing.T) {
		setupStubVenueAreaDB(t, &stubVenueAreaDBState{
			venueExists:  true,
			areaExists:   true,
			dupAreaCount: 1,
		})

		app := fiber.New()
		app.Post("/venues/:venueId/areas", CreateVenueArea)
		app.Patch("/venue-areas/:id", PatchVenueArea)

		reqPost := httptest.NewRequest("POST", "/venues/1/areas", strings.NewReader(`{"nama_area":"Festival A","tipe":"standing","kapasitas":500}`))
		reqPost.Header.Set("Content-Type", "application/json")
		respPost, _ := app.Test(reqPost)
		if respPost.StatusCode != fiber.StatusConflict {
			t.Errorf("CreateVenueArea duplicate nama_area = %d, expected 409", respPost.StatusCode)
		}

		reqPatch := httptest.NewRequest("PATCH", "/venue-areas/1", strings.NewReader(`{"nama_area":"VIP"}`))
		reqPatch.Header.Set("Content-Type", "application/json")
		respPatch, _ := app.Test(reqPatch)
		if respPatch.StatusCode != fiber.StatusConflict {
			t.Errorf("PatchVenueArea duplicate nama_area = %d, expected 409", respPatch.StatusCode)
		}
	})

	t.Run("PatchVenueArea partial update only updates sent fields without updated_at", func(t *testing.T) {
		state := &stubVenueAreaDBState{
			areaExists: true,
		}
		setupStubVenueAreaDB(t, state)

		app := fiber.New()
		app.Patch("/venue-areas/:id", PatchVenueArea)

		reqPatch := httptest.NewRequest("PATCH", "/venue-areas/1", strings.NewReader(`{"kapasitas":750}`))
		reqPatch.Header.Set("Content-Type", "application/json")
		respPatch, _ := app.Test(reqPatch)
		if respPatch.StatusCode != fiber.StatusOK {
			t.Fatalf("PatchVenueArea partial update = %d, expected 200", respPatch.StatusCode)
		}
		updateLower := strings.ToLower(state.lastUpdate)
		if strings.Contains(updateLower, "updated_at") {
			t.Errorf("PATCH update SQL must not reference updated_at: %s", state.lastUpdate)
		}
		if strings.Contains(updateLower, "nama_area") || strings.Contains(updateLower, "tipe") {
			t.Errorf("PATCH update SQL must only update kapasitas: %s", state.lastUpdate)
		}
	})

	t.Run("DeleteVenueArea returns 409 and does not delete when seats exist", func(t *testing.T) {
		state := &stubVenueAreaDBState{
			areaExists: true,
			seatCount:  12,
		}
		setupStubVenueAreaDB(t, state)

		app := fiber.New()
		app.Delete("/venue-areas/:id", DeleteVenueArea)

		resp, _ := app.Test(httptest.NewRequest("DELETE", "/venue-areas/1", nil))
		if resp.StatusCode != fiber.StatusConflict {
			t.Errorf("DeleteVenueArea with seats = %d, expected 409", resp.StatusCode)
		}
		if state.deleteCalled.Load() != 0 {
			t.Errorf("expected 0 DELETE queries when seats exist, got %d", state.deleteCalled.Load())
		}
	})

	t.Run("DeleteVenueArea returns 409 and does not delete when used by event_tickets", func(t *testing.T) {
		state := &stubVenueAreaDBState{
			areaExists:       true,
			eventTicketCount: 2,
			seatCount:        0,
		}
		setupStubVenueAreaDB(t, state)

		app := fiber.New()
		app.Delete("/venue-areas/:id", DeleteVenueArea)

		resp, err := app.Test(httptest.NewRequest("DELETE", "/venue-areas/1", nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusConflict {
			t.Errorf("DeleteVenueArea with event_tickets = %d, expected 409", resp.StatusCode)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		var errResp models.ErrorResponse
		if err := json.Unmarshal(bodyBytes, &errResp); err != nil {
			t.Fatalf("failed unmarshaling error response: %v", err)
		}
		expectedMsg := "Area venue tidak dapat dihapus karena masih digunakan oleh tiket event"
		if errResp.Message != expectedMsg {
			t.Errorf("message = %q, expected %q", errResp.Message, expectedMsg)
		}
		if state.deleteCalled.Load() != 0 {
			t.Errorf("expected 0 DELETE queries when event_tickets exist, got %d", state.deleteCalled.Load())
		}
	})

	t.Run("DeleteVenueArea deletes area when no event_tickets and no seats exist", func(t *testing.T) {
		state := &stubVenueAreaDBState{
			areaExists:       true,
			eventTicketCount: 0,
			seatCount:        0,
		}
		setupStubVenueAreaDB(t, state)

		app := fiber.New()
		app.Delete("/venue-areas/:id", DeleteVenueArea)

		resp, err := app.Test(httptest.NewRequest("DELETE", "/venue-areas/1", nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusOK {
			t.Errorf("DeleteVenueArea clean = %d, expected 200", resp.StatusCode)
		}
		if state.deleteCalled.Load() != 1 {
			t.Errorf("expected 1 DELETE query when clean, got %d", state.deleteCalled.Load())
		}
	})

	t.Run("UpdateVenueArea and PatchVenueArea enforce capacity >= MAX(event_tickets.kuota)", func(t *testing.T) {
		expectedConflictMsg := "Kapasitas area tidak boleh lebih kecil dari kuota tiket event yang sudah terdaftar"
		cases := []struct {
			name         string
			method       string
			body         string
			maxKuota     int64
			expectedCode int
			expectedMsg  string
		}{
			{
				name:         "PUT kapasitas below max kuota returns 409",
				method:       "PUT",
				body:         `{"nama_area":"Festival A","tipe":"standing","kapasitas":150}`,
				maxKuota:     200,
				expectedCode: fiber.StatusConflict,
				expectedMsg:  expectedConflictMsg,
			},
			{
				name:         "PATCH kapasitas below max kuota returns 409",
				method:       "PATCH",
				body:         `{"kapasitas":199}`,
				maxKuota:     200,
				expectedCode: fiber.StatusConflict,
				expectedMsg:  expectedConflictMsg,
			},
			{
				name:         "PUT kapasitas equal to max kuota returns 200",
				method:       "PUT",
				body:         `{"nama_area":"Festival A","tipe":"standing","kapasitas":200}`,
				maxKuota:     200,
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "PATCH kapasitas equal to max kuota returns 200",
				method:       "PATCH",
				body:         `{"kapasitas":200}`,
				maxKuota:     200,
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "PATCH kapasitas above max kuota returns 200",
				method:       "PATCH",
				body:         `{"kapasitas":300}`,
				maxKuota:     200,
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "PUT without event tickets allows any positive kapasitas",
				method:       "PUT",
				body:         `{"nama_area":"Festival A","tipe":"standing","kapasitas":50}`,
				maxKuota:     0,
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "PATCH without event tickets allows any positive kapasitas",
				method:       "PATCH",
				body:         `{"kapasitas":50}`,
				maxKuota:     0,
				expectedCode: fiber.StatusOK,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				state := &stubVenueAreaDBState{
					areaExists:          true,
					maxEventTicketKuota: tc.maxKuota,
				}
				setupStubVenueAreaDB(t, state)

				app := fiber.New()
				app.Put("/venue-areas/:id", UpdateVenueArea)
				app.Patch("/venue-areas/:id", PatchVenueArea)

				req := httptest.NewRequest(tc.method, "/venue-areas/1", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				bodyBytes, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != tc.expectedCode {
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(bodyBytes))
				}
				if tc.expectedMsg != "" {
					var errResp models.ErrorResponse
					if err := json.Unmarshal(bodyBytes, &errResp); err != nil {
						t.Fatalf("unmarshal error: %v", err)
					}
					if errResp.Message != tc.expectedMsg {
						t.Errorf("message = %q, expected %q", errResp.Message, tc.expectedMsg)
					}
				}
			})
		}
	})
}

func TestVenueAreaRoutes_Authorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token on write routes", func(t *testing.T) {
		app := fiber.New()
		app.Post("/venues/:venueId/areas", middleware.Protected, middleware.AdminOnly, CreateVenueArea)
		app.Put("/venue-areas/:id", middleware.Protected, middleware.AdminOnly, UpdateVenueArea)
		app.Patch("/venue-areas/:id", middleware.Protected, middleware.AdminOnly, PatchVenueArea)
		app.Delete("/venue-areas/:id", middleware.Protected, middleware.AdminOnly, DeleteVenueArea)

		reqs := []struct {
			method string
			path   string
			body   string
		}{
			{"POST", "/venues/1/areas", `{"nama_area":"VIP","tipe":"seating","kapasitas":100}`},
			{"PUT", "/venue-areas/1", `{"nama_area":"VIP","tipe":"seating","kapasitas":100}`},
			{"PATCH", "/venue-areas/1", `{"kapasitas":150}`},
			{"DELETE", "/venue-areas/1", ""},
		}
		for _, r := range reqs {
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			if r.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, _ := app.Test(req)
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
			{"Customer POST forbidden 403", "customer", "POST", "/venues/1/areas", `{}`, fiber.StatusForbidden},
			{"Organizer POST forbidden 403", "organizer", "POST", "/venues/1/areas", `{}`, fiber.StatusForbidden},
			{"Organizer PATCH forbidden 403", "organizer", "PATCH", "/venue-areas/1", `{}`, fiber.StatusForbidden},
			{"Customer DELETE forbidden 403", "customer", "DELETE", "/venue-areas/1", "", fiber.StatusForbidden},
			{"Admin POST passes AdminOnly and hits validation 400", "admin", "POST", "/venues/1/areas", `{}`, fiber.StatusBadRequest},
			{"Superadmin PATCH passes AdminOnly and hits validation 400", "superadmin", "PATCH", "/venue-areas/1", `{}`, fiber.StatusBadRequest},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userRole", tc.role)
					return c.Next()
				})
				app.Post("/venues/:venueId/areas", middleware.AdminOnly, CreateVenueArea)
				app.Put("/venue-areas/:id", middleware.AdminOnly, UpdateVenueArea)
				app.Patch("/venue-areas/:id", middleware.AdminOnly, PatchVenueArea)
				app.Delete("/venue-areas/:id", middleware.AdminOnly, DeleteVenueArea)

				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				if tc.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}
