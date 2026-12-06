package controllers

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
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
			name:         "CreateEventTicket whole rupiah harga 150000 reaches DB guard 500",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":150000,"kuota":50}`,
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
			body:         `{"kategori_id":1,"harga":0,"kuota":0}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "CreateEventTicket valid payload with extra terjual reaches DB guard 500",
			method:       "POST",
			path:         "/events/1/tickets",
			body:         `{"kategori_id":1,"harga":150000,"kuota":100,"terjual":99}`,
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
