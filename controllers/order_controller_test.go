package controllers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestOrderHelpers_MoneyAndNaming(t *testing.T) {
	t.Run("calculateOrderAdminFee rounds 5 percent half-up without float64", func(t *testing.T) {
		cases := []struct {
			subtotal int64
			expected int64
		}{
			{0, 0},
			{9, 0},    // 0.45 -> 0
			{10, 1},   // 0.50 -> 1
			{19, 1},   // 0.95 -> 1
			{30, 2},   // 1.50 -> 2
			{333, 17}, // 16.65 -> 17
			{100010, 5001},
			{150000, 7500},
			{300000, 15000},
		}
		for _, tc := range cases {
			if got := calculateOrderAdminFee(tc.subtotal); got != tc.expected {
				t.Errorf("calculateOrderAdminFee(%d) = %d, expected %d", tc.subtotal, got, tc.expected)
			}
		}
	})

	t.Run("safeMulInt64 and safeAddInt64 detect overflow", func(t *testing.T) {
		if _, err := safeMulInt64(math.MaxInt64, 2); !errors.Is(err, errOrderAmountOverflow) {
			t.Errorf("expected errOrderAmountOverflow on mul, got %v", err)
		}
		if _, err := safeAddInt64(math.MaxInt64, 1); !errors.Is(err, errOrderAmountOverflow) {
			t.Errorf("expected errOrderAmountOverflow on add, got %v", err)
		}
		sum, err := safeAddInt64(150000, 7500)
		if err != nil || sum != 157500 {
			t.Errorf("unexpected safeAddInt64 result: %d, %v", sum, err)
		}
	})

	t.Run("buildOrderItemTicketName truncates safely to 100 UTF-8 runes", func(t *testing.T) {
		longCat := strings.Repeat("A", 80)
		longArea := strings.Repeat("é", 40)
		got := buildOrderItemTicketName(longCat, longArea)
		if utf8.RuneCountInString(got) != 100 || !utf8.ValidString(got) {
			t.Errorf("expected valid 100-rune string, got len=%d valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
		}
	})
}

func TestCreateOrder_AuthorizationAndValidation(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token", func(t *testing.T) {
		app := fiber.New()
		app.Post("/api/orders", middleware.Protected, CreateOrder)
		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders", strings.NewReader(`{}`)))
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("status = %d, expected 401", resp.StatusCode)
		}
	})

	t.Run("non-customer roles return 403", func(t *testing.T) {
		for _, role := range []string{"admin", "superadmin", "organizer"} {
			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				c.Locals("userID", 1)
				c.Locals("userRole", role)
				return c.Next()
			})
			app.Post("/api/orders", CreateOrder)

			req := httptest.NewRequest(http.MethodPost, "/api/orders", strings.NewReader(`{"items":[{"event_ticket_id":1,"quantity":1}]}`))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("role %s status = %d, expected 403", role, resp.StatusCode)
			}
		}
	})

	t.Run("request validation returns 400 and valid customer payload reaches DB guard 500", func(t *testing.T) {
		phone := "081234567890"
		customer := &models.User{ID: 10, Nama: "Budi", Email: "budi@example.com", NoHP: &phone}

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			c.Locals("currentUser", customer)
			return c.Next()
		})
		app.Post("/api/orders", CreateOrder)

		cases := []struct {
			name         string
			body         string
			expectedCode int
		}{
			{"invalid JSON", `{bad`, fiber.StatusBadRequest},
			{"empty items", `{"items":[]}`, fiber.StatusBadRequest},
			{"zero event_ticket_id", `{"items":[{"event_ticket_id":0,"quantity":1}]}`, fiber.StatusBadRequest},
			{"zero quantity", `{"items":[{"event_ticket_id":1,"quantity":0}]}`, fiber.StatusBadRequest},
			{"duplicate event_ticket_id", `{"items":[{"event_ticket_id":1,"quantity":1},{"event_ticket_id":1,"quantity":2}]}`, fiber.StatusBadRequest},
			{"invalid email_pemesan", `{"email_pemesan":"not-email","items":[{"event_ticket_id":1,"quantity":1}]}`, fiber.StatusBadRequest},
			{"invalid no_hp", `{"no_hp":"123","items":[{"event_ticket_id":1,"quantity":1}]}`, fiber.StatusBadRequest},
			{"valid fallback payload reaches DB guard 500", `{"items":[{"event_ticket_id":1,"quantity":2}]}`, fiber.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/api/orders", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}

type stubOrderTicketRow struct {
	id          int64
	eventID     int64
	kategoriID  int64
	venueAreaID int64
	harga       int64
	kuota       int64
	terjual     int64
}

type stubOrderDBState struct {
	tickets          map[int64]stubOrderTicketRow
	eventExists      bool
	eventStatus      string
	penjualanDibuka  bool
	quotaUpdateZero  bool
	quotaUpdateErr   error
	insertOrderErr   error
	insertItemsErr   error
	commitCount      int
	rollbackCount    int
	terjualUpdated   int
	queriedTicketIDs []int64

	orders       []stubOrderRow
	orderItems   []stubOrderItemRow
	orderTotal   int64
	orderQueries []string
	queryErr     error
}

type stubOrderRow struct {
	id           int64
	kodeOrder    string
	userID       int64
	namaPemesan  string
	emailPemesan string
	noHP         string
	subtotal     int64
	adminFee     int64
	totalHarga   int64
	status       string
	expiredAt    *time.Time
	paidAt       *time.Time
	createdAt    time.Time
	updatedAt    time.Time
}

type stubOrderItemRow struct {
	id            int64
	orderID       int64
	eventTicketID int64
	namaTiket     string
	harga         int64
	quantity      int64
	subtotal      int64
	createdAt     time.Time
}

var stubOrderDriverCounter atomic.Int64

type stubOrderDriver struct {
	state *stubOrderDBState
}

func (d *stubOrderDriver) Open(_ string) (driver.Conn, error) {
	return &stubOrderConn{state: d.state}, nil
}

type stubOrderTx struct {
	state *stubOrderDBState
}

func (t *stubOrderTx) Commit() error {
	t.state.commitCount++
	return nil
}

func (t *stubOrderTx) Rollback() error {
	t.state.rollbackCount++
	return nil
}

type stubOrderConn struct {
	state *stubOrderDBState
}

func (c *stubOrderConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubOrderConn) Close() error              { return nil }
func (c *stubOrderConn) Begin() (driver.Tx, error) { return &stubOrderTx{state: c.state}, nil }

func (c *stubOrderConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "event_tickets"`) {
		if c.state.quotaUpdateErr != nil {
			return nil, c.state.quotaUpdateErr
		}
		if c.state.quotaUpdateZero {
			return driver.RowsAffected(0), nil
		}
		c.state.terjualUpdated++
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

func (c *stubOrderConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if c.state.queryErr != nil {
		return nil, c.state.queryErr
	}
	if strings.Contains(qLower, `insert into "orders"`) {
		if c.state.insertOrderErr != nil {
			return nil, c.state.insertOrderErr
		}
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(101)}}}, nil
	}
	if strings.Contains(qLower, `insert into "order_items"`) {
		if c.state.insertItemsErr != nil {
			return nil, c.state.insertItemsErr
		}
		var rows [][]driver.Value
		for i := range c.state.tickets {
			rows = append(rows, []driver.Value{i})
		}
		if len(rows) == 0 {
			rows = [][]driver.Value{{int64(1)}}
		}
		return &stubGenericRows{cols: []string{"id"}, rows: rows}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) {
		var reqID int64
		if len(args) >= 1 {
			if id, ok := args[0].Value.(int64); ok {
				reqID = id
				c.state.queriedTicketIDs = append(c.state.queriedTicketIDs, id)
			}
		}
		tRow, ok := c.state.tickets[reqID]
		if !ok {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: [][]driver.Value{{tRow.id, tRow.eventID, tRow.kategoriID, tRow.venueAreaID, tRow.harga, tRow.kuota, tRow.terjual, time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "events"`) {
		if !c.state.eventExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "status", "penjualan_dibuka", "category_id", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "Konser FastTix", c.state.eventStatus, c.state.penjualanDibuka, int64(1), time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "ticket_categories"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama_kategori", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "VIP", time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		return &stubGenericRows{
			cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas", "created_at"},
			rows: [][]driver.Value{{int64(4), int64(10), "Tribun A", "seating", int64(500), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "orders"`) {
		c.state.orderQueries = append(c.state.orderQueries, query)
		if strings.Contains(qLower, "count(") {
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.orderTotal}}}, nil
		}

		// Filter orders based on user_id (and optional id) args from WHERE clause to verify ownership filtering accurately.
		var filterOrderID *int64
		var filterUserID *int64
		if strings.Contains(qLower, "where id =") && len(args) >= 2 {
			if oid, ok := args[0].Value.(int64); ok {
				filterOrderID = &oid
			}
			if uid, ok := args[1].Value.(int64); ok {
				filterUserID = &uid
			}
		} else if len(args) >= 1 {
			if uid, ok := args[0].Value.(int64); ok {
				filterUserID = &uid
			}
		}

		var rows [][]driver.Value
		for _, o := range c.state.orders {
			if filterOrderID != nil && o.id != *filterOrderID {
				continue
			}
			if filterUserID != nil && o.userID != *filterUserID {
				continue
			}
			var expVal driver.Value
			if o.expiredAt != nil {
				expVal = *o.expiredAt
			}
			var paidVal driver.Value
			if o.paidAt != nil {
				paidVal = *o.paidAt
			}
			rows = append(rows, []driver.Value{
				o.id, o.kodeOrder, o.userID, o.namaPemesan, o.emailPemesan, o.noHP,
				o.subtotal, o.adminFee, o.totalHarga, o.status, expVal, paidVal, o.createdAt, o.updatedAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp", "subtotal", "admin_fee", "total_harga", "status", "expired_at", "paid_at", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "order_items"`) {
		c.state.orderQueries = append(c.state.orderQueries, query)
		orderIDs := make(map[int64]bool)
		for _, a := range args {
			if oid, ok := a.Value.(int64); ok {
				orderIDs[oid] = true
			}
		}
		var rows [][]driver.Value
		for _, it := range c.state.orderItems {
			if len(orderIDs) > 0 && !orderIDs[it.orderID] {
				continue
			}
			rows = append(rows, []driver.Value{
				it.id, it.orderID, it.eventTicketID, it.namaTiket, it.harga, it.quantity, it.subtotal, it.createdAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "event_ticket_id", "nama_tiket", "harga", "quantity", "subtotal", "created_at"},
			rows: rows,
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubOrderDB(t *testing.T, state *stubOrderDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_order_pg_%d", stubOrderDriverCounter.Add(1))
	sql.Register(driverName, &stubOrderDriver{state: state})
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

func TestCreateOrder_WithStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	phone := "081234567890"
	customer := &models.User{ID: 10, Nama: "Budi Santoso", Email: "budi@example.com", NoHP: &phone}

	newCustomerApp := func() *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			c.Locals("currentUser", customer)
			return c.Next()
		})
		app.Post("/api/orders", CreateOrder)
		return app
	}

	t.Run("failure scenarios and transaction rollbacks", func(t *testing.T) {
		cases := []struct {
			name         string
			body         string
			state        *stubOrderDBState
			expectedCode int
		}{
			{
				name:         "ticket not found returns 404",
				body:         `{"items":[{"event_ticket_id":99,"quantity":1}]}`,
				state:        &stubOrderDBState{tickets: map[int64]stubOrderTicketRow{}},
				expectedCode: fiber.StatusNotFound,
			},
			{
				name: "event not found returns 404",
				body: `{"items":[{"event_ticket_id":1,"quantity":1}]}`,
				state: &stubOrderDBState{
					tickets:     map[int64]stubOrderTicketRow{1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 0}},
					eventExists: false,
				},
				expectedCode: fiber.StatusNotFound,
			},
			{
				name: "different events in one checkout returns 400",
				body: `{"items":[{"event_ticket_id":1,"quantity":1},{"event_ticket_id":2,"quantity":1}]}`,
				state: &stubOrderDBState{
					tickets: map[int64]stubOrderTicketRow{
						1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 0},
						2: {id: 2, eventID: 2, kategoriID: 1, venueAreaID: 5, harga: 100000, kuota: 10, terjual: 0},
					},
				},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name: "event not active (draft) returns 409",
				body: `{"items":[{"event_ticket_id":1,"quantity":1}]}`,
				state: &stubOrderDBState{
					tickets:         map[int64]stubOrderTicketRow{1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 0}},
					eventExists:     true,
					eventStatus:     "draft",
					penjualanDibuka: true,
				},
				expectedCode: fiber.StatusConflict,
			},
			{
				name: "penjualan_dibuka false returns 409",
				body: `{"items":[{"event_ticket_id":1,"quantity":1}]}`,
				state: &stubOrderDBState{
					tickets:         map[int64]stubOrderTicketRow{1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 0}},
					eventExists:     true,
					eventStatus:     "upcoming",
					penjualanDibuka: false,
				},
				expectedCode: fiber.StatusConflict,
			},
			{
				name: "insufficient quota returns 409",
				body: `{"items":[{"event_ticket_id":1,"quantity":3}]}`,
				state: &stubOrderDBState{
					tickets:         map[int64]stubOrderTicketRow{1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 8}},
					eventExists:     true,
					eventStatus:     "ongoing",
					penjualanDibuka: true,
				},
				expectedCode: fiber.StatusConflict,
			},
			{
				name: "overflow calculation returns 400",
				body: `{"items":[{"event_ticket_id":1,"quantity":2}]}`,
				state: &stubOrderDBState{
					tickets:         map[int64]stubOrderTicketRow{1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: math.MaxInt64, kuota: 10, terjual: 0}},
					eventExists:     true,
					eventStatus:     "ongoing",
					penjualanDibuka: true,
				},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name: "rollback when order insert fails",
				body: `{"items":[{"event_ticket_id":1,"quantity":2}]}`,
				state: &stubOrderDBState{
					tickets:         map[int64]stubOrderTicketRow{1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 0}},
					eventExists:     true,
					eventStatus:     "upcoming",
					penjualanDibuka: true,
					insertOrderErr:  errors.New("db insert order failed"),
				},
				expectedCode: fiber.StatusInternalServerError,
			},
			{
				name: "rollback when order_items insert fails",
				body: `{"items":[{"event_ticket_id":1,"quantity":2}]}`,
				state: &stubOrderDBState{
					tickets:         map[int64]stubOrderTicketRow{1: {id: 1, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 0}},
					eventExists:     true,
					eventStatus:     "upcoming",
					penjualanDibuka: true,
					insertItemsErr:  errors.New("db insert items failed"),
				},
				expectedCode: fiber.StatusInternalServerError,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubOrderDB(t, tc.state)
				app := newCustomerApp()
				req := httptest.NewRequest(http.MethodPost, "/api/orders", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					b, _ := io.ReadAll(resp.Body)
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(b))
				}
				if tc.state.rollbackCount != 1 || tc.state.commitCount != 0 {
					t.Errorf("expected rollbackCount=1 and commitCount=0, got rollback=%d commit=%d", tc.state.rollbackCount, tc.state.commitCount)
				}
			})
		}
	})

	t.Run("success creates pending order, locks tickets in ascending order, calculates 5% fee, and ignores frontend prices", func(t *testing.T) {
		state := &stubOrderDBState{
			tickets: map[int64]stubOrderTicketRow{
				2: {id: 2, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 50, terjual: 10},
				5: {id: 5, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 25005, kuota: 50, terjual: 0},
			},
			eventExists:     true,
			eventStatus:     "upcoming",
			penjualanDibuka: true,
		}
		setupStubOrderDB(t, state)

		app := newCustomerApp()
		// Sent in reverse order (5 then 2) + spoofed frontend prices
		body := `{"subtotal":1,"admin_fee":0,"total_harga":1,"items":[{"event_ticket_id":5,"quantity":2},{"event_ticket_id":2,"quantity":1}]}`
		req := httptest.NewRequest(http.MethodPost, "/api/orders", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(b))
		}

		// Verify locking order is sorted ascending: 2 then 5
		if len(state.queriedTicketIDs) != 2 || state.queriedTicketIDs[0] != 2 || state.queriedTicketIDs[1] != 5 {
			t.Errorf("expected sorted ticket locking [2, 5], got %v", state.queriedTicketIDs)
		}
		if state.terjualUpdated != 2 || state.commitCount != 1 || state.rollbackCount != 0 {
			t.Errorf("unexpected tx/quota state: updated=%d commit=%d rollback=%d", state.terjualUpdated, state.commitCount, state.rollbackCount)
		}

		var parsed orderResponse
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if parsed.Data == nil {
			t.Fatalf("expected non-nil order data")
		}
		// subtotal = 100000*1 + 25005*2 = 150010 -> 5% = 7500.5 -> rounded half-up = 7501 -> total = 157511
		if parsed.Data.Subtotal != 150010 || parsed.Data.AdminFee != 7501 || parsed.Data.TotalHarga != 157511 {
			t.Errorf("unexpected money calculation: subtotal=%d admin_fee=%d total=%d", parsed.Data.Subtotal, parsed.Data.AdminFee, parsed.Data.TotalHarga)
		}
		if parsed.Data.Status != "pending" || parsed.Data.UserID == nil || *parsed.Data.UserID != 10 {
			t.Errorf("unexpected status or user_id: status=%q user_id=%v", parsed.Data.Status, parsed.Data.UserID)
		}
		if parsed.Data.ExpiredAt == nil || time.Until(*parsed.Data.ExpiredAt) < 14*time.Minute {
			t.Errorf("expected expired_at ~15m in the future, got %v", parsed.Data.ExpiredAt)
		}
		if !regexp.MustCompile(`^FTX-\d{8}-[A-F0-9]{8}$`).MatchString(parsed.Data.KodeOrder) {
			t.Errorf("unexpected kode_order format: %q", parsed.Data.KodeOrder)
		}
		if len(parsed.Data.OrderItems) != 2 || parsed.Data.OrderItems[0].NamaTiket != "VIP - Tribun A" {
			t.Errorf("unexpected order_items: %+v", parsed.Data.OrderItems)
		}
	})
}

func TestGetOrders_AuthorizationAndValidation(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token on GET endpoints", func(t *testing.T) {
		app := fiber.New()
		app.Get("/api/orders", middleware.Protected, GetMyOrders)
		app.Get("/api/orders/:id", middleware.Protected, GetMyOrderByID)

		for _, path := range []string{"/api/orders", "/api/orders/1"} {
			resp, _ := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("GET %s without token = %d, expected 401", path, resp.StatusCode)
			}
		}
	})

	t.Run("non-customer roles return 403 on GET endpoints", func(t *testing.T) {
		for _, role := range []string{"admin", "superadmin", "organizer"} {
			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				c.Locals("userID", 1)
				c.Locals("userRole", role)
				return c.Next()
			})
			app.Get("/api/orders", GetMyOrders)
			app.Get("/api/orders/:id", GetMyOrderByID)

			for _, path := range []string{"/api/orders", "/api/orders/1"} {
				resp, _ := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
				if resp.StatusCode != fiber.StatusForbidden {
					t.Errorf("role %s GET %s status = %d, expected 403", role, path, resp.StatusCode)
				}
			}
		}
	})

	t.Run("validation returns 400 and valid params reach DB guard 500", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Get("/api/orders", GetMyOrders)
		app.Get("/api/orders/:id", GetMyOrderByID)

		cases := []struct {
			path         string
			expectedCode int
		}{
			{"/api/orders?page=0", fiber.StatusBadRequest},
			{"/api/orders?page=-1", fiber.StatusBadRequest},
			{"/api/orders?page=abc", fiber.StatusBadRequest},
			{"/api/orders?limit=0", fiber.StatusBadRequest},
			{"/api/orders?limit=-5", fiber.StatusBadRequest},
			{"/api/orders?limit=xyz", fiber.StatusBadRequest},
			{"/api/orders?page=1&limit=20", fiber.StatusInternalServerError},
			{"/api/orders/abc", fiber.StatusBadRequest},
			{"/api/orders/0", fiber.StatusBadRequest},
			{"/api/orders/-2", fiber.StatusBadRequest},
			{"/api/orders/1", fiber.StatusInternalServerError},
		}
		for _, tc := range cases {
			resp, _ := app.Test(httptest.NewRequest(http.MethodGet, tc.path, nil))
			if resp.StatusCode != tc.expectedCode {
				t.Errorf("GET %s = %d, expected %d", tc.path, resp.StatusCode, tc.expectedCode)
			}
		}
	})
}

func TestGetOrders_WithStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	now := time.Now().UTC()
	exp := now.Add(15 * time.Minute)
	paidAt := now.Add(-1 * time.Hour)

	newCustomerApp := func(userID int) *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Get("/api/orders", GetMyOrders)
		app.Get("/api/orders/:id", GetMyOrderByID)
		return app
	}

	t.Run("GetMyOrders returns paginated orders newest first with order_items and ignores query user_id", func(t *testing.T) {
		state := &stubOrderDBState{
			orderTotal: 25,
			orders: []stubOrderRow{
				{
					id: 2, kodeOrder: "FTX-20261213-NEWEST02", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 200000, adminFee: 10000, totalHarga: 210000,
					status: "pending", expiredAt: &exp, createdAt: now, updatedAt: now,
				},
				{
					id: 1, kodeOrder: "FTX-20261212-OLDER001", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "paid", expiredAt: &exp, paidAt: &paidAt, createdAt: now.Add(-2 * time.Hour), updatedAt: now.Add(-2 * time.Hour),
				},
				{
					id: 99, kodeOrder: "FTX-20261213-OTHER999", userID: 20,
					namaPemesan: "Lain", emailPemesan: "lain@example.com", noHP: "081299999999",
					subtotal: 100000, adminFee: 5000, totalHarga: 105000,
					status: "pending", expiredAt: &exp, createdAt: now, updatedAt: now,
				},
			},
			orderItems: []stubOrderItemRow{
				{id: 11, orderID: 2, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 200000, quantity: 1, subtotal: 200000, createdAt: now},
				{id: 10, orderID: 1, eventTicketID: 3, namaTiket: "CAT1 - Festival", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now.Add(-2 * time.Hour)},
			},
		}
		setupStubOrderDB(t, state)

		app := newCustomerApp(10)
		// Send spoofed user_id=20 in query and limit=500 (must cap at 100 and still filter user_id=10)
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders?page=1&limit=500&user_id=20", nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}

		var parsed orderListResponse
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if parsed.Pagination.Page != 1 || parsed.Pagination.Limit != 100 || parsed.Pagination.Total != 25 || parsed.Pagination.TotalPages != 1 {
			t.Errorf("unexpected pagination: %+v", parsed.Pagination)
		}
		if len(parsed.Data) != 2 {
			t.Fatalf("expected 2 orders for customer 10, got %d", len(parsed.Data))
		}
		if parsed.Data[0].ID != 2 || parsed.Data[0].Subtotal != 200000 || parsed.Data[0].AdminFee != 10000 || parsed.Data[0].TotalHarga != 210000 {
			t.Errorf("unexpected first order: %+v", parsed.Data[0])
		}
		if len(parsed.Data[0].OrderItems) != 1 || parsed.Data[1].PaidAt == nil {
			t.Errorf("expected preloaded order_items and paid_at on paid order: %+v", parsed.Data)
		}

		hasNewestOrderClause := false
		for _, q := range state.orderQueries {
			if strings.Contains(strings.ToLower(q), "order by created_at desc, id desc") {
				hasNewestOrderClause = true
			}
		}
		if !hasNewestOrderClause {
			t.Errorf("expected ORDER BY created_at DESC, id DESC in queries: %v", state.orderQueries)
		}
	})

	t.Run("GetMyOrders empty result returns 200 with total_pages 0", func(t *testing.T) {
		state := &stubOrderDBState{orderTotal: 0}
		setupStubOrderDB(t, state)

		app := newCustomerApp(10)
		resp, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders", nil))
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200", resp.StatusCode)
		}
		var parsed orderListResponse
		_ = json.Unmarshal(b, &parsed)
		if parsed.Pagination.Limit != 20 || parsed.Pagination.Total != 0 || parsed.Pagination.TotalPages != 0 || len(parsed.Data) != 0 {
			t.Errorf("unexpected empty order pagination: %+v", parsed)
		}
	})

	t.Run("GetMyOrderByID returns 200 for owner and 404 for another customer or missing order", func(t *testing.T) {
		state := &stubOrderDBState{
			orders: []stubOrderRow{
				{
					id: 5, kodeOrder: "FTX-20261213-ABCD1234", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 300000, adminFee: 15000, totalHarga: 315000,
					status: "paid", expiredAt: &exp, paidAt: &paidAt, createdAt: now, updatedAt: now,
				},
				{
					id: 6, kodeOrder: "FTX-20261213-EFGH5678", userID: 20,
					namaPemesan: "Siti", emailPemesan: "siti@example.com", noHP: "081288888888",
					subtotal: 100000, adminFee: 5000, totalHarga: 105000,
					status: "pending", expiredAt: &exp, createdAt: now, updatedAt: now,
				},
			},
			orderItems: []stubOrderItemRow{
				{id: 21, orderID: 5, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 2, subtotal: 300000, createdAt: now},
				{id: 22, orderID: 6, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 100000, quantity: 1, subtotal: 100000, createdAt: now},
			},
		}
		setupStubOrderDB(t, state)

		app := newCustomerApp(10)

		// Own order -> 200 with order_items and full pricing/time fields
		respOwn, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/5", nil))
		bOwn, _ := io.ReadAll(respOwn.Body)
		if respOwn.StatusCode != fiber.StatusOK {
			t.Fatalf("own order status = %d, expected 200, body = %s", respOwn.StatusCode, string(bOwn))
		}
		var parsedOwn orderResponse
		if err := json.Unmarshal(bOwn, &parsedOwn); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if parsedOwn.Data == nil || parsedOwn.Data.ID != 5 || parsedOwn.Data.Subtotal != 300000 || parsedOwn.Data.AdminFee != 15000 || parsedOwn.Data.TotalHarga != 315000 || parsedOwn.Data.Status != "paid" || parsedOwn.Data.ExpiredAt == nil || parsedOwn.Data.PaidAt == nil || len(parsedOwn.Data.OrderItems) != 1 {
			t.Errorf("unexpected detail order response: %+v", parsedOwn.Data)
		}

		// Another customer's order -> 404 (prevents leaking existence)
		respOther, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/6", nil))
		if respOther.StatusCode != fiber.StatusNotFound {
			t.Errorf("other customer's order status = %d, expected 404", respOther.StatusCode)
		}

		// Non-existent order -> 404
		respMissing, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/999", nil))
		if respMissing.StatusCode != fiber.StatusNotFound {
			t.Errorf("missing order status = %d, expected 404", respMissing.StatusCode)
		}
	})
}
