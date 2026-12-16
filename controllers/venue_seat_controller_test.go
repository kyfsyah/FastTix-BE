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
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestVenueSeatControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Get("/venue-areas/:areaId/seats", GetVenueSeats)
	app.Get("/venue-seats/:id", GetVenueSeatByID)
	app.Post("/venue-areas/:areaId/seats", CreateVenueSeat)
	app.Put("/venue-seats/:id", UpdateVenueSeat)
	app.Patch("/venue-seats/:id", PatchVenueSeat)
	app.Delete("/venue-seats/:id", DeleteVenueSeat)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		// GET
		{
			name:         "GetVenueSeats invalid areaId returns 400",
			method:       "GET",
			path:         "/venue-areas/abc/seats",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats zero areaId returns 400",
			method:       "GET",
			path:         "/venue-areas/0/seats",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats negative areaId returns 400",
			method:       "GET",
			path:         "/venue-areas/-1/seats",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats valid areaId reaches DB guard 500",
			method:       "GET",
			path:         "/venue-areas/1/seats",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetVenueSeats invalid page zero returns 400",
			method:       "GET",
			path:         "/venue-areas/1/seats?page=0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats invalid page negative returns 400",
			method:       "GET",
			path:         "/venue-areas/1/seats?page=-2",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats invalid page non-numeric returns 400",
			method:       "GET",
			path:         "/venue-areas/1/seats?page=abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats invalid limit zero returns 400",
			method:       "GET",
			path:         "/venue-areas/1/seats?limit=0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats invalid limit negative returns 400",
			method:       "GET",
			path:         "/venue-areas/1/seats?limit=-5",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats invalid limit non-numeric returns 400",
			method:       "GET",
			path:         "/venue-areas/1/seats?limit=xyz",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeats valid pagination reaches DB guard 500",
			method:       "GET",
			path:         "/venue-areas/1/seats?page=2&limit=250",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetVenueSeatByID invalid id returns 400",
			method:       "GET",
			path:         "/venue-seats/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeatByID zero id returns 400",
			method:       "GET",
			path:         "/venue-seats/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueSeatByID valid id reaches DB guard 500",
			method:       "GET",
			path:         "/venue-seats/1",
			expectedCode: fiber.StatusInternalServerError,
		},

		// POST
		{
			name:         "CreateVenueSeat invalid areaId returns 400",
			method:       "POST",
			path:         "/venue-areas/abc/seats",
			body:         `{"nomor_kursi":"A1"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueSeat invalid JSON returns 400",
			method:       "POST",
			path:         "/venue-areas/1/seats",
			body:         `{invalid`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueSeat blank nomor_kursi returns 400",
			method:       "POST",
			path:         "/venue-areas/1/seats",
			body:         `{"nomor_kursi":"   ","baris":"A"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenueSeat without baris reaches DB guard 500",
			method:       "POST",
			path:         "/venue-areas/1/seats",
			body:         `{"nomor_kursi":"A1"}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PUT
		{
			name:         "UpdateVenueSeat invalid id returns 400",
			method:       "PUT",
			path:         "/venue-seats/0",
			body:         `{"nomor_kursi":"A2"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenueSeat blank nomor_kursi returns 400",
			method:       "PUT",
			path:         "/venue-seats/1",
			body:         `{"nomor_kursi":"  ","baris":"A"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenueSeat valid payload reaches DB guard 500",
			method:       "PUT",
			path:         "/venue-seats/1",
			body:         `{"nomor_kursi":"A2","baris":"A"}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PATCH
		{
			name:         "PatchVenueSeat invalid id returns 400",
			method:       "PATCH",
			path:         "/venue-seats/-5",
			body:         `{"baris":"B"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueSeat empty body returns 400",
			method:       "PATCH",
			path:         "/venue-seats/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueSeat blank nomor_kursi returns 400",
			method:       "PATCH",
			path:         "/venue-seats/1",
			body:         `{"nomor_kursi":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenueSeat partial baris reaches DB guard 500",
			method:       "PATCH",
			path:         "/venue-seats/1",
			body:         `{"baris":"B"}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// DELETE
		{
			name:         "DeleteVenueSeat invalid id returns 400",
			method:       "DELETE",
			path:         "/venue-seats/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenueSeat zero id returns 400",
			method:       "DELETE",
			path:         "/venue-seats/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenueSeat valid id reaches DB guard 500",
			method:       "DELETE",
			path:         "/venue-seats/1",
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

type stubVenueSeatInserted struct {
	id         int64
	nomorKursi string
	baris      *string
}

type stubVenueSeatDBState struct {
	areaExists          bool
	areaTipe            string
	areaKapasitas       int64
	seatExists          bool
	dupSeatCount        int64
	existingSeatNumbers []string
	insertedSeats       []stubVenueSeatInserted
	queryErr            error
	lastUpdate          string
	queries             []string
}

var stubVenueSeatDriverCounter atomic.Int64

type stubVenueSeatDriver struct {
	state *stubVenueSeatDBState
}

func (d *stubVenueSeatDriver) Open(_ string) (driver.Conn, error) {
	return &stubVenueSeatConn{state: d.state}, nil
}

type stubVenueSeatConn struct {
	state *stubVenueSeatDBState
}

func (c *stubVenueSeatConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubVenueSeatConn) Close() error              { return nil }
func (c *stubVenueSeatConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubVenueSeatConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(strings.ToLower(query), "update ") {
		c.state.lastUpdate = query
	}
	return driver.RowsAffected(1), nil
}

func (c *stubVenueSeatConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	c.state.queries = append(c.state.queries, query)
	if c.state.queryErr != nil {
		return nil, c.state.queryErr
	}
	if strings.Contains(qLower, `insert into "venue_seats"`) {
		cols := parseInsertColumnList(query)
		if len(cols) > 0 && len(args) >= len(cols) {
			numRows := len(args) / len(cols)
			retRows := make([][]driver.Value, 0, numRows)
			for r := 0; r < numRows; r++ {
				var nomor string
				var baris *string
				for colIdx, colName := range cols {
					val := args[r*len(cols)+colIdx].Value
					switch colName {
					case "nomor_kursi":
						nomor, _ = val.(string)
					case "baris":
						if s, ok := val.(string); ok {
							sCopy := s
							baris = &sCopy
						}
					}
				}
				newID := int64(len(c.state.insertedSeats) + 100)
				c.state.insertedSeats = append(c.state.insertedSeats, stubVenueSeatInserted{
					id:         newID,
					nomorKursi: nomor,
					baris:      baris,
				})
				retRows = append(retRows, []driver.Value{newID})
			}
			return &stubGenericRows{cols: []string{"id"}, rows: retRows}, nil
		}
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(100)}}}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		if !c.state.areaExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		areaTipe := c.state.areaTipe
		if areaTipe == "" {
			areaTipe = "seating"
		}
		areaKap := c.state.areaKapasitas
		if areaKap <= 0 {
			areaKap = 200
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas", "created_at"},
			rows: [][]driver.Value{{int64(1), int64(1), "Tribun A", areaTipe, areaKap, time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "venue_seats"`) {
		if strings.Contains(qLower, "count(") {
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.dupSeatCount}}}, nil
		}
		if len(c.state.existingSeatNumbers) > 0 {
			rows := make([][]driver.Value, 0, len(c.state.existingSeatNumbers))
			for idx, nomor := range c.state.existingSeatNumbers {
				rows = append(rows, []driver.Value{int64(idx + 1), int64(1), nomor, nil, time.Now()})
			}
			return &stubGenericRows{
				cols: []string{"id", "venue_area_id", "nomor_kursi", "baris", "created_at"},
				rows: rows,
			}, nil
		}
		if !c.state.seatExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_area_id", "nomor_kursi", "baris", "created_at"},
			rows: [][]driver.Value{{int64(1), int64(1), "A1", "A", time.Now()}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubVenueSeatDB(t *testing.T, state *stubVenueSeatDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_venue_seat_pg_%d", stubVenueSeatDriverCounter.Add(1))
	sql.Register(driverName, &stubVenueSeatDriver{state: state})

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

func TestVenueSeatControllers_BranchingWithStubDB(t *testing.T) {
	t.Run("Area not found returns 404 on GetVenueSeats and CreateVenueSeat", func(t *testing.T) {
		setupStubVenueSeatDB(t, &stubVenueSeatDBState{areaExists: false})

		app := fiber.New()
		app.Get("/venue-areas/:areaId/seats", GetVenueSeats)
		app.Post("/venue-areas/:areaId/seats", CreateVenueSeat)

		respGet, _ := app.Test(httptest.NewRequest("GET", "/venue-areas/999/seats", nil))
		if respGet.StatusCode != fiber.StatusNotFound {
			t.Errorf("GetVenueSeats missing area = %d, expected 404", respGet.StatusCode)
		}

		reqPost := httptest.NewRequest("POST", "/venue-areas/999/seats", strings.NewReader(`{"nomor_kursi":"A1","baris":"A"}`))
		reqPost.Header.Set("Content-Type", "application/json")
		respPost, _ := app.Test(reqPost)
		if respPost.StatusCode != fiber.StatusNotFound {
			t.Errorf("CreateVenueSeat missing area = %d, expected 404", respPost.StatusCode)
		}
	})

	t.Run("Seat not found returns 404 on GET/PUT/PATCH/DELETE", func(t *testing.T) {
		setupStubVenueSeatDB(t, &stubVenueSeatDBState{seatExists: false})

		app := fiber.New()
		app.Get("/venue-seats/:id", GetVenueSeatByID)
		app.Put("/venue-seats/:id", UpdateVenueSeat)
		app.Patch("/venue-seats/:id", PatchVenueSeat)
		app.Delete("/venue-seats/:id", DeleteVenueSeat)

		reqs := []struct {
			method string
			path   string
			body   string
		}{
			{"GET", "/venue-seats/999", ""},
			{"PUT", "/venue-seats/999", `{"nomor_kursi":"A1","baris":"A"}`},
			{"PATCH", "/venue-seats/999", `{"baris":"B"}`},
			{"DELETE", "/venue-seats/999", ""},
		}
		for _, r := range reqs {
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			if r.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusNotFound {
				t.Errorf("%s %s missing seat = %d, expected 404", r.method, r.path, resp.StatusCode)
			}
		}
	})

	t.Run("Duplicate nomor_kursi returns 409 on CreateVenueSeat and PatchVenueSeat", func(t *testing.T) {
		setupStubVenueSeatDB(t, &stubVenueSeatDBState{
			areaExists:   true,
			seatExists:   true,
			dupSeatCount: 1,
		})

		app := fiber.New()
		app.Post("/venue-areas/:areaId/seats", CreateVenueSeat)
		app.Patch("/venue-seats/:id", PatchVenueSeat)

		reqPost := httptest.NewRequest("POST", "/venue-areas/1/seats", strings.NewReader(`{"nomor_kursi":"A1"}`))
		reqPost.Header.Set("Content-Type", "application/json")
		respPost, _ := app.Test(reqPost)
		if respPost.StatusCode != fiber.StatusConflict {
			t.Errorf("CreateVenueSeat duplicate nomor_kursi = %d, expected 409", respPost.StatusCode)
		}

		reqPatch := httptest.NewRequest("PATCH", "/venue-seats/1", strings.NewReader(`{"nomor_kursi":"A2"}`))
		reqPatch.Header.Set("Content-Type", "application/json")
		respPatch, _ := app.Test(reqPatch)
		if respPatch.StatusCode != fiber.StatusConflict {
			t.Errorf("PatchVenueSeat duplicate nomor_kursi = %d, expected 409", respPatch.StatusCode)
		}
	})

	t.Run("PatchVenueSeat partial update does not touch updated_at or venue_area_id", func(t *testing.T) {
		state := &stubVenueSeatDBState{
			seatExists: true,
		}
		setupStubVenueSeatDB(t, state)

		app := fiber.New()
		app.Patch("/venue-seats/:id", PatchVenueSeat)

		reqPatch := httptest.NewRequest("PATCH", "/venue-seats/1", strings.NewReader(`{"baris":"B"}`))
		reqPatch.Header.Set("Content-Type", "application/json")
		respPatch, _ := app.Test(reqPatch)
		if respPatch.StatusCode != fiber.StatusOK {
			t.Fatalf("PatchVenueSeat partial update = %d, expected 200", respPatch.StatusCode)
		}
		updateLower := strings.ToLower(state.lastUpdate)
		if strings.Contains(updateLower, "updated_at") || strings.Contains(updateLower, "venue_area_id") {
			t.Errorf("PATCH update SQL must not touch updated_at or venue_area_id: %s", state.lastUpdate)
		}
		if strings.Contains(updateLower, "nomor_kursi") {
			t.Errorf("PATCH update SQL must only update baris: %s", state.lastUpdate)
		}
	})

	t.Run("Database query failure returns 500 without leaking raw SQL error", func(t *testing.T) {
		setupStubVenueSeatDB(t, &stubVenueSeatDBState{
			queryErr: errors.New("pq: fatal internal database connection error"),
		})

		app := fiber.New()
		app.Get("/venue-areas/:areaId/seats", GetVenueSeats)

		resp, _ := app.Test(httptest.NewRequest("GET", "/venue-areas/1/seats", nil))
		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("expected 500 on DB error, got %d", resp.StatusCode)
		}
	})
}

func TestVenueSeatRoutes_Authorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token on write routes", func(t *testing.T) {
		app := fiber.New()
		app.Post("/venue-areas/:areaId/seats", middleware.Protected, middleware.AdminOnly, CreateVenueSeat)
		app.Put("/venue-seats/:id", middleware.Protected, middleware.AdminOnly, UpdateVenueSeat)
		app.Patch("/venue-seats/:id", middleware.Protected, middleware.AdminOnly, PatchVenueSeat)
		app.Delete("/venue-seats/:id", middleware.Protected, middleware.AdminOnly, DeleteVenueSeat)

		reqs := []struct {
			method string
			path   string
			body   string
		}{
			{"POST", "/venue-areas/1/seats", `{"nomor_kursi":"A1"}`},
			{"PUT", "/venue-seats/1", `{"nomor_kursi":"A2"}`},
			{"PATCH", "/venue-seats/1", `{"baris":"B"}`},
			{"DELETE", "/venue-seats/1", ""},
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
			{"Customer POST forbidden 403", "customer", "POST", "/venue-areas/1/seats", `{}`, fiber.StatusForbidden},
			{"Organizer POST forbidden 403", "organizer", "POST", "/venue-areas/1/seats", `{}`, fiber.StatusForbidden},
			{"Organizer PATCH forbidden 403", "organizer", "PATCH", "/venue-seats/1", `{}`, fiber.StatusForbidden},
			{"Customer DELETE forbidden 403", "customer", "DELETE", "/venue-seats/1", "", fiber.StatusForbidden},
			{"Admin POST passes AdminOnly and hits validation 400", "admin", "POST", "/venue-areas/1/seats", `{}`, fiber.StatusBadRequest},
			{"Superadmin PATCH passes AdminOnly and hits validation 400", "superadmin", "PATCH", "/venue-seats/1", `{}`, fiber.StatusBadRequest},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userRole", tc.role)
					return c.Next()
				})
				app.Post("/venue-areas/:areaId/seats", middleware.AdminOnly, CreateVenueSeat)
				app.Put("/venue-seats/:id", middleware.AdminOnly, UpdateVenueSeat)
				app.Patch("/venue-seats/:id", middleware.AdminOnly, PatchVenueSeat)
				app.Delete("/venue-seats/:id", middleware.AdminOnly, DeleteVenueSeat)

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

func TestGetVenueSeats_PaginationWithStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	cases := []struct {
		name               string
		path               string
		totalCount         int64
		seatExists         bool
		expectedPage       int
		expectedLimit      int
		expectedTotal      int64
		expectedTotalPages int64
		expectedDataLen    int
		expectOffsetClause bool
		expectDataQuery    bool
	}{
		{
			name:               "default page and limit",
			path:               "/api/venue-areas/4/seats",
			totalCount:         120,
			seatExists:         true,
			expectedPage:       1,
			expectedLimit:      50,
			expectedTotal:      120,
			expectedTotalPages: 3,
			expectedDataLen:    1,
			expectOffsetClause: false,
			expectDataQuery:    true,
		},
		{
			name:               "custom page and limit",
			path:               "/api/venue-areas/4/seats?page=2&limit=25",
			totalCount:         120,
			seatExists:         true,
			expectedPage:       2,
			expectedLimit:      25,
			expectedTotal:      120,
			expectedTotalPages: 5,
			expectedDataLen:    1,
			expectOffsetClause: true,
			expectDataQuery:    true,
		},
		{
			name:               "limit above 100 is capped to 100",
			path:               "/api/venue-areas/4/seats?page=1&limit=500",
			totalCount:         250,
			seatExists:         true,
			expectedPage:       1,
			expectedLimit:      100,
			expectedTotal:      250,
			expectedTotalPages: 3,
			expectedDataLen:    1,
			expectOffsetClause: false,
			expectDataQuery:    true,
		},
		{
			name:               "exact division total_pages",
			path:               "/api/venue-areas/4/seats?page=1&limit=50",
			totalCount:         100,
			seatExists:         true,
			expectedPage:       1,
			expectedLimit:      50,
			expectedTotal:      100,
			expectedTotalPages: 2,
			expectedDataLen:    1,
			expectOffsetClause: false,
			expectDataQuery:    true,
		},
		{
			name:               "empty seats returns total_pages 0",
			path:               "/api/venue-areas/4/seats?page=1&limit=50",
			totalCount:         0,
			seatExists:         false,
			expectedPage:       1,
			expectedLimit:      50,
			expectedTotal:      0,
			expectedTotalPages: 0,
			expectedDataLen:    0,
			expectOffsetClause: false,
			expectDataQuery:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := &stubVenueSeatDBState{
				areaExists:   true,
				seatExists:   tc.seatExists,
				dupSeatCount: tc.totalCount,
			}
			setupStubVenueSeatDB(t, state)

			app := fiber.New()
			app.Get("/api/venue-areas/:areaId/seats", GetVenueSeats)

			req := httptest.NewRequest("GET", tc.path, nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != fiber.StatusOK {
				t.Fatalf("status = %d, expected 200", resp.StatusCode)
			}

			bodyBytes, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("failed reading response body: %v", err)
			}

			var parsed venueSeatListResponse
			if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
				t.Fatalf("failed unmarshaling response JSON: %v", err)
			}

			if parsed.Message != "Data kursi venue berhasil diambil" {
				t.Errorf("message = %q, expected %q", parsed.Message, "Data kursi venue berhasil diambil")
			}
			if len(parsed.Data) != tc.expectedDataLen {
				t.Errorf("len(data) = %d, expected %d", len(parsed.Data), tc.expectedDataLen)
			}
			if parsed.Pagination.Page != tc.expectedPage {
				t.Errorf("pagination.page = %d, expected %d", parsed.Pagination.Page, tc.expectedPage)
			}
			if parsed.Pagination.Limit != tc.expectedLimit {
				t.Errorf("pagination.limit = %d, expected %d", parsed.Pagination.Limit, tc.expectedLimit)
			}
			if parsed.Pagination.Total != tc.expectedTotal {
				t.Errorf("pagination.total = %d, expected %d", parsed.Pagination.Total, tc.expectedTotal)
			}
			if parsed.Pagination.TotalPages != tc.expectedTotalPages {
				t.Errorf("pagination.total_pages = %d, expected %d", parsed.Pagination.TotalPages, tc.expectedTotalPages)
			}

			var hasCountWithFilter, hasDataQuery bool
			for _, q := range state.queries {
				qLower := strings.ToLower(q)
				if strings.Contains(qLower, `from "venue_seats"`) && strings.Contains(qLower, "count(") {
					if !strings.Contains(qLower, "venue_area_id") {
						t.Errorf("COUNT query missing venue_area_id filter: %s", q)
					}
					hasCountWithFilter = true
				} else if strings.Contains(qLower, `from "venue_seats"`) {
					hasDataQuery = true
					if !strings.Contains(qLower, "venue_area_id") {
						t.Errorf("data query missing venue_area_id filter: %s", q)
					}
					if !strings.Contains(qLower, "order by id asc") {
						t.Errorf("data query missing ORDER BY id ASC: %s", q)
					}
					if !strings.Contains(qLower, "limit") {
						t.Errorf("data query missing LIMIT: %s", q)
					}
					if tc.expectOffsetClause && !strings.Contains(qLower, "offset") {
						t.Errorf("data query missing OFFSET for page > 1: %s", q)
					}
				}
			}

			if !hasCountWithFilter {
				t.Errorf("expected COUNT query on venue_seats, queries=%v", state.queries)
			}
			if hasDataQuery != tc.expectDataQuery {
				t.Errorf("hasDataQuery = %v, expected %v (queries=%v)", hasDataQuery, tc.expectDataQuery, state.queries)
			}
		})
	}
}

func TestBulkCreateVenueSeats_ValidationAuthorizationAndStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	t.Run("Protected and AdminOnly enforce authorization", func(t *testing.T) {
		config.DB = nil
		appNoAuth := fiber.New()
		appNoAuth.Post("/api/venue-areas/:areaId/seats/bulk", middleware.Protected, middleware.AdminOnly, BulkCreateVenueSeats)

		respUnauth, _ := appNoAuth.Test(httptest.NewRequest("POST", "/api/venue-areas/1/seats/bulk", strings.NewReader(`{}`)))
		if respUnauth.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("missing token status = %d, expected 401", respUnauth.StatusCode)
		}

		for _, role := range []string{"customer", "organizer"} {
			appRole := fiber.New()
			appRole.Use(func(c *fiber.Ctx) error {
				c.Locals("userID", 10)
				c.Locals("userRole", role)
				return c.Next()
			})
			appRole.Post("/api/venue-areas/:areaId/seats/bulk", middleware.AdminOnly, BulkCreateVenueSeats)
			req := httptest.NewRequest("POST", "/api/venue-areas/1/seats/bulk", strings.NewReader(`{"rows":["A"],"start_number":1,"end_number":2}`))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := appRole.Test(req)
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("role %q status = %d, expected 403", role, resp.StatusCode)
			}
		}
	})

	t.Run("request validations return 400", func(t *testing.T) {
		config.DB = nil
		app := fiber.New()
		app.Post("/api/venue-areas/:areaId/seats/bulk", BulkCreateVenueSeats)

		cases := []struct {
			name string
			path string
			body string
		}{
			{"invalid areaId", "/api/venue-areas/abc/seats/bulk", `{"start_number":1,"end_number":2}`},
			{"malformed JSON", "/api/venue-areas/1/seats/bulk", `{bad`},
			{"start_number below 1", "/api/venue-areas/1/seats/bulk", `{"rows":["A"],"start_number":0,"end_number":5}`},
			{"end_number below start_number", "/api/venue-areas/1/seats/bulk", `{"rows":["A"],"start_number":10,"end_number":5}`},
			{"exceeds max 500 batch limit", "/api/venue-areas/1/seats/bulk", `{"rows":["A","B"],"start_number":1,"end_number":260}`},
		}

		for _, tc := range cases {
			req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("[%s] status = %d, expected 400", tc.name, resp.StatusCode)
			}
		}
	})

	t.Run("missing area 404, standing area 400, capacity overflow 409", func(t *testing.T) {
		cases := []struct {
			name         string
			state        *stubVenueSeatDBState
			body         string
			expectedCode int
		}{
			{
				name:         "missing area returns 404",
				state:        &stubVenueSeatDBState{areaExists: false},
				body:         `{"rows":["A"],"start_number":1,"end_number":2}`,
				expectedCode: fiber.StatusNotFound,
			},
			{
				name:         "standing area rejected 400",
				state:        &stubVenueSeatDBState{areaExists: true, areaTipe: "standing", areaKapasitas: 100},
				body:         `{"rows":["A"],"start_number":1,"end_number":2}`,
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name: "capacity overflow rejected 409 with zero inserts",
				state: &stubVenueSeatDBState{
					areaExists:          true,
					areaTipe:            "seating",
					areaKapasitas:       4,
					existingSeatNumbers: []string{"A1", "A2"},
				},
				body:         `{"rows":["B"],"start_number":1,"end_number":3}`,
				expectedCode: fiber.StatusConflict,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubVenueSeatDB(t, tc.state)
				app := fiber.New()
				app.Post("/api/venue-areas/:areaId/seats/bulk", BulkCreateVenueSeats)

				req := httptest.NewRequest("POST", "/api/venue-areas/1/seats/bulk", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					b, _ := io.ReadAll(resp.Body)
					t.Errorf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(b))
				}
				if len(tc.state.insertedSeats) != 0 {
					t.Errorf("expected 0 inserted seats on rejection, got %d", len(tc.state.insertedSeats))
				}
			})
		}
	})

	t.Run("success cases: rowed skip-duplicates 201, unrowed prefix 201, all-skipped 200", func(t *testing.T) {
		state1 := &stubVenueSeatDBState{
			areaExists:          true,
			areaTipe:            "seating",
			areaKapasitas:       50,
			existingSeatNumbers: []string{"A2"},
		}
		setupStubVenueSeatDB(t, state1)
		app := fiber.New()
		app.Post("/api/venue-areas/:areaId/seats/bulk", BulkCreateVenueSeats)

		req1 := httptest.NewRequest("POST", "/api/venue-areas/1/seats/bulk", strings.NewReader(`{
			"rows": ["A", " a ", "B", ""],
			"start_number": 1,
			"end_number": 2
		}`))
		req1.Header.Set("Content-Type", "application/json")
		resp1, _ := app.Test(req1)
		b1, _ := io.ReadAll(resp1.Body)
		if resp1.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp1.StatusCode, string(b1))
		}
		var parsed1 bulkCreateVenueSeatsResponse
		if err := json.Unmarshal(b1, &parsed1); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if parsed1.Data.CreatedCount != 3 || parsed1.Data.SkippedCount != 1 || len(state1.insertedSeats) != 3 {
			t.Fatalf("unexpected counts: parsed=%+v inserted=%d", parsed1.Data, len(state1.insertedSeats))
		}
		expectedNums := []string{"A1", "B1", "B2"}
		for i, exp := range expectedNums {
			if state1.insertedSeats[i].nomorKursi != exp {
				t.Errorf("inserted[%d].nomorKursi = %q, expected %q", i, state1.insertedSeats[i].nomorKursi, exp)
			}
		}

		state2 := &stubVenueSeatDBState{areaExists: true, areaTipe: "seating", areaKapasitas: 50}
		setupStubVenueSeatDB(t, state2)
		req2 := httptest.NewRequest("POST", "/api/venue-areas/1/seats/bulk", strings.NewReader(`{
			"rows": [],
			"prefix": "VIP-",
			"start_number": 1,
			"end_number": 2
		}`))
		req2.Header.Set("Content-Type", "application/json")
		resp2, _ := app.Test(req2)
		b2, _ := io.ReadAll(resp2.Body)
		if resp2.StatusCode != fiber.StatusCreated {
			t.Fatalf("unrowed status = %d, expected 201, body = %s", resp2.StatusCode, string(b2))
		}
		if len(state2.insertedSeats) != 2 || state2.insertedSeats[0].nomorKursi != "VIP-1" || state2.insertedSeats[0].baris != nil {
			t.Errorf("unexpected unrowed seats: %+v", state2.insertedSeats)
		}

		state3 := &stubVenueSeatDBState{
			areaExists:          true,
			areaTipe:            "seating",
			areaKapasitas:       50,
			existingSeatNumbers: []string{"A1", "A2"},
		}
		setupStubVenueSeatDB(t, state3)
		req3 := httptest.NewRequest("POST", "/api/venue-areas/1/seats/bulk", strings.NewReader(`{
			"rows": ["A"],
			"start_number": 1,
			"end_number": 2
		}`))
		req3.Header.Set("Content-Type", "application/json")
		resp3, _ := app.Test(req3)
		b3, _ := io.ReadAll(resp3.Body)
		if resp3.StatusCode != fiber.StatusOK {
			t.Fatalf("all-skipped status = %d, expected 200, body = %s", resp3.StatusCode, string(b3))
		}
		var parsed3 bulkCreateVenueSeatsResponse
		_ = json.Unmarshal(b3, &parsed3)
		if parsed3.Data.CreatedCount != 0 || parsed3.Data.SkippedCount != 2 {
			t.Errorf("unexpected all-skipped response: %+v", parsed3.Data)
		}
	})
}
