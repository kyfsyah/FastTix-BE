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
	"sync"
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

type stubCheckInDBState struct {
	ticketRowLock sync.Mutex
	mu            sync.Mutex

	tickets      map[int64]*models.Ticket
	orderItems   map[int64]*models.OrderItem
	orders       map[int64]*models.Order
	eventTickets map[int]*models.EventTicket
	events       map[int]*models.Event
	organizers   map[int]*models.Organizer
	members      []*models.OrganizerMember
	refundItems  []*models.RefundItem
	venueSeats   map[int64]*models.VenueSeat

	holdDelayOnUpdate time.Duration
	updateTicketErr   error
	commitCount       atomic.Int64
	rollbackCount     atomic.Int64
}

func newDefaultStubCheckInState() *stubCheckInDBState {
	orgID := 1
	issuedAt := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	return &stubCheckInDBState{
		tickets: map[int64]*models.Ticket{
			10: {
				ID:          10,
				OrderItemID: 100,
				KodeTiket:   "TIX-20261215-ABCDEF1234567890",
				QRToken:     "550e8400-e29b-41d4-a716-446655440000",
				Status:      "valid",
				IssuedAt:    &issuedAt,
			},
		},
		orderItems: map[int64]*models.OrderItem{
			100: {
				ID:            100,
				OrderID:       1000,
				EventTicketID: 50,
				NamaTiket:     "VIP - Area VIP",
				Quantity:      1,
			},
		},
		orders: map[int64]*models.Order{
			1000: {
				ID:           1000,
				KodeOrder:    "ORD-1000",
				NamaPemesan:  "Budi Santoso",
				EmailPemesan: "budi@example.com",
				NoHP:         "081234567890",
				Status:       "paid",
			},
		},
		eventTickets: map[int]*models.EventTicket{
			50: {
				ID:          50,
				EventID:     7,
				KategoriID:  2,
				VenueAreaID: 2,
				Harga:       300000,
				Kuota:       100,
				Terjual:     5,
			},
		},
		events: map[int]*models.Event{
			7: {
				ID:          7,
				NamaKonser:  "FastTix Arena Concert",
				Status:      "upcoming",
				OrganizerID: &orgID,
			},
		},
		organizers: map[int]*models.Organizer{
			1: {
				ID:            1,
				NamaOrganizer: "FastTix Organizer 1",
				Status:        "active",
			},
			2: {
				ID:            2,
				NamaOrganizer: "FastTix Organizer 2",
				Status:        "active",
			},
		},
		members: []*models.OrganizerMember{
			{
				ID:          1,
				OrganizerID: 1,
				UserID:      101,
				Role:        "ticketing",
				Status:      "active",
			},
			{
				ID:          2,
				OrganizerID: 1,
				UserID:      102,
				Role:        "finance",
				Status:      "active",
			},
			{
				ID:          3,
				OrganizerID: 2,
				UserID:      201,
				Role:        "owner",
				Status:      "active",
			},
			{
				ID:          4,
				OrganizerID: 1,
				UserID:      103,
				Role:        "owner",
				Status:      "active",
			},
		},
	}
}

var stubCheckInDriverCounter atomic.Int64

type stubCheckInDriver struct {
	state *stubCheckInDBState
}

func (d *stubCheckInDriver) Open(_ string) (driver.Conn, error) {
	return &stubCheckInConn{state: d.state}, nil
}

type stubCheckInConn struct {
	state           *stubCheckInDBState
	holdsTicketLock bool
}

func (c *stubCheckInConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *stubCheckInConn) Close() error {
	if c.holdsTicketLock {
		c.holdsTicketLock = false
		c.state.ticketRowLock.Unlock()
	}
	return nil
}

func (c *stubCheckInConn) Begin() (driver.Tx, error) {
	return &stubCheckInTx{conn: c}, nil
}

type stubCheckInTx struct {
	conn *stubCheckInConn
}

func (tx *stubCheckInTx) Commit() error {
	tx.conn.state.commitCount.Add(1)
	if tx.conn.holdsTicketLock {
		tx.conn.holdsTicketLock = false
		tx.conn.state.ticketRowLock.Unlock()
	}
	return nil
}

func (tx *stubCheckInTx) Rollback() error {
	tx.conn.state.rollbackCount.Add(1)
	if tx.conn.holdsTicketLock {
		tx.conn.holdsTicketLock = false
		tx.conn.state.ticketRowLock.Unlock()
	}
	return nil
}

func (c *stubCheckInConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "tickets"`) {
		if c.state.holdDelayOnUpdate > 0 {
			time.Sleep(c.state.holdDelayOnUpdate)
		}

		c.state.mu.Lock()
		defer c.state.mu.Unlock()

		if c.state.updateTicketErr != nil {
			return nil, c.state.updateTicketErr
		}

		cols := parseSetColumns(query, args)
		rawID, ok := parseWhereClauseArg(reWhereIDArg, query, args)
		if !ok {
			return driver.RowsAffected(0), nil
		}
		targetID, ok := extractInt64FromDriverValue(rawID)
		if !ok {
			return driver.RowsAffected(0), nil
		}

		tk, exists := c.state.tickets[targetID]
		if !exists {
			return driver.RowsAffected(0), nil
		}
		if strings.Contains(qLower, "used_at is null") && tk.UsedAt != nil {
			return driver.RowsAffected(0), nil
		}
		if strings.Contains(qLower, "status =") && strings.ToLower(tk.Status) != "valid" {
			return driver.RowsAffected(0), nil
		}

		if statusVal, hasStatus := cols["status"].(string); hasStatus {
			tk.Status = statusVal
		}
		if usedAtVal, hasUsedAt := cols["used_at"].(time.Time); hasUsedAt {
			tCopy := usedAtVal
			tk.UsedAt = &tCopy
		}
		if updatedAtVal, hasUpdatedAt := cols["updated_at"].(time.Time); hasUpdatedAt {
			tCopy := updatedAtVal
			tk.UpdatedAt = &tCopy
		}
		return driver.RowsAffected(1), nil
	}

	return driver.RowsAffected(1), nil
}

func (c *stubCheckInConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)

	if strings.Contains(qLower, "version()") {
		return &stubPasswordRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}

	if strings.Contains(qLower, `from "tickets"`) && strings.Contains(qLower, "for update") {
		if !c.holdsTicketLock {
			c.state.ticketRowLock.Lock()
			c.holdsTicketLock = true
		}
	}

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `from "tickets"`) {
		cols := []string{"id", "order_item_id", "kode_tiket", "qr_token", "status", "venue_seat_id", "issued_at", "used_at", "created_at", "updated_at"}
		var matched *models.Ticket
		if len(args) >= 1 {
			if tokenStr, ok := args[0].Value.(string); ok {
				for _, tk := range c.state.tickets {
					if strings.EqualFold(tk.QRToken, tokenStr) {
						matched = tk
						break
					}
				}
			}
		}
		if matched == nil {
			return &stubPasswordRows{cols: cols}, nil
		}
		var seatVal, issuedVal, usedVal, createdVal, updatedVal driver.Value
		if matched.VenueSeatID != nil {
			seatVal = *matched.VenueSeatID
		}
		if matched.IssuedAt != nil {
			issuedVal = *matched.IssuedAt
		}
		if matched.UsedAt != nil {
			usedVal = *matched.UsedAt
		}
		if matched.CreatedAt != nil {
			createdVal = *matched.CreatedAt
		}
		if matched.UpdatedAt != nil {
			updatedVal = *matched.UpdatedAt
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{
				matched.ID,
				matched.OrderItemID,
				matched.KodeTiket,
				matched.QRToken,
				matched.Status,
				seatVal,
				issuedVal,
				usedVal,
				createdVal,
				updatedVal,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "order_items"`) {
		cols := []string{"id", "order_id", "event_ticket_id", "nama_tiket", "harga", "quantity", "subtotal", "created_at"}
		idVal, _ := extractInt64FromDriverValue(args[0].Value)
		item, ok := c.state.orderItems[idVal]
		if !ok {
			return &stubPasswordRows{cols: cols}, nil
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{
				item.ID,
				item.OrderID,
				item.EventTicketID,
				item.NamaTiket,
				int64(item.Harga),
				int64(item.Quantity),
				int64(item.Subtotal),
				item.CreatedAt,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "orders"`) {
		cols := []string{"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp", "subtotal", "admin_fee", "total_harga", "status", "sales_channel"}
		idVal, _ := extractInt64FromDriverValue(args[0].Value)
		ord, ok := c.state.orders[idVal]
		if !ok {
			return &stubPasswordRows{cols: cols}, nil
		}
		var userIDVal driver.Value
		if ord.UserID != nil {
			userIDVal = *ord.UserID
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{
				ord.ID,
				ord.KodeOrder,
				userIDVal,
				ord.NamaPemesan,
				ord.EmailPemesan,
				ord.NoHP,
				int64(ord.Subtotal),
				int64(ord.AdminFee),
				int64(ord.TotalHarga),
				ord.Status,
				ord.SalesChannel,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "event_tickets"`) {
		cols := []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual"}
		idVal, _ := extractIntFromDriverValue(args[0].Value)
		et, ok := c.state.eventTickets[idVal]
		if !ok {
			return &stubPasswordRows{cols: cols}, nil
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{
				int64(et.ID),
				int64(et.EventID),
				int64(et.KategoriID),
				et.VenueAreaID,
				et.Harga,
				int64(et.Kuota),
				int64(et.Terjual),
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "events"`) {
		cols := []string{"id", "nama_konser", "status", "penjualan_dibuka", "organizer_id", "category_id"}
		idVal, _ := extractIntFromDriverValue(args[0].Value)
		ev, ok := c.state.events[idVal]
		if !ok {
			return &stubPasswordRows{cols: cols}, nil
		}
		var orgIDVal driver.Value
		if ev.OrganizerID != nil {
			orgIDVal = int64(*ev.OrganizerID)
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{
				int64(ev.ID),
				ev.NamaKonser,
				ev.Status,
				ev.PenjualanDibuka,
				orgIDVal,
				int64(ev.CategoryID),
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "organizer_members"`) {
		cols := []string{"id", "organizer_id", "user_id", "role", "status"}
		userID, _ := extractIntFromDriverValue(args[0].Value)
		orgID, _ := extractIntFromDriverValue(args[1].Value)
		for _, m := range c.state.members {
			if m.UserID == userID && m.OrganizerID == orgID {
				return &stubPasswordRows{
					cols: cols,
					rows: [][]driver.Value{{
						int64(m.ID),
						int64(m.OrganizerID),
						int64(m.UserID),
						m.Role,
						m.Status,
					}},
				}, nil
			}
		}
		return &stubPasswordRows{cols: cols}, nil
	}

	if strings.Contains(qLower, `from "organizers"`) {
		cols := []string{"id", "nama_organizer", "slug", "email", "status"}
		orgID, _ := extractIntFromDriverValue(args[0].Value)
		org, ok := c.state.organizers[orgID]
		if !ok {
			return &stubPasswordRows{cols: cols}, nil
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{
				int64(org.ID),
				org.NamaOrganizer,
				org.Slug,
				org.Email,
				org.Status,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "refund_items"`) && strings.Contains(qLower, "count(") {
		ticketID, _ := extractInt64FromDriverValue(args[0].Value)
		filterStatus := ""
		if len(args) >= 2 {
			if s, ok := args[1].Value.(string); ok {
				filterStatus = strings.ToLower(strings.TrimSpace(s))
			}
		}
		var count int64
		for _, ri := range c.state.refundItems {
			if ri.TicketID == ticketID && (filterStatus == "" || strings.ToLower(strings.TrimSpace(ri.Status)) == filterStatus) {
				count++
			}
		}
		return &stubPasswordRows{
			cols: []string{"count"},
			rows: [][]driver.Value{{count}},
		}, nil
	}

	if strings.Contains(qLower, `from "venue_seats"`) {
		cols := []string{"id", "venue_area_id", "nomor_kursi", "baris"}
		if len(args) >= 1 {
			if seatID, ok := extractInt64FromDriverValue(args[0].Value); ok {
				if seat, exists := c.state.venueSeats[seatID]; exists {
					var barisVal driver.Value
					if seat.Baris != nil {
						barisVal = *seat.Baris
					}
					return &stubPasswordRows{
						cols: cols,
						rows: [][]driver.Value{{seat.ID, seat.VenueAreaID, seat.NomorKursi, barisVal}},
					}, nil
				}
			}
		}
		return &stubPasswordRows{cols: cols}, nil
	}

	return &stubPasswordRows{cols: []string{"id"}}, nil
}

func setupStubCheckInDB(t *testing.T, state *stubCheckInDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_checkin_pg_%d", stubCheckInDriverCounter.Add(1))
	sql.Register(driverName, &stubCheckInDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("failed opening stub sql DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(10)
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

func newCheckInTestApp(userID int, role string) *fiber.App {
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("userID", userID)
		c.Locals("userRole", role)
		return c.Next()
	})
	app.Post("/api/organizer/tickets/check-in", middleware.AdminOrOrganizer, CheckInTicket)
	return app
}

func doCheckInRequest(app *fiber.App, payload string) (*http.Response, string) {
	req := httptest.NewRequest(http.MethodPost, "/api/organizer/tickets/check-in", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := app.Test(req, -1)
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestCheckInTicket(t *testing.T) {
	savedDB := config.DB
	origNow := checkInNowFunc
	defer func() {
		config.DB = savedDB
		checkInNowFunc = origNow
	}()

	const validQR = "550e8400-e29b-41d4-a716-446655440000"

	t.Run("1. check-in tiket valid berhasil mengubah status menjadi used tanpa mengubah kuota atau terjual", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 16, 8, 30, 0, 0, time.UTC)
		checkInNowFunc = func() time.Time { return fixedNow }

		state := newDefaultStubCheckInState()
		setupStubCheckInDB(t, state)

		app := newCheckInTestApp(103, "organizer") // owner organizer 1
		resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, strings.ToUpper(validQR)))
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, body)
		}

		var parsed checkInTicketResponse
		if err := json.Unmarshal([]byte(body), &parsed); err != nil {
			t.Fatalf("failed unmarshaling response: %v", err)
		}
		if parsed.Data.TicketID != 10 || parsed.Data.Status != "used" || parsed.Data.EventID != 7 {
			t.Errorf("unexpected response data: %+v", parsed.Data)
		}
		if !parsed.Data.UsedAt.Equal(fixedNow) {
			t.Errorf("used_at = %v, expected %v", parsed.Data.UsedAt, fixedNow)
		}
		if parsed.Data.NamaPemesan != "Budi Santoso" || parsed.Data.NamaKonser != "FastTix Arena Concert" {
			t.Errorf("expected customer & concert metadata, got: %+v", parsed.Data)
		}
		if state.tickets[10].Status != "used" || state.tickets[10].UsedAt == nil || !state.tickets[10].UsedAt.Equal(fixedNow) {
			t.Errorf("expected DB ticket status=used & used_at set, got status=%s used_at=%v", state.tickets[10].Status, state.tickets[10].UsedAt)
		}
		if state.eventTickets[50].Kuota != 100 || state.eventTickets[50].Terjual != 5 {
			t.Errorf("check-in must not mutate kuota or terjual, got kuota=%d terjual=%d", state.eventTickets[50].Kuota, state.eventTickets[50].Terjual)
		}
	})

	t.Run("2. QR dengan format tidak valid atau request tidak lengkap ditolak 400", func(t *testing.T) {
		config.DB = nil
		app := newCheckInTestApp(1, "admin")

		invalidCases := []struct {
			name string
			body string
		}{
			{"invalid json", `{bad`},
			{"empty qr_token", `{"qr_token":"  ","event_id":7}`},
			{"non-uuid qr_token", `{"qr_token":"TIX-20261215-ABC","event_id":7}`},
			{"short uuid", `{"qr_token":"550e8400-e29b-41d4","event_id":7}`},
			{"missing event_id", fmt.Sprintf(`{"qr_token":%q}`, validQR)},
			{"zero event_id", fmt.Sprintf(`{"qr_token":%q,"event_id":0}`, validQR)},
		}

		for _, tc := range invalidCases {
			resp, body := doCheckInRequest(app, tc.body)
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("[%s] status = %d, expected 400, body = %s", tc.name, resp.StatusCode, body)
			}
		}
	})

	t.Run("3. QR tidak ditemukan ditolak 404", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		setupStubCheckInDB(t, state)

		app := newCheckInTestApp(101, "organizer")
		resp, body := doCheckInRequest(app, `{"qr_token":"11111111-1111-4111-8111-111111111111","event_id":7}`)
		if resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("status = %d, expected 404, body = %s", resp.StatusCode, body)
		}
	})

	t.Run("4. tiket yang sudah digunakan ditolak 409", func(t *testing.T) {
		usedAt := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC)
		state := newDefaultStubCheckInState()
		state.tickets[10].Status = "used"
		state.tickets[10].UsedAt = &usedAt
		setupStubCheckInDB(t, state)

		app := newCheckInTestApp(101, "organizer")
		resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if resp.StatusCode != fiber.StatusConflict {
			t.Errorf("status = %d, expected 409, body = %s", resp.StatusCode, body)
		}
	})

	t.Run("5. tiket berstatus cancelled ditolak 409", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		state.tickets[10].Status = "cancelled"
		setupStubCheckInDB(t, state)

		app := newCheckInTestApp(101, "organizer")
		resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if resp.StatusCode != fiber.StatusConflict {
			t.Errorf("status = %d, expected 409, body = %s", resp.StatusCode, body)
		}
	})

	t.Run("6. order belum paid ditolak 409", func(t *testing.T) {
		for _, status := range []string{"pending", "expired", "cancelled"} {
			state := newDefaultStubCheckInState()
			state.orders[1000].Status = status
			setupStubCheckInDB(t, state)

			app := newCheckInTestApp(101, "organizer")
			resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
			if resp.StatusCode != fiber.StatusConflict {
				t.Errorf("order status %s: status = %d, expected 409, body = %s", status, resp.StatusCode, body)
			}
		}
	})

	t.Run("7. event draft atau cancelled ditolak 409", func(t *testing.T) {
		for _, evStatus := range []string{"draft", "cancelled"} {
			state := newDefaultStubCheckInState()
			state.events[7].Status = evStatus
			setupStubCheckInDB(t, state)

			app := newCheckInTestApp(101, "organizer")
			resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
			if resp.StatusCode != fiber.StatusConflict {
				t.Errorf("event status %s: status = %d, expected 409, body = %s", evStatus, resp.StatusCode, body)
			}
		}
	})

	t.Run("8. event_id tidak sesuai dengan event milik tiket ditolak 409", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		setupStubCheckInDB(t, state)

		app := newCheckInTestApp(101, "organizer")
		resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":99}`, validQR))
		if resp.StatusCode != fiber.StatusConflict {
			t.Errorf("status = %d, expected 409, body = %s", resp.StatusCode, body)
		}
		if state.tickets[10].Status != "valid" || state.tickets[10].UsedAt != nil {
			t.Errorf("ticket must remain valid when event_id mismatches")
		}
	})

	t.Run("9. customer tidak memiliki akses dan request tanpa token ditolak", func(t *testing.T) {
		t.Setenv("JWT_SECRET", "test-jwt-secret-key-for-unit-tests")
		appProtected := fiber.New()
		appProtected.Post("/api/organizer/tickets/check-in", middleware.Protected, middleware.AdminOrOrganizer, CheckInTicket)
		respUnauth, _ := doCheckInRequest(appProtected, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if respUnauth.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("unauthenticated expected 401, got %d", respUnauth.StatusCode)
		}

		appCustomer := newCheckInTestApp(500, "customer")
		respCust, body := doCheckInRequest(appCustomer, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if respCust.StatusCode != fiber.StatusForbidden {
			t.Errorf("customer expected 403, got %d, body = %s", respCust.StatusCode, body)
		}
	})

	t.Run("10. organizer lain atau membership/organizer tidak aktif tidak dapat check-in", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		setupStubCheckInDB(t, state)

		// User 201 adalah owner dari organizer 2, sementara event 7 milik organizer 1.
		appOtherOrg := newCheckInTestApp(201, "organizer")
		resp, body := doCheckInRequest(appOtherOrg, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("other organizer expected 403, got %d, body = %s", resp.StatusCode, body)
		}

		// Membership tidak aktif harus ditolak 403.
		state.members[0].Status = "inactive"
		appInactiveMember := newCheckInTestApp(101, "organizer")
		respInactive, _ := doCheckInRequest(appInactiveMember, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if respInactive.StatusCode != fiber.StatusForbidden {
			t.Errorf("inactive membership expected 403, got %d", respInactive.StatusCode)
		}

		// Organizer suspended harus ditolak 403.
		state.members[0].Status = "active"
		state.organizers[1].Status = "suspended"
		respSuspended, _ := doCheckInRequest(appInactiveMember, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if respSuspended.StatusCode != fiber.StatusForbidden {
			t.Errorf("suspended organizer expected 403, got %d", respSuspended.StatusCode)
		}
	})

	t.Run("11. organizer dengan role finance ditolak 403", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		setupStubCheckInDB(t, state)

		appFinance := newCheckInTestApp(102, "organizer") // role finance di organizer 1
		resp, body := doCheckInRequest(appFinance, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("finance role expected 403, got %d, body = %s", resp.StatusCode, body)
		}
		if state.tickets[10].Status != "valid" {
			t.Errorf("ticket must stay valid after 403")
		}
	})

	t.Run("12. organizer dengan role ticketing diperbolehkan", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		setupStubCheckInDB(t, state)

		appTicketing := newCheckInTestApp(101, "organizer") // role ticketing di organizer 1
		resp, body := doCheckInRequest(appTicketing, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("ticketing role expected 200, got %d, body = %s", resp.StatusCode, body)
		}
		if state.tickets[10].Status != "used" {
			t.Errorf("expected ticket status=used after ticketing check-in")
		}
	})

	t.Run("13. admin dan superadmin diperbolehkan tanpa kepemilikan organizer", func(t *testing.T) {
		for _, role := range []string{"admin", "superadmin"} {
			state := newDefaultStubCheckInState()
			state.events[7].OrganizerID = nil // bahkan untuk event admin tanpa organizer_id
			setupStubCheckInDB(t, state)

			appGlobal := newCheckInTestApp(999, role)
			resp, body := doCheckInRequest(appGlobal, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
			if resp.StatusCode != fiber.StatusOK {
				t.Fatalf("role %s expected 200, got %d, body = %s", role, resp.StatusCode, body)
			}
			if state.tickets[10].Status != "used" {
				t.Errorf("role %s expected ticket status=used", role)
			}
		}
	})

	t.Run("14. dua proses check-in bersamaan hanya menghasilkan satu keberhasilan", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		state.holdDelayOnUpdate = 25 * time.Millisecond
		setupStubCheckInDB(t, state)

		app := newCheckInTestApp(101, "organizer")

		const workers = 2
		startGate := make(chan struct{})
		results := make(chan int, workers)
		var wg sync.WaitGroup
		wg.Add(workers)

		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				<-startGate
				resp, _ := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
				results <- resp.StatusCode
			}()
		}

		close(startGate)
		wg.Wait()
		close(results)

		var okCount, conflictCount int
		for code := range results {
			switch code {
			case fiber.StatusOK:
				okCount++
			case fiber.StatusConflict:
				conflictCount++
			default:
				t.Errorf("unexpected status code under concurrency: %d", code)
			}
		}

		if okCount != 1 || conflictCount != 1 {
			t.Errorf("expected exactly 1 OK and 1 Conflict under concurrent check-in, got ok=%d conflict=%d", okCount, conflictCount)
		}
		if state.tickets[10].Status != "used" || state.tickets[10].UsedAt == nil {
			t.Errorf("expected ticket to be marked used exactly once")
		}
	})

	t.Run("15. proteksi QR check-in terhadap refund item active, failed, cancelled, used, dan tanpa refund", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
		checkInNowFunc = func() time.Time { return fixedNow }

		t.Run("tiket dengan refund_items status active ditolak 409 tanpa mengubah status maupun used_at", func(t *testing.T) {
			state := newDefaultStubCheckInState()
			state.refundItems = []*models.RefundItem{
				{ID: 1, RefundID: 55, TicketID: 10, TicketAmount: 300000, TotalRefundAmount: 300000, Status: "active"},
			}
			setupStubCheckInDB(t, state)

			app := newCheckInTestApp(101, "organizer")
			resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
			if resp.StatusCode != fiber.StatusConflict {
				t.Fatalf("status = %d, expected 409 Conflict, body = %s", resp.StatusCode, body)
			}
			if !strings.Contains(strings.ToLower(body), "refund") {
				t.Errorf("expected clear refund conflict message, got body = %s", body)
			}
			if state.tickets[10].Status != "valid" {
				t.Errorf("ticket status MUST remain valid, got %q", state.tickets[10].Status)
			}
			if state.tickets[10].UsedAt != nil {
				t.Errorf("ticket used_at MUST remain nil, got %v", state.tickets[10].UsedAt)
			}
			if state.rollbackCount.Load() == 0 {
				t.Errorf("expected transaction rollback when active refund blocks check-in")
			}
		})

		t.Run("tiket dengan refund_items status failed atau cancelled tetap bisa check-in jika tiket valid", func(t *testing.T) {
			for _, refItemStatus := range []string{"failed", "cancelled"} {
				state := newDefaultStubCheckInState()
				state.refundItems = []*models.RefundItem{
					{ID: 2, RefundID: 56, TicketID: 10, TicketAmount: 300000, TotalRefundAmount: 300000, Status: refItemStatus},
				}
				setupStubCheckInDB(t, state)

				app := newCheckInTestApp(101, "organizer")
				resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
				if resp.StatusCode != fiber.StatusOK {
					t.Fatalf("[%s] status = %d, expected 200 OK, body = %s", refItemStatus, resp.StatusCode, body)
				}
				if state.tickets[10].Status != "used" || state.tickets[10].UsedAt == nil || !state.tickets[10].UsedAt.Equal(fixedNow) {
					t.Errorf("[%s] expected ticket status=used & used_at=%v, got status=%q used_at=%v",
						refItemStatus, fixedNow, state.tickets[10].Status, state.tickets[10].UsedAt)
				}
			}
		})

		t.Run("tiket used dan cancelled tetap ditolak tanpa memodifikasi state", func(t *testing.T) {
			usedTime := time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)
			stateUsed := newDefaultStubCheckInState()
			stateUsed.tickets[10].Status = "used"
			stateUsed.tickets[10].UsedAt = &usedTime
			setupStubCheckInDB(t, stateUsed)

			app := newCheckInTestApp(101, "organizer")
			respUsed, _ := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
			if respUsed.StatusCode != fiber.StatusConflict {
				t.Errorf("used ticket expected 409, got %d", respUsed.StatusCode)
			}
			if stateUsed.tickets[10].Status != "used" || stateUsed.tickets[10].UsedAt == nil || !stateUsed.tickets[10].UsedAt.Equal(usedTime) {
				t.Errorf("used ticket state mutated unexpectedly")
			}

			stateCancelled := newDefaultStubCheckInState()
			stateCancelled.tickets[10].Status = "cancelled"
			stateCancelled.refundItems = []*models.RefundItem{
				{ID: 3, RefundID: 57, TicketID: 10, TicketAmount: 300000, TotalRefundAmount: 300000, Status: "active"},
			}
			setupStubCheckInDB(t, stateCancelled)

			respCancelled, _ := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
			if respCancelled.StatusCode != fiber.StatusConflict {
				t.Errorf("cancelled ticket expected 409, got %d", respCancelled.StatusCode)
			}
			if stateCancelled.tickets[10].Status != "cancelled" || stateCancelled.tickets[10].UsedAt != nil {
				t.Errorf("cancelled ticket state mutated unexpectedly")
			}
		})
	})

	t.Run("16. check-in response returns venue_seat_id, nomor_kursi, and baris_kursi when seat assigned", func(t *testing.T) {
		state := newDefaultStubCheckInState()
		seatID := int64(55)
		barisB := "B"
		state.tickets[10].VenueSeatID = &seatID
		state.venueSeats = map[int64]*models.VenueSeat{
			55: {ID: 55, VenueAreaID: 4, NomorKursi: "B14", Baris: &barisB},
		}
		setupStubCheckInDB(t, state)

		app := newCheckInTestApp(101, "organizer")
		resp, body := doCheckInRequest(app, fmt.Sprintf(`{"qr_token":%q,"event_id":7}`, validQR))
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200 OK, body = %s", resp.StatusCode, body)
		}
		var parsed struct {
			Data *checkInTicketData `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &parsed); err != nil {
			t.Fatalf("unmarshal check-in response: %v", err)
		}
		if parsed.Data == nil || parsed.Data.VenueSeatID == nil || *parsed.Data.VenueSeatID != 55 ||
			parsed.Data.NomorKursi == nil || *parsed.Data.NomorKursi != "B14" ||
			parsed.Data.BarisKursi == nil || *parsed.Data.BarisKursi != "B" {
			t.Errorf("expected seat metadata on check-in response, got %+v", parsed.Data)
		}
	})
}
