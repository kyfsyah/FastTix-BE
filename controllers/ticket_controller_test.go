package controllers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"github.com/gofiber/fiber/v2"
)

func TestCustomerTickets_AuthorizationAndValidation(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token on ticket endpoints", func(t *testing.T) {
		app := fiber.New()
		app.Get("/api/orders/:id/tickets", middleware.Protected, GetMyOrderTickets)
		app.Get("/api/tickets/:identifier", middleware.Protected, GetMyTicketDetail)

		for _, path := range []string{"/api/orders/5/tickets", "/api/tickets/901", "/api/tickets/TIX-20261214-AAAA1111"} {
			resp, _ := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("GET %s without token = %d, expected 401", path, resp.StatusCode)
			}
		}
	})

	t.Run("non-customer roles (admin, superadmin, organizer) return 403 on ticket endpoints", func(t *testing.T) {
		for _, role := range []string{"admin", "superadmin", "organizer"} {
			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				c.Locals("userID", 1)
				c.Locals("userRole", role)
				return c.Next()
			})
			app.Get("/api/orders/:id/tickets", GetMyOrderTickets)
			app.Get("/api/tickets/:identifier", GetMyTicketDetail)

			for _, path := range []string{"/api/orders/5/tickets", "/api/tickets/901", "/api/tickets/TIX-20261214-AAAA1111"} {
				resp, _ := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
				if resp.StatusCode != fiber.StatusForbidden {
					t.Errorf("role %s GET %s status = %d, expected 403", role, path, resp.StatusCode)
				}
			}
		}
	})

	t.Run("invalid order ID and invalid ticket identifier return 400, valid params reach DB guard 500", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Get("/api/orders/:id/tickets", GetMyOrderTickets)
		app.Get("/api/tickets/:identifier", GetMyTicketDetail)

		cases := []struct {
			name         string
			path         string
			expectedCode int
		}{
			{"invalid order id alpha", "/api/orders/abc/tickets", fiber.StatusBadRequest},
			{"zero order id", "/api/orders/0/tickets", fiber.StatusBadRequest},
			{"negative order id", "/api/orders/-1/tickets", fiber.StatusBadRequest},
			{"valid order id reaches DB guard", "/api/orders/5/tickets", fiber.StatusInternalServerError},
			{"zero ticket id", "/api/tickets/0", fiber.StatusBadRequest},
			{"negative ticket id", "/api/tickets/-5", fiber.StatusBadRequest},
			{"too short ticket code", "/api/tickets/A", fiber.StatusBadRequest},
			{"special chars in ticket identifier", "/api/tickets/TIX@BAD!", fiber.StatusBadRequest},
			{"encoded spaces in ticket identifier", "/api/tickets/bad%20code", fiber.StatusBadRequest},
			{"too long ticket code (>100 chars)", "/api/tickets/" + strings.Repeat("A", 101), fiber.StatusBadRequest},
			{"valid numeric ticket id reaches DB guard", "/api/tickets/901", fiber.StatusInternalServerError},
			{"valid ticket code reaches DB guard", "/api/tickets/TIX-20261214-AAAA1111", fiber.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp, _ := app.Test(httptest.NewRequest(http.MethodGet, tc.path, nil))
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] GET %s = %d, expected %d", tc.name, tc.path, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}

func TestCustomerTickets_WithStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	now := time.Now().UTC()
	paidAt := now.Add(-1 * time.Hour)
	exp := now.Add(15 * time.Minute)
	eventStart := now.Add(48 * time.Hour)
	eventEnd := eventStart.Add(3 * time.Hour)

	buildState := func() *stubOrderDBState {
		creatorID := int64(88)
		return &stubOrderDBState{
			tickets: map[int64]stubOrderTicketRow{
				4: {id: 4, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 100, terjual: 10},
			},
			eventsMap: map[int64]stubEventRow{
				1: {id: 1, namaKonser: "Konser FastTix Live", foto: "https://cdn.example.com/konser.jpg", tanggalMulai: eventStart, tanggalSelesai: &eventEnd, venueID: 10},
			},
			venuesMap: map[int64]stubVenueRow{
				10: {id: 10, nama: "Stadion Utama GBK", kota: "Jakarta"},
			},
			orders: []stubOrderRow{
				{
					id: 5, kodeOrder: "FTX-20261213-PAID0005", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 300000, adminFee: 15000, totalHarga: 315000,
					status: "paid", salesChannel: "online", createdBy: &creatorID, expiredAt: &exp, paidAt: &paidAt, createdAt: now, updatedAt: now,
				},
				{
					id: 6, kodeOrder: "FTX-20261213-PEND0006", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "pending", salesChannel: "online", expiredAt: &exp, createdAt: now, updatedAt: now,
				},
				{
					id: 7, kodeOrder: "FTX-20261213-EXPR0007", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "expired", salesChannel: "online", expiredAt: &paidAt, createdAt: now, updatedAt: now,
				},
				{
					id: 8, kodeOrder: "FTX-20261213-CANC0008", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "cancelled", salesChannel: "online", expiredAt: &paidAt, createdAt: now, updatedAt: now,
				},
				{
					id: 9, kodeOrder: "FTX-20261213-OTHER009", userID: 20,
					namaPemesan: "Siti", emailPemesan: "siti@example.com", noHP: "081288888888",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "paid", salesChannel: "online", expiredAt: &exp, paidAt: &paidAt, createdAt: now, updatedAt: now,
				},
			},
			orderItems: []stubOrderItemRow{
				{id: 21, orderID: 5, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 2, subtotal: 300000, createdAt: now},
				{id: 22, orderID: 6, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
				{id: 23, orderID: 7, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
				{id: 24, orderID: 8, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
				{id: 25, orderID: 9, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
			},
			ticketsList: []stubTicketRow{
				{id: 901, orderItemID: 21, kodeTiket: "TIX-20261214-AAAA1111", qrToken: "550e8400-e29b-41d4-a716-446655440001", status: "valid", issuedAt: &paidAt},
				{id: 902, orderItemID: 21, kodeTiket: "TIX-20261214-BBBB2222", qrToken: "550e8400-e29b-41d4-a716-446655440002", status: "valid", issuedAt: &paidAt},
				{id: 903, orderItemID: 22, kodeTiket: "TIX-20261214-PEND0003", qrToken: "550e8400-e29b-41d4-a716-446655440003", status: "valid", issuedAt: &paidAt},
				{id: 904, orderItemID: 23, kodeTiket: "TIX-20261214-EXPR0004", qrToken: "550e8400-e29b-41d4-a716-446655440004", status: "valid", issuedAt: &paidAt},
				{id: 905, orderItemID: 24, kodeTiket: "TIX-20261214-CANC0005", qrToken: "550e8400-e29b-41d4-a716-446655440005", status: "valid", issuedAt: &paidAt},
				{id: 906, orderItemID: 25, kodeTiket: "TIX-20261214-OTHER006", qrToken: "550e8400-e29b-41d4-a716-446655440006", status: "valid", issuedAt: &paidAt},
			},
		}
	}

	newCustomerApp := func(userID int) *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Get("/api/orders/:id/tickets", GetMyOrderTickets)
		app.Get("/api/tickets/:identifier", GetMyTicketDetail)
		return app
	}

	t.Run("GET /api/orders/:id/tickets returns tickets for paid order, [] for non-paid, and 404 for other customer", func(t *testing.T) {
		state := buildState()
		setupStubOrderDB(t, state)
		app := newCustomerApp(10)

		// Paid order -> 200 with full ticket info & concert/venue metadata
		respPaid, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/5/tickets", nil))
		bPaid, _ := io.ReadAll(respPaid.Body)
		if respPaid.StatusCode != fiber.StatusOK {
			t.Fatalf("paid order tickets status = %d, expected 200, body = %s", respPaid.StatusCode, string(bPaid))
		}
		for _, forbidden := range []string{`"created_by"`, `"verified_by"`, `"notes"`, `"organizer"`, `"kuota"`, `"terjual"`} {
			if strings.Contains(string(bPaid), forbidden) {
				t.Errorf("ticket list leaked forbidden field %s: %s", forbidden, string(bPaid))
			}
		}
		var listRes customerTicketListResponse
		if err := json.Unmarshal(bPaid, &listRes); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if len(listRes.Data) != 2 {
			t.Fatalf("expected 2 tickets, got %d", len(listRes.Data))
		}
		if listRes.Data[0].KodeTiket != "TIX-20261214-AAAA1111" ||
			listRes.Data[0].QRToken == "" ||
			listRes.Data[0].Status != "valid" ||
			listRes.Data[0].NamaTiket != "VIP - Tribun A" ||
			listRes.Data[0].NamaKonser != "Konser FastTix Live" ||
			listRes.Data[0].NamaVenue != "Stadion Utama GBK" ||
			listRes.Data[0].TanggalMulai == nil {
			t.Errorf("unexpected ticket list DTO: %+v", listRes.Data[0])
		}

		// Non-paid orders (pending, expired, cancelled) -> 200 with [] and NO QR tokens
		for _, oid := range []string{"6", "7", "8"} {
			state.ticketsQueried = 0
			respNonPaid, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/"+oid+"/tickets", nil))
			bNonPaid, _ := io.ReadAll(respNonPaid.Body)
			if respNonPaid.StatusCode != fiber.StatusOK {
				t.Fatalf("non-paid order %s tickets status = %d, expected 200, body = %s", oid, respNonPaid.StatusCode, string(bNonPaid))
			}
			var emptyRes customerTicketListResponse
			_ = json.Unmarshal(bNonPaid, &emptyRes)
			if len(emptyRes.Data) != 0 || strings.Contains(string(bNonPaid), "qr_token") || state.ticketsQueried != 0 {
				t.Errorf("order %s must return [] without querying/exposing qr_token, got %s (queried=%d)", oid, string(bNonPaid), state.ticketsQueried)
			}
		}

		// Order owned by another customer -> 404
		respOther, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/9/tickets", nil))
		if respOther.StatusCode != fiber.StatusNotFound {
			t.Errorf("other customer order tickets status = %d, expected 404", respOther.StatusCode)
		}
	})

	t.Run("GET /api/tickets/:identifier supports ID and kode_tiket, rejects non-paid and other customer with 404", func(t *testing.T) {
		state := buildState()
		setupStubOrderDB(t, state)
		app := newCustomerApp(10)

		// Lookup by numeric ID
		respByID, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/tickets/901", nil))
		bByID, _ := io.ReadAll(respByID.Body)
		if respByID.StatusCode != fiber.StatusOK {
			t.Fatalf("GET /api/tickets/901 = %d, expected 200, body = %s", respByID.StatusCode, string(bByID))
		}
		for _, forbidden := range []string{`"created_by"`, `"verified_by"`, `"notes"`, `"organizer"`, `"kuota"`, `"terjual"`} {
			if strings.Contains(string(bByID), forbidden) {
				t.Errorf("ticket detail leaked forbidden field %s: %s", forbidden, string(bByID))
			}
		}
		var detailByID customerTicketDetailResponse
		if err := json.Unmarshal(bByID, &detailByID); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if detailByID.Data == nil || detailByID.Data.ID != 901 || detailByID.Data.KodeTiket != "TIX-20261214-AAAA1111" ||
			detailByID.Data.QRToken == "" || detailByID.Data.NamaKonser != "Konser FastTix Live" || detailByID.Data.NamaVenue != "Stadion Utama GBK" {
			t.Errorf("unexpected ticket detail by ID: %+v", detailByID.Data)
		}

		// Lookup by kode_tiket
		respByCode, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/tickets/TIX-20261214-BBBB2222", nil))
		bByCode, _ := io.ReadAll(respByCode.Body)
		if respByCode.StatusCode != fiber.StatusOK {
			t.Fatalf("GET /api/tickets/TIX-20261214-BBBB2222 = %d, expected 200, body = %s", respByCode.StatusCode, string(bByCode))
		}
		var detailByCode customerTicketDetailResponse
		_ = json.Unmarshal(bByCode, &detailByCode)
		if detailByCode.Data == nil || detailByCode.Data.ID != 902 || detailByCode.Data.QRToken == "" {
			t.Errorf("unexpected ticket detail by code: %+v", detailByCode.Data)
		}

		// Ticket belonging to another customer -> 404 (both by ID and by code)
		for _, path := range []string{"/api/tickets/906", "/api/tickets/TIX-20261214-OTHER006"} {
			respOther, _ := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
			if respOther.StatusCode != fiber.StatusNotFound {
				t.Errorf("other customer GET %s = %d, expected 404", path, respOther.StatusCode)
			}
		}

		// Tickets from non-paid orders (pending, expired, cancelled without payment) -> 404
		for _, path := range []string{
			"/api/tickets/903", "/api/tickets/TIX-20261214-PEND0003",
			"/api/tickets/904", "/api/tickets/TIX-20261214-EXPR0004",
			"/api/tickets/905", "/api/tickets/TIX-20261214-CANC0005",
		} {
			respNonPaid, _ := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
			if respNonPaid.StatusCode != fiber.StatusNotFound {
				t.Errorf("non-paid order ticket GET %s = %d, expected 404", path, respNonPaid.StatusCode)
			}
		}
	})
}

func TestCustomerCancelledPaidOrder_HidesQRAndExposesSanitizedRefund(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	now := time.Now().UTC()
	paidAt := now.Add(-2 * time.Hour)
	procAt := now.Add(-15 * time.Minute)
	eventStart := now.Add(48 * time.Hour)
	reason := "Hujan deras dan petir di venue"
	manualRef := "TRF-BCA-001"

	state := &stubOrderDBState{
		orderTotal: 1,
		tickets: map[int64]stubOrderTicketRow{
			4: {id: 4, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 100, terjual: 1},
		},
		eventsMap: map[int64]stubEventRow{
			1: {id: 1, namaKonser: "Konser Dibatalkan", status: "cancelled", tanggalMulai: eventStart, venueID: 10},
		},
		venuesMap: map[int64]stubVenueRow{
			10: {id: 10, nama: "Stadion Utama GBK", kota: "Jakarta"},
		},
		orders: []stubOrderRow{
			{
				id: 50, kodeOrder: "FTX-20261218-CANC50", userID: 10,
				namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
				subtotal: 150000, adminFee: 7500, totalHarga: 157500,
				status: "cancelled", salesChannel: "online", paidAt: &paidAt, createdAt: now, updatedAt: now,
			},
		},
		orderItems: []stubOrderItemRow{
			{id: 210, orderID: 50, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
		},
		ticketsList: []stubTicketRow{
			{id: 950, orderItemID: 210, kodeTiket: "TIX-CANC-950", qrToken: "550e8400-e29b-41d4-a716-446655440950", status: "cancelled", issuedAt: &paidAt},
		},
		refundsList: []stubRefundRow{
			{
				id: 88, orderID: 50, refundType: "organizer_cancellation", refundChannel: "midtrans",
				refundKey: "evt-1-ord-50-cancel", ticketAmount: 150000, adminFeeAmount: 7500,
				totalRefundAmount: 157500, status: "succeeded", reason: &reason, manualReference: &manualRef,
				requestedAt: now, processedAt: &procAt, createdAt: now,
			},
		},
	}
	setupStubOrderDB(t, state)

	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("userID", 10)
		c.Locals("userRole", "customer")
		return c.Next()
	})
	app.Get("/api/orders", GetMyOrders)
	app.Get("/api/orders/:id", GetMyOrderByID)
	app.Get("/api/orders/:id/tickets", GetMyOrderTickets)
	app.Get("/api/tickets/:identifier", GetMyTicketDetail)

	// 1. Order list & detail expose event.status == cancelled, sanitized refund, and masked qr_token
	respOrder, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/50", nil))
	bOrder, _ := io.ReadAll(respOrder.Body)
	if respOrder.StatusCode != fiber.StatusOK {
		t.Fatalf("GET /api/orders/50 status = %d, body = %s", respOrder.StatusCode, string(bOrder))
	}
	for _, forbidden := range []string{`"failure_reason"`, `"requested_by"`, `"processed_by"`, "550e8400-e29b-41d4-a716-446655440950"} {
		if strings.Contains(string(bOrder), forbidden) {
			t.Errorf("GET /api/orders/50 leaked sensitive/QR field %s: %s", forbidden, string(bOrder))
		}
	}
	var ordDetail customerOrderDetailResponse
	if err := json.Unmarshal(bOrder, &ordDetail); err != nil {
		t.Fatalf("unmarshal order detail error: %v", err)
	}
	if ordDetail.Data == nil || ordDetail.Data.Event == nil || ordDetail.Data.Event.Status != "cancelled" ||
		ordDetail.Data.Refund == nil || ordDetail.Data.Refund.RefundKey != "evt-1-ord-50-cancel" ||
		len(ordDetail.Data.Tickets) != 1 || ordDetail.Data.Tickets[0].QRToken != "" {
		t.Errorf("unexpected cancelled order detail: %+v", ordDetail.Data)
	}

	// 2. Order tickets & ticket detail expose event_status, refund, and empty qr_token
	respTix, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/50/tickets", nil))
	bTix, _ := io.ReadAll(respTix.Body)
	if respTix.StatusCode != fiber.StatusOK {
		t.Fatalf("GET /api/orders/50/tickets = %d, body = %s", respTix.StatusCode, string(bTix))
	}
	var tixList customerTicketListResponse
	_ = json.Unmarshal(bTix, &tixList)
	if len(tixList.Data) != 1 || tixList.Data[0].QRToken != "" || tixList.Data[0].EventStatus != "cancelled" || tixList.Data[0].Refund == nil {
		t.Errorf("unexpected cancelled ticket list DTO: %+v", tixList.Data)
	}

	respOne, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/tickets/950", nil))
	bOne, _ := io.ReadAll(respOne.Body)
	if respOne.StatusCode != fiber.StatusOK {
		t.Fatalf("GET /api/tickets/950 = %d, body = %s", respOne.StatusCode, string(bOne))
	}
	var oneTix customerTicketDetailResponse
	_ = json.Unmarshal(bOne, &oneTix)
	if oneTix.Data == nil || oneTix.Data.QRToken != "" || oneTix.Data.EventStatus != "cancelled" || oneTix.Data.Refund == nil {
		t.Errorf("unexpected cancelled ticket detail DTO: %+v", oneTix.Data)
	}
}
