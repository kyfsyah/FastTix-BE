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
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type stubEventUpdateDBState struct {
	currentVenueID int64
	updatedVenueID int64
	ticketCount    int64
}

var stubEventUpdateDriverCounter atomic.Int64

type stubEventUpdateDriver struct {
	state *stubEventUpdateDBState
}

func (d *stubEventUpdateDriver) Open(_ string) (driver.Conn, error) {
	return &stubEventUpdateConn{state: d.state}, nil
}

type stubEventUpdateConn struct {
	state *stubEventUpdateDBState
}

func (c *stubEventUpdateConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubEventUpdateConn) Close() error              { return nil }
func (c *stubEventUpdateConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubEventUpdateConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(strings.ToLower(query), `update "events"`) && c.state.updatedVenueID == 0 {
		c.state.updatedVenueID = c.state.currentVenueID
	}
	return driver.RowsAffected(1), nil
}

func (c *stubEventUpdateConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) && strings.Contains(qLower, "count(") {
		return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.ticketCount}}}, nil
	}
	if strings.Contains(qLower, `from "events"`) {
		venueID := c.state.currentVenueID
		if c.state.updatedVenueID > 0 {
			venueID = c.state.updatedVenueID
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "tanggal_mulai", "status", "penjualan_dibuka", "venue_id", "category_id", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "Konser Lama", time.Now(), "draft", false, venueID, int64(1), time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "venues"`) {
		venueID := c.state.currentVenueID
		if c.state.updatedVenueID > 0 {
			venueID = c.state.updatedVenueID
		}
		return &stubGenericRows{
			cols: []string{"id", "nama", "alamat", "kota", "kapasitas_total", "created_at", "updated_at"},
			rows: [][]driver.Value{{venueID, "Venue Test", "Jl. Test", "Jakarta", int64(1000), time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "event_categories"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama_kategori", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "Musik", time.Now(), time.Now()}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubEventUpdateDB(t *testing.T, state *stubEventUpdateDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_event_update_pg_%d", stubEventUpdateDriverCounter.Add(1))
	sql.Register(driverName, &stubEventUpdateDriver{state: state})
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

func TestUpdateEvent_VenueChangeProtection(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	cases := []struct {
		name            string
		body            string
		state           stubEventUpdateDBState
		expectedCode    int
		expectedMessage string
		expectedVenueID int64
	}{
		{
			name:            "event without tickets can change venue_id",
			body:            `{"venue_id":2}`,
			state:           stubEventUpdateDBState{currentVenueID: 1, updatedVenueID: 2, ticketCount: 0},
			expectedCode:    fiber.StatusOK,
			expectedVenueID: 2,
		},
		{
			name:            "event with tickets cannot change venue_id",
			body:            `{"venue_id":2}`,
			state:           stubEventUpdateDBState{currentVenueID: 1, ticketCount: 2},
			expectedCode:    fiber.StatusConflict,
			expectedMessage: "Venue event tidak dapat diubah karena sudah memiliki tiket event",
		},
		{
			name:            "event with tickets can update other fields without venue_id",
			body:            `{"nama_konser":"Konser Baru"}`,
			state:           stubEventUpdateDBState{currentVenueID: 1, ticketCount: 2},
			expectedCode:    fiber.StatusOK,
			expectedVenueID: 1,
		},
		{
			name:            "event with tickets can update other fields with same venue_id",
			body:            `{"nama_konser":"Konser Baru","venue_id":1}`,
			state:           stubEventUpdateDBState{currentVenueID: 1, ticketCount: 2},
			expectedCode:    fiber.StatusOK,
			expectedVenueID: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := tc.state
			setupStubEventUpdateDB(t, &state)

			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				c.Locals("userID", 1)
				c.Locals("userRole", "admin")
				return c.Next()
			})
			app.Put("/api/events/:id", UpdateEvent)

			req := httptest.NewRequest("PUT", "/api/events/1", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			bodyBytes, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.expectedCode {
				t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(bodyBytes))
			}

			if tc.expectedMessage != "" {
				var errResp models.ErrorResponse
				if err := json.Unmarshal(bodyBytes, &errResp); err != nil {
					t.Fatalf("failed unmarshaling error response: %v", err)
				}
				if errResp.Message != tc.expectedMessage {
					t.Errorf("message = %q, expected %q", errResp.Message, tc.expectedMessage)
				}
			}

			if tc.expectedVenueID > 0 {
				var okResp models.EventResponse
				if err := json.Unmarshal(bodyBytes, &okResp); err != nil {
					t.Fatalf("failed unmarshaling event response: %v", err)
				}
				if okResp.Data == nil || okResp.Data.VenueID == nil || *okResp.Data.VenueID != tc.expectedVenueID {
					t.Errorf("expected VenueID=%d, got %+v", tc.expectedVenueID, okResp.Data)
				}
			}
		})
	}
}
