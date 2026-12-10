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

func TestEventTicketControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Get("/events/:eventId/tickets", GetEventTickets)
	app.Get("/event-tickets/:id", GetEventTicketByID)
	app.Post("/events/:eventId/tickets", CreateEventTicket)
	app.Put("/event-tickets/:id", UpdateEventTicket)
	app.Patch("/event-tickets/:id", UpdateEventTicket)
	app.Delete("/event-tickets/:id", DeleteEventTicket)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		// A. Validasi ID & DB guards (GET)
		{
			name:         "GetEventTickets invalid eventId abc returns 400",
			method:       "GET",
			path:         "/events/abc/tickets",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetEventTickets zero eventId returns 400",
			method:       "GET",
			path:         "/events/0/tickets",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetEventTickets negative eventId returns 400",
			method:       "GET",
			path:         "/events/-1/tickets",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetEventTickets valid eventId without token reaches DB guard 500",
			method:       "GET",
			path:         "/events/1/tickets",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetEventTicketByID invalid id abc returns 400",
			method:       "GET",
			path:         "/event-tickets/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetEventTicketByID zero id returns 400",
			method:       "GET",
			path:         "/event-tickets/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetEventTicketByID negative id returns 400",
			method:       "GET",
			path:         "/event-tickets/-5",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetEventTicketByID valid id without token reaches DB guard 500",
			method:       "GET",
			path:         "/event-tickets/1",
			expectedCode: fiber.StatusInternalServerError,
		},

		// B. Create validation
		{
			name:         "CreateEventTicket invalid eventId abc returns 400",
			method:       "POST",
			path:         "/events/abc/tickets",
			body:         `{"kategori_id":1,"harga":100000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket zero eventId returns 400",
			method:       "POST",
			path:         "/events/0/tickets",
			body:         `{"kategori_id":1,"harga":100000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket negative eventId returns 400",
			method:       "POST",
			path:         "/events/-1/tickets",
			body:         `{"kategori_id":1,"harga":100000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket invalid JSON returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{invalid`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket missing kategori_id returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"harga":100000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket zero kategori_id returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":0,"harga":100000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket negative kategori_id returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":-2,"harga":100000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket missing venue_area_id returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":150000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket zero venue_area_id returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"venue_area_id":0,"harga":150000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket negative venue_area_id returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"venue_area_id":-3,"harga":150000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket whole rupiah harga 150000 reaches DB guard 500",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"venue_area_id":1,"harga":150000,"kuota":50}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "CreateEventTicket negative harga -1 returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":-1,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket negative harga -50000 returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":-50000,"kuota":50}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket missing kuota returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":100000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket negative kuota -1 returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":100000,"kuota":-1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket negative kuota -10 returns 400",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":100000,"kuota":-10}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateEventTicket valid harga 0 and kuota 0 reaches DB guard 500",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"venue_area_id":1,"harga":0,"kuota":0}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "CreateEventTicket valid payload with extra terjual reaches DB guard 500",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"venue_area_id":1,"harga":150000,"kuota":100,"terjual":99}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// C. Update validation (PUT & PATCH)
		{
			name:         "UpdateEventTicket PUT invalid id abc returns 400",
			method:       "PUT",
			path:         "/event-tickets/abc",
			body:         `{"harga":120000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PATCH zero id returns 400",
			method:       "PATCH",
			path:         "/event-tickets/0",
			body:         `{"kuota":80}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PUT negative id returns 400",
			method:       "PUT",
			path:         "/event-tickets/-1",
			body:         `{"kuota":80}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PUT invalid JSON returns 400",
			method:       "PUT",
			path:         "/event-tickets/1",
			body:         `{invalid`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PATCH empty body returns 400",
			method:       "PATCH",
			path:         "/event-tickets/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PATCH only forbidden fields returns 400",
			method:       "PATCH",
			path:         "/event-tickets/1",
			body:         `{"terjual":10,"event_id":2,"id":99,"created_at":"2026-01-01T00:00:00Z"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PUT zero kategori_id returns 400",
			method:       "PUT",
			path:         "/event-tickets/1",
			body:         `{"kategori_id":0}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PATCH negative kategori_id returns 400",
			method:       "PATCH",
			path:         "/event-tickets/1",
			body:         `{"kategori_id":-1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PUT zero venue_area_id returns 400",
			method:       "PUT",
			path:         "/event-tickets/1",
			body:         `{"venue_area_id":0}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PATCH negative venue_area_id returns 400",
			method:       "PATCH",
			path:         "/event-tickets/1",
			body:         `{"venue_area_id":-2}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PUT negative harga returns 400",
			method:       "PUT",
			path:         "/event-tickets/1",
			body:         `{"harga":-1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PATCH negative harga -50000 returns 400",
			method:       "PATCH",
			path:         "/event-tickets/1",
			body:         `{"harga":-50000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PATCH negative kuota returns 400",
			method:       "PATCH",
			path:         "/event-tickets/1",
			body:         `{"kuota":-1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateEventTicket PUT valid harga 0 reaches DB guard 500",
			method:       "PUT",
			path:         "/event-tickets/1",
			body:         `{"harga":0}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "UpdateEventTicket PATCH valid kuota 50 reaches DB guard 500",
			method:       "PATCH",
			path:         "/event-tickets/1",
			body:         `{"kuota":50}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// D. Delete validation
		{
			name:         "DeleteEventTicket invalid id abc returns 400",
			method:       "DELETE",
			path:         "/event-tickets/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteEventTicket zero id returns 400",
			method:       "DELETE",
			path:         "/event-tickets/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteEventTicket negative id returns 400",
			method:       "DELETE",
			path:         "/event-tickets/-1",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteEventTicket valid id reaches DB guard 500",
			method:       "DELETE",
			path:         "/event-tickets/1",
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

func TestEventTicketRequestStructs_IgnoreProtectedFields(t *testing.T) {
	raw := `{
		"id": 999,
		"event_id": 888,
		"terjual": 50,
		"created_at": "2026-01-01T00:00:00Z",
		"kategori_id": 2,
		"venue_area_id": 7,
		"harga": 250000,
		"kuota": 100
	}`

	var createReq createEventTicketRequest
	if err := json.Unmarshal([]byte(raw), &createReq); err != nil {
		t.Fatalf("failed to unmarshal createEventTicketRequest: %v", err)
	}
	if createReq.KategoriID == nil || *createReq.KategoriID != 2 {
		t.Errorf("expected KategoriID=2, got %v", createReq.KategoriID)
	}
	if createReq.VenueAreaID == nil || *createReq.VenueAreaID != 7 {
		t.Errorf("expected VenueAreaID=7, got %v", createReq.VenueAreaID)
	}
	if createReq.Harga != 250000 {
		t.Errorf("expected Harga=250000, got %v", createReq.Harga)
	}
	if createReq.Kuota == nil || *createReq.Kuota != 100 {
		t.Errorf("expected Kuota=100, got %v", createReq.Kuota)
	}

	var updateReq updateEventTicketRequest
	if err := json.Unmarshal([]byte(raw), &updateReq); err != nil {
		t.Fatalf("failed to unmarshal updateEventTicketRequest: %v", err)
	}
	if updateReq.KategoriID == nil || *updateReq.KategoriID != 2 {
		t.Errorf("expected KategoriID=2, got %v", updateReq.KategoriID)
	}
	if updateReq.VenueAreaID == nil || *updateReq.VenueAreaID != 7 {
		t.Errorf("expected VenueAreaID=7, got %v", updateReq.VenueAreaID)
	}
	if updateReq.Harga == nil || *updateReq.Harga != 250000 {
		t.Errorf("expected Harga=250000, got %v", updateReq.Harga)
	}
	if updateReq.Kuota == nil || *updateReq.Kuota != 100 {
		t.Errorf("expected Kuota=100, got %v", updateReq.Kuota)
	}
}

func TestEventTicketRoutes_MiddlewareAuthorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected middleware rejects missing Authorization on write routes", func(t *testing.T) {
		app := fiber.New()
		app.Post("/events/:eventId/tickets", middleware.Protected, middleware.AdminOrOrganizer, CreateEventTicket)
		app.Put("/event-tickets/:id", middleware.Protected, middleware.AdminOrOrganizer, UpdateEventTicket)
		app.Patch("/event-tickets/:id", middleware.Protected, middleware.AdminOrOrganizer, UpdateEventTicket)
		app.Delete("/event-tickets/:id", middleware.Protected, middleware.AdminOrOrganizer, DeleteEventTicket)

		writeReqs := []struct {
			method string
			path   string
			body   string
		}{
			{"POST", "/events/1/tickets", `{"kategori_id":1,"harga":100000,"kuota":10}`},
			{"PUT", "/event-tickets/1", `{"harga":120000}`},
			{"PATCH", "/event-tickets/1", `{"kuota":20}`},
			{"DELETE", "/event-tickets/1", ""},
		}

		for _, r := range writeReqs {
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

	t.Run("AdminOrOrganizer middleware enforces role checks", func(t *testing.T) {
		cases := []struct {
			name         string
			role         string
			method       string
			path         string
			body         string
			expectedCode int
		}{
			{
				name:         "No role context returns 401",
				role:         "",
				method:       "POST",
				path:         "/events/1/tickets",
				body:         `{}`,
				expectedCode: fiber.StatusUnauthorized,
			},
			{
				name:         "Customer POST forbidden 403",
				role:         "customer",
				method:       "POST",
				path:         "/events/1/tickets",
				body:         `{"kategori_id":1,"harga":100000,"kuota":10}`,
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "Customer PUT forbidden 403",
				role:         "customer",
				method:       "PUT",
				path:         "/event-tickets/1",
				body:         `{"harga":100000}`,
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "Customer PATCH forbidden 403",
				role:         "customer",
				method:       "PATCH",
				path:         "/event-tickets/1",
				body:         `{"kuota":20}`,
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "Customer DELETE forbidden 403",
				role:         "customer",
				method:       "DELETE",
				path:         "/event-tickets/1",
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "Admin passes AdminOrOrganizer and hits validation 400",
				role:         "admin",
				method:       "POST",
				path:         "/events/1/tickets",
				body:         `{}`,
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "Superadmin passes AdminOrOrganizer and hits validation 400",
				role:         "superadmin",
				method:       "PATCH",
				path:         "/event-tickets/1",
				body:         `{}`,
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "Organizer passes AdminOrOrganizer and hits validation 400",
				role:         "organizer",
				method:       "PUT",
				path:         "/event-tickets/1",
				body:         `{}`,
				expectedCode: fiber.StatusBadRequest,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					if tc.role != "" {
						c.Locals("userRole", tc.role)
						c.Locals("userID", 1)
					}
					return c.Next()
				})
				app.Post("/events/:eventId/tickets", middleware.AdminOrOrganizer, CreateEventTicket)
				app.Put("/event-tickets/:id", middleware.AdminOrOrganizer, UpdateEventTicket)
				app.Patch("/event-tickets/:id", middleware.AdminOrOrganizer, UpdateEventTicket)
				app.Delete("/event-tickets/:id", middleware.AdminOrOrganizer, DeleteEventTicket)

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

func TestAuthorizeEventTicketWrite_UnitRules(t *testing.T) {
	orgID := 10

	cases := []struct {
		name         string
		userID       int
		userRole     string
		event        models.Event
		allowedRoles []string
		expectedCode int
	}{
		{
			name:         "Unauthenticated context returns 401",
			userID:       0,
			userRole:     "",
			event:        models.Event{ID: 1, OrganizerID: &orgID},
			allowedRoles: []string{"owner", "admin"},
			expectedCode: fiber.StatusUnauthorized,
		},
		{
			name:         "Customer role returns 403",
			userID:       5,
			userRole:     "customer",
			event:        models.Event{ID: 1, OrganizerID: &orgID},
			allowedRoles: []string{"owner", "admin", "event_manager", "ticketing"},
			expectedCode: fiber.StatusForbidden,
		},
		{
			name:         "Global admin allowed on any event even without OrganizerID",
			userID:       1,
			userRole:     "admin",
			event:        models.Event{ID: 1, OrganizerID: nil},
			allowedRoles: []string{"owner", "admin"},
			expectedCode: 0,
		},
		{
			name:         "Global superadmin allowed on any event",
			userID:       2,
			userRole:     "superadmin",
			event:        models.Event{ID: 1, OrganizerID: &orgID},
			allowedRoles: []string{"owner", "admin"},
			expectedCode: 0,
		},
		{
			name:         "Organizer rejected 403 on event with nil OrganizerID",
			userID:       3,
			userRole:     "organizer",
			event:        models.Event{ID: 1, OrganizerID: nil},
			allowedRoles: []string{"owner", "admin", "event_manager", "ticketing"},
			expectedCode: fiber.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotCode int
			app := fiber.New()
			app.Get("/check", func(c *fiber.Ctx) error {
				if tc.userID > 0 {
					c.Locals("userID", tc.userID)
				}
				if tc.userRole != "" {
					c.Locals("userRole", tc.userRole)
				}
				gotCode, _ = authorizeEventTicketWrite(c, &tc.event, tc.allowedRoles...)
				return c.SendStatus(fiber.StatusOK)
			})

			req := httptest.NewRequest("GET", "/check", nil)
			if _, err := app.Test(req); err != nil {
				t.Fatalf("app.Test error: %v", err)
			}
			if gotCode != tc.expectedCode {
				t.Errorf("[%s] code = %d, expected %d", tc.name, gotCode, tc.expectedCode)
			}
		})
	}
}

func TestEventTicketHarga_Int64JSON(t *testing.T) {
	t.Run("JSON unmarshal whole, zero, and negative int64 harga", func(t *testing.T) {
		cases := []struct {
			body     string
			expected int64
		}{
			{`{"kategori_id":1,"harga":150000,"kuota":100}`, 150000},
			{`{"kategori_id":1,"harga":0,"kuota":10}`, 0},
			{`{"kategori_id":1,"harga":-1000,"kuota":10}`, -1000},
		}

		for _, tc := range cases {
			var cReq createEventTicketRequest
			if err := json.Unmarshal([]byte(tc.body), &cReq); err != nil {
				t.Fatalf("unmarshal createEventTicketRequest error: %v", err)
			}
			if cReq.Harga != tc.expected {
				t.Errorf("createReq.Harga = %d, expected %d", cReq.Harga, tc.expected)
			}

			var uReq updateEventTicketRequest
			if err := json.Unmarshal([]byte(tc.body), &uReq); err != nil {
				t.Fatalf("unmarshal updateEventTicketRequest error: %v", err)
			}
			if uReq.Harga == nil || *uReq.Harga != tc.expected {
				t.Errorf("updateReq.Harga = %v, expected %d", uReq.Harga, tc.expected)
			}
		}
	})

	t.Run("JSON marshal response sends harga as integer number", func(t *testing.T) {
		ticket := models.EventTicket{
			ID:         1,
			EventID:    10,
			KategoriID: 2,
			Harga:      150000,
			Kuota:      100,
			Terjual:    0,
		}

		resp := eventTicketResponse{
			Message: "Detail tiket event berhasil diambil",
			Data:    &ticket,
		}
		rawJSON, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("Marshal error: %v", err)
		}

		if !strings.Contains(string(rawJSON), `"harga":150000`) {
			t.Errorf("expected JSON to contain integer \"harga\":150000, got %s", string(rawJSON))
		}

		var decoded struct {
			Message string `json:"message"`
			Data    struct {
				Harga int64 `json:"harga"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawJSON, &decoded); err != nil {
			t.Fatalf("Unmarshal round-trip error: %v", err)
		}
		if decoded.Data.Harga != 150000 {
			t.Errorf("round-trip harga = %d, expected 150000", decoded.Data.Harga)
		}
	})
}

type stubEventTicketDBState struct {
	eventVenueID     *int64
	categoryExists   bool
	areaExists       bool
	areaID           int64
	areaVenueID      int64
	areaCapacity     int64
	ticketExists     bool
	ticketAreaID     int64
	ticketTerjual    int64
	dupKategoriCount int64
	dupAreaCount     int64
}

var stubEventTicketDriverCounter atomic.Int64

type stubEventTicketDriver struct {
	state *stubEventTicketDBState
}

func (d *stubEventTicketDriver) Open(_ string) (driver.Conn, error) {
	return &stubEventTicketConn{state: d.state}, nil
}

type stubEventTicketConn struct {
	state *stubEventTicketDBState
}

func (c *stubEventTicketConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubEventTicketConn) Close() error              { return nil }
func (c *stubEventTicketConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubEventTicketConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(strings.ToLower(query), `update "event_tickets"`) {
		for _, a := range args {
			if v, ok := a.Value.(int64); ok && v == 5 {
				c.state.ticketAreaID = 5
			}
		}
	}
	return driver.RowsAffected(1), nil
}

func (c *stubEventTicketConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, "insert into \"event_tickets\"") {
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(1)}}}, nil
	}
	if strings.Contains(qLower, `from "events"`) {
		var venueVal driver.Value
		if c.state.eventVenueID != nil {
			venueVal = *c.state.eventVenueID
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "status", "penjualan_dibuka", "venue_id", "category_id", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "Konser Test", "upcoming", true, venueVal, int64(1), time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "ticket_categories"`) {
		if !c.state.categoryExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_kategori", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "VIP", time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		if !c.state.areaExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		areaID := c.state.areaID
		if areaID == 0 {
			areaID = 4
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas", "created_at"},
			rows: [][]driver.Value{{areaID, c.state.areaVenueID, "VIP Zone", "seating", c.state.areaCapacity, time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) {
		if strings.Contains(qLower, "count(") {
			if strings.Contains(qLower, "venue_area_id") {
				return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.dupAreaCount}}}, nil
			}
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.dupKategoriCount}}}, nil
		}
		if !c.state.ticketExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		ticketAreaID := c.state.ticketAreaID
		if ticketAreaID == 0 {
			ticketAreaID = 4
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), int64(1), int64(1), ticketAreaID, int64(250000), int64(100), c.state.ticketTerjual, time.Now(), time.Now()}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubEventTicketDB(t *testing.T, state *stubEventTicketDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_event_ticket_pg_%d", stubEventTicketDriverCounter.Add(1))
	sql.Register(driverName, &stubEventTicketDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("failed opening stub sql DB: %v", err)
	}
	gormDB, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("failed opening stub gorm DB: %v", err)
	}
	config.DB = gormDB
	t.Cleanup(func() { _ = sqlDB.Close() })
}

func TestEventTicketControllers_VenueAreaWithStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	venueID1 := int64(10)

	t.Run("CreateEventTicket validation and success", func(t *testing.T) {
		cases := []struct {
			name         string
			body         string
			state        stubEventTicketDBState
			expectedCode int
			checkArea    bool
		}{
			{
				name:         "event without venue_id returns 400",
				body:         `{"kategori_id":1,"venue_area_id":4,"harga":250000,"kuota":50}`,
				state:        stubEventTicketDBState{eventVenueID: nil},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "venue area not found returns 400",
				body:         `{"kategori_id":1,"venue_area_id":99,"harga":250000,"kuota":50}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, categoryExists: true, areaExists: false},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "venue area belongs to different venue returns 400",
				body:         `{"kategori_id":1,"venue_area_id":4,"harga":250000,"kuota":50}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, categoryExists: true, areaExists: true, areaID: 4, areaVenueID: 99, areaCapacity: 200},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "kuota exceeds venue area capacity returns 400",
				body:         `{"kategori_id":1,"venue_area_id":4,"harga":250000,"kuota":250}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, categoryExists: true, areaExists: true, areaID: 4, areaVenueID: 10, areaCapacity: 200},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "duplicate venue_area_id in same event returns 409",
				body:         `{"kategori_id":1,"venue_area_id":4,"harga":250000,"kuota":50}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, categoryExists: true, areaExists: true, areaID: 4, areaVenueID: 10, areaCapacity: 200, dupAreaCount: 1},
				expectedCode: fiber.StatusConflict,
			},
			{
				name:         "same kategori_id with different venue_area_id in same event returns 201",
				body:         `{"kategori_id":1,"venue_area_id":4,"harga":250000,"kuota":100}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, categoryExists: true, areaExists: true, areaID: 4, areaVenueID: 10, areaCapacity: 200, dupKategoriCount: 1, dupAreaCount: 0, ticketExists: true, ticketAreaID: 4},
				expectedCode: fiber.StatusCreated,
				checkArea:    true,
			},
			{
				name:         "valid create returns 201 with venue_area",
				body:         `{"kategori_id":1,"venue_area_id":4,"harga":250000,"kuota":100}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, categoryExists: true, areaExists: true, areaID: 4, areaVenueID: 10, areaCapacity: 200, ticketExists: true, ticketAreaID: 4},
				expectedCode: fiber.StatusCreated,
				checkArea:    true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubEventTicketDB(t, &tc.state)
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userID", 1)
					c.Locals("userRole", "admin")
					return c.Next()
				})
				app.Post("/events/:eventId/tickets", CreateEventTicket)

				req := httptest.NewRequest("POST", "/events/1/tickets", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp.StatusCode != tc.expectedCode {
					bodyBytes, _ := io.ReadAll(resp.Body)
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(bodyBytes))
				}
				if tc.checkArea {
					bodyBytes, _ := io.ReadAll(resp.Body)
					var parsed eventTicketResponse
					if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
						t.Fatalf("unmarshal error: %v", err)
					}
					if parsed.Data == nil || parsed.Data.VenueAreaID != 4 || parsed.Data.VenueArea == nil || parsed.Data.VenueArea.NamaArea != "VIP Zone" {
						t.Errorf("expected VenueAreaID=4 and preloaded VenueArea, got %+v", parsed.Data)
					}
				}
			})
		}
	})

	t.Run("UpdateEventTicket and PATCH venue_area rules", func(t *testing.T) {
		cases := []struct {
			name         string
			method       string
			body         string
			state        stubEventTicketDBState
			expectedCode int
			checkArea    bool
		}{
			{
				name:         "change venue_area when terjual > 0 returns 409",
				method:       "PATCH",
				body:         `{"venue_area_id":5}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, ticketExists: true, ticketAreaID: 4, ticketTerjual: 3, areaExists: true, areaID: 5, areaVenueID: 10, areaCapacity: 200},
				expectedCode: fiber.StatusConflict,
			},
			{
				name:         "change venue_area to different venue returns 400",
				method:       "PUT",
				body:         `{"venue_area_id":5,"kuota":50}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, ticketExists: true, ticketAreaID: 4, ticketTerjual: 0, areaExists: true, areaID: 5, areaVenueID: 99, areaCapacity: 200},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "change venue_area to already used area returns 409",
				method:       "PATCH",
				body:         `{"venue_area_id":5}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, ticketExists: true, ticketAreaID: 4, ticketTerjual: 0, areaExists: true, areaID: 5, areaVenueID: 10, areaCapacity: 200, dupAreaCount: 1},
				expectedCode: fiber.StatusConflict,
			},
			{
				name:         "update kuota above area capacity returns 400",
				method:       "PATCH",
				body:         `{"kuota":300}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, ticketExists: true, ticketAreaID: 4, ticketTerjual: 0, areaExists: true, areaID: 4, areaVenueID: 10, areaCapacity: 200},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "update kuota below terjual returns 400",
				method:       "PATCH",
				body:         `{"kuota":2}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, ticketExists: true, ticketAreaID: 4, ticketTerjual: 5, areaExists: true, areaID: 4, areaVenueID: 10, areaCapacity: 200},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "update to same kategori_id used by another ticket on different area returns 200",
				method:       "PATCH",
				body:         `{"kategori_id":2}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, ticketExists: true, ticketAreaID: 4, ticketTerjual: 0, categoryExists: true, areaExists: true, areaID: 4, areaVenueID: 10, areaCapacity: 200, dupKategoriCount: 1, dupAreaCount: 0},
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "valid update venue_area when terjual == 0 returns 200 with venue_area",
				method:       "PATCH",
				body:         `{"venue_area_id":5,"kuota":150}`,
				state:        stubEventTicketDBState{eventVenueID: &venueID1, ticketExists: true, ticketAreaID: 4, ticketTerjual: 0, categoryExists: true, areaExists: true, areaID: 5, areaVenueID: 10, areaCapacity: 200},
				expectedCode: fiber.StatusOK,
				checkArea:    true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubEventTicketDB(t, &tc.state)
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userID", 1)
					c.Locals("userRole", "admin")
					return c.Next()
				})
				app.Put("/event-tickets/:id", UpdateEventTicket)
				app.Patch("/event-tickets/:id", UpdateEventTicket)

				req := httptest.NewRequest(tc.method, "/event-tickets/1", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp.StatusCode != tc.expectedCode {
					bodyBytes, _ := io.ReadAll(resp.Body)
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(bodyBytes))
				}
				if tc.checkArea {
					bodyBytes, _ := io.ReadAll(resp.Body)
					var parsed eventTicketResponse
					if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
						t.Fatalf("unmarshal error: %v", err)
					}
					if parsed.Data == nil || parsed.Data.VenueArea == nil || parsed.Data.VenueArea.ID != 5 {
						t.Errorf("expected preloaded VenueArea ID=5, got %+v", parsed.Data)
					}
				}
			})
		}
	})

	t.Run("GetEventTickets and GetEventTicketByID preload VenueArea", func(t *testing.T) {
		state := stubEventTicketDBState{
			eventVenueID:   &venueID1,
			categoryExists: true,
			areaExists:     true,
			areaID:         4,
			areaVenueID:    10,
			areaCapacity:   200,
			ticketExists:   true,
			ticketAreaID:   4,
		}
		setupStubEventTicketDB(t, &state)

		app := fiber.New()
		app.Get("/events/:eventId/tickets", GetEventTickets)
		app.Get("/event-tickets/:id", GetEventTicketByID)

		respList, err := app.Test(httptest.NewRequest("GET", "/events/1/tickets", nil))
		if err != nil || respList.StatusCode != fiber.StatusOK {
			t.Fatalf("GET list status = %d, err = %v", respList.StatusCode, err)
		}
		listBytes, _ := io.ReadAll(respList.Body)
		var listParsed eventTicketListResponse
		if err := json.Unmarshal(listBytes, &listParsed); err != nil {
			t.Fatalf("unmarshal list error: %v", err)
		}
		if len(listParsed.Data) != 1 || listParsed.Data[0].VenueArea == nil || listParsed.Data[0].VenueArea.ID != 4 {
			t.Errorf("expected list item with preloaded VenueArea ID=4, got %+v", listParsed.Data)
		}

		respDetail, err := app.Test(httptest.NewRequest("GET", "/event-tickets/1", nil))
		if err != nil || respDetail.StatusCode != fiber.StatusOK {
			t.Fatalf("GET detail status = %d, err = %v", respDetail.StatusCode, err)
		}
		detailBytes, _ := io.ReadAll(respDetail.Body)
		var detailParsed eventTicketResponse
		if err := json.Unmarshal(detailBytes, &detailParsed); err != nil {
			t.Fatalf("unmarshal detail error: %v", err)
		}
		if detailParsed.Data == nil || detailParsed.Data.VenueArea == nil || detailParsed.Data.VenueArea.ID != 4 {
			t.Errorf("expected detail with preloaded VenueArea ID=4, got %+v", detailParsed.Data)
		}
	})
}
