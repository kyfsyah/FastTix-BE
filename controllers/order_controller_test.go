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

	orders         []stubOrderRow
	orderItems     []stubOrderItemRow
	paymentsList   []stubPaymentRow
	refundsList    []stubRefundRow
	eventsMap      map[int64]stubEventRow
	venuesMap      map[int64]stubVenueRow
	venueAreasMap  map[int64]stubVenueAreaRow
	venueSeatsMap  map[int64]stubVenueSeatRow
	ticketsList    []stubTicketRow
	orderTotal     int64
	orderQueries   []string
	paymentQueries []string
	ticketsQueried int
	queryErr       error
}

type stubPaymentRow struct {
	id                int64
	orderID           int64
	metodePembayaran  string
	jumlahBayar       int64
	status            string
	paymentType       string
	transactionStatus string
	verifiedBy        int64
	notes             string
	createdAt         time.Time
}

type stubRefundRow struct {
	id                int64
	orderID           int64
	refundType        string
	refundChannel     string
	refundKey         string
	midtransRefundID  *string
	ticketAmount      int64
	adminFeeAmount    int64
	totalRefundAmount int64
	status            string
	reason            *string
	manualReference   *string
	requestedAt       time.Time
	processedAt       *time.Time
	createdAt         time.Time
}

type stubEventRow struct {
	id             int64
	namaKonser     string
	foto           string
	tanggalMulai   time.Time
	tanggalSelesai *time.Time
	status         string
	venueID        int64
}

type stubVenueRow struct {
	id   int64
	nama string
	kota string
}

type stubVenueAreaRow struct {
	id       int64
	venueID  int64
	namaArea string
	tipe     string
}

type stubVenueSeatRow struct {
	id          int64
	venueAreaID int64
	nomorKursi  string
	baris       *string
}

type stubTicketRow struct {
	id          int64
	orderItemID int64
	kodeTiket   string
	qrToken     string
	status      string
	venueSeatID *int64
	issuedAt    *time.Time
	usedAt      *time.Time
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
	salesChannel string
	createdBy    *int64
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
		if strings.Contains(qLower, "for update") {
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

		var rows [][]driver.Value
		seen := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok && !seen[id] {
				if tRow, exists := c.state.tickets[id]; exists {
					seen[id] = true
					rows = append(rows, []driver.Value{tRow.id, tRow.eventID, tRow.kategoriID, tRow.venueAreaID, tRow.harga, tRow.kuota, tRow.terjual, time.Now(), time.Now()})
				}
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "events"`) {
		if len(c.state.eventsMap) > 0 {
			var rows [][]driver.Value
			seen := make(map[int64]bool)
			for _, a := range args {
				if id, ok := a.Value.(int64); ok && !seen[id] {
					if ev, exists := c.state.eventsMap[id]; exists {
						seen[id] = true
						var endVal driver.Value
						if ev.tanggalSelesai != nil {
							endVal = *ev.tanggalSelesai
						}
						evStatus := ev.status
						if evStatus == "" {
							evStatus = "upcoming"
						}
						rows = append(rows, []driver.Value{ev.id, ev.namaKonser, ev.foto, ev.tanggalMulai, endVal, evStatus, ev.venueID})
					}
				}
			}
			return &stubGenericRows{
				cols: []string{"id", "nama_konser", "foto", "tanggal_mulai", "tanggal_selesai", "status", "venue_id"},
				rows: rows,
			}, nil
		}
		if !c.state.eventExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "status", "penjualan_dibuka", "category_id", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "Konser FastTix", c.state.eventStatus, c.state.penjualanDibuka, int64(1), time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "venues"`) {
		var rows [][]driver.Value
		seen := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok && !seen[id] {
				if v, exists := c.state.venuesMap[id]; exists {
					seen[id] = true
					rows = append(rows, []driver.Value{v.id, v.nama, v.kota})
				}
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "nama", "kota"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "payments"`) {
		c.state.paymentQueries = append(c.state.paymentQueries, query)
		orderIDs := make(map[int64]bool)
		for _, a := range args {
			if oid, ok := a.Value.(int64); ok {
				orderIDs[oid] = true
			}
		}
		var rows [][]driver.Value
		for _, p := range c.state.paymentsList {
			if len(orderIDs) > 0 && !orderIDs[p.orderID] {
				continue
			}
			var payTypeVal, trxStatusVal driver.Value
			if p.paymentType != "" {
				payTypeVal = p.paymentType
			}
			if p.transactionStatus != "" {
				trxStatusVal = p.transactionStatus
			}
			rows = append(rows, []driver.Value{
				p.id, p.orderID, p.metodePembayaran, p.jumlahBayar, p.status,
				payTypeVal, trxStatusVal, p.createdAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "metode_pembayaran", "jumlah_bayar", "status", "payment_type", "transaction_status", "created_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "refunds"`) {
		orderIDs := make(map[int64]bool)
		for _, a := range args {
			if oid, ok := a.Value.(int64); ok {
				orderIDs[oid] = true
			}
		}
		var rows [][]driver.Value
		for _, rf := range c.state.refundsList {
			if len(orderIDs) > 0 && !orderIDs[rf.orderID] {
				continue
			}
			var midIDVal, reasonVal, manualVal, procAtVal driver.Value
			if rf.midtransRefundID != nil {
				midIDVal = *rf.midtransRefundID
			}
			if rf.reason != nil {
				reasonVal = *rf.reason
			}
			if rf.manualReference != nil {
				manualVal = *rf.manualReference
			}
			if rf.processedAt != nil {
				procAtVal = *rf.processedAt
			}
			rows = append(rows, []driver.Value{
				rf.id, rf.orderID, rf.refundType, rf.refundChannel, rf.refundKey,
				midIDVal, rf.ticketAmount, rf.adminFeeAmount, rf.totalRefundAmount,
				rf.status, reasonVal, manualVal, rf.requestedAt, procAtVal, rf.createdAt,
			})
		}
		return &stubGenericRows{
			cols: []string{
				"id", "order_id", "refund_type", "refund_channel", "refund_key",
				"midtrans_refund_id", "ticket_amount", "admin_fee_amount", "total_refund_amount",
				"status", "reason", "manual_reference", "requested_at", "processed_at", "created_at",
			},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "tickets"`) {
		c.state.ticketsQueried++
		if strings.Contains(qLower, "join order_items") {
			var filterUserID int64
			var filterStatus string
			var filterTicketID *int64
			var filterKodeTiket *string
			if strings.Contains(qLower, "orders.paid_at is not null") {
				if len(args) >= 2 {
					if uid, ok := args[0].Value.(int64); ok {
						filterUserID = uid
					}
					if tid, ok := args[1].Value.(int64); ok {
						filterTicketID = &tid
					} else if code, ok := args[1].Value.(string); ok {
						filterKodeTiket = &code
					}
				}
			} else if len(args) >= 3 {
				if uid, ok := args[0].Value.(int64); ok {
					filterUserID = uid
				}
				if st, ok := args[1].Value.(string); ok {
					filterStatus = st
				}
				if tid, ok := args[2].Value.(int64); ok {
					filterTicketID = &tid
				} else if code, ok := args[2].Value.(string); ok {
					filterKodeTiket = &code
				}
			}

			itemsByID := make(map[int64]stubOrderItemRow, len(c.state.orderItems))
			for _, it := range c.state.orderItems {
				itemsByID[it.id] = it
			}
			ordersByID := make(map[int64]stubOrderRow, len(c.state.orders))
			for _, ord := range c.state.orders {
				ordersByID[ord.id] = ord
			}

			var rows [][]driver.Value
			for _, tk := range c.state.ticketsList {
				if filterTicketID != nil && tk.id != *filterTicketID {
					continue
				}
				if filterKodeTiket != nil && tk.kodeTiket != *filterKodeTiket {
					continue
				}
				it, okItem := itemsByID[tk.orderItemID]
				if !okItem {
					continue
				}
				ord, okOrd := ordersByID[it.orderID]
				if !okOrd || ord.userID != filterUserID {
					continue
				}
				if filterStatus != "" {
					if ord.status != filterStatus {
						continue
					}
				} else {
					ordPaid := ord.status == "paid"
					ordCancelledPaid := ord.status == "cancelled" && ord.paidAt != nil
					if !ordPaid && !ordCancelledPaid {
						continue
					}
				}
				var venueSeatVal, issuedVal, usedVal driver.Value
				if tk.venueSeatID != nil {
					venueSeatVal = *tk.venueSeatID
				}
				if tk.issuedAt != nil {
					issuedVal = *tk.issuedAt
				}
				if tk.usedAt != nil {
					usedVal = *tk.usedAt
				}
				rows = append(rows, []driver.Value{tk.id, tk.orderItemID, tk.kodeTiket, tk.qrToken, tk.status, venueSeatVal, issuedVal, usedVal})
			}
			return &stubGenericRows{
				cols: []string{"id", "order_item_id", "kode_tiket", "qr_token", "status", "venue_seat_id", "issued_at", "used_at"},
				rows: rows,
			}, nil
		}

		itemIDs := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok {
				itemIDs[id] = true
			}
		}
		var rows [][]driver.Value
		for _, tk := range c.state.ticketsList {
			if len(itemIDs) > 0 && !itemIDs[tk.orderItemID] {
				continue
			}
			var venueSeatVal, issuedVal, usedVal driver.Value
			if tk.venueSeatID != nil {
				venueSeatVal = *tk.venueSeatID
			}
			if tk.issuedAt != nil {
				issuedVal = *tk.issuedAt
			}
			if tk.usedAt != nil {
				usedVal = *tk.usedAt
			}
			rows = append(rows, []driver.Value{tk.id, tk.orderItemID, tk.kodeTiket, tk.qrToken, tk.status, venueSeatVal, issuedVal, usedVal})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_item_id", "kode_tiket", "qr_token", "status", "venue_seat_id", "issued_at", "used_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "venue_seats"`) {
		var rows [][]driver.Value
		seen := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok && !seen[id] {
				if seat, exists := c.state.venueSeatsMap[id]; exists {
					seen[id] = true
					var barisVal driver.Value
					if seat.baris != nil {
						barisVal = *seat.baris
					}
					rows = append(rows, []driver.Value{seat.id, seat.venueAreaID, seat.nomorKursi, barisVal})
				}
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_area_id", "nomor_kursi", "baris"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "ticket_categories"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama_kategori", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "VIP", time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		if len(c.state.venueAreasMap) > 0 {
			var rows [][]driver.Value
			seen := make(map[int64]bool)
			for _, a := range args {
				if id, ok := a.Value.(int64); ok && !seen[id] {
					if area, exists := c.state.venueAreasMap[id]; exists {
						seen[id] = true
						rows = append(rows, []driver.Value{area.id, area.venueID, area.namaArea, area.tipe, int64(500), time.Now()})
					}
				}
			}
			return &stubGenericRows{
				cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas", "created_at"},
				rows: rows,
			}, nil
		}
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
		} else if strings.Contains(qLower, `"orders"."id"`) && len(args) >= 1 {
			if oid, ok := args[0].Value.(int64); ok {
				filterOrderID = &oid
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
			sc := o.salesChannel
			if sc == "" {
				sc = "online"
			}
			var cbVal driver.Value
			if o.createdBy != nil {
				cbVal = *o.createdBy
			}
			rows = append(rows, []driver.Value{
				o.id, o.kodeOrder, o.userID, o.namaPemesan, o.emailPemesan, o.noHP,
				o.subtotal, o.adminFee, o.totalHarga, o.status, sc, cbVal, expVal, paidVal, o.createdAt, o.updatedAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp", "subtotal", "admin_fee", "total_harga", "status", "sales_channel", "created_by", "expired_at", "paid_at", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "order_items"`) {
		c.state.orderQueries = append(c.state.orderQueries, query)
		if strings.Contains(qLower, `"order_items"."id"`) || strings.Contains(qLower, "where id in") {
			targetItemIDs := make(map[int64]bool)
			for _, a := range args {
				if id, ok := a.Value.(int64); ok {
					targetItemIDs[id] = true
				}
			}
			var rows [][]driver.Value
			for _, it := range c.state.orderItems {
				if len(targetItemIDs) > 0 && !targetItemIDs[it.id] {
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

	t.Run("GetMyOrders returns paginated orders of all statuses newest first with event/venue/payment and hides internal fields", func(t *testing.T) {
		creatorID := int64(88)
		state := &stubOrderDBState{
			orderTotal: 25,
			tickets: map[int64]stubOrderTicketRow{
				3: {id: 3, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 100, terjual: 10},
				4: {id: 4, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 200000, kuota: 50, terjual: 5},
			},
			eventsMap: map[int64]stubEventRow{
				1: {id: 1, namaKonser: "Konser FastTix Live", foto: "https://cdn.example.com/konser.jpg", tanggalMulai: now.Add(48 * time.Hour), venueID: 10},
			},
			venuesMap: map[int64]stubVenueRow{
				10: {id: 10, nama: "Stadion Utama GBK", kota: "Jakarta"},
			},
			orders: []stubOrderRow{
				{
					id: 4, kodeOrder: "FTX-20261214-PENDING4", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 200000, adminFee: 10000, totalHarga: 210000,
					status: "pending", salesChannel: "online", createdBy: &creatorID, expiredAt: &exp, createdAt: now, updatedAt: now,
				},
				{
					id: 3, kodeOrder: "FTX-20261213-PAID0003", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "paid", salesChannel: "offline", createdBy: &creatorID, paidAt: &paidAt, createdAt: now.Add(-1 * time.Hour), updatedAt: now.Add(-1 * time.Hour),
				},
				{
					id: 2, kodeOrder: "FTX-20261212-EXPIRED2", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "expired", salesChannel: "online", expiredAt: &paidAt, createdAt: now.Add(-2 * time.Hour), updatedAt: now.Add(-2 * time.Hour),
				},
				{
					id: 1, kodeOrder: "FTX-20261211-CANCEL01", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 150000, adminFee: 7500, totalHarga: 157500,
					status: "cancelled", salesChannel: "online", expiredAt: &paidAt, createdAt: now.Add(-3 * time.Hour), updatedAt: now.Add(-3 * time.Hour),
				},
				{
					id: 99, kodeOrder: "FTX-20261214-OTHER999", userID: 20,
					namaPemesan: "Lain", emailPemesan: "lain@example.com", noHP: "081299999999",
					subtotal: 100000, adminFee: 5000, totalHarga: 105000,
					status: "pending", salesChannel: "online", expiredAt: &exp, createdAt: now, updatedAt: now,
				},
			},
			orderItems: []stubOrderItemRow{
				{id: 14, orderID: 4, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 200000, quantity: 1, subtotal: 200000, createdAt: now},
				{id: 13, orderID: 3, eventTicketID: 3, namaTiket: "CAT1 - Festival", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now.Add(-1 * time.Hour)},
				{id: 12, orderID: 2, eventTicketID: 3, namaTiket: "CAT1 - Festival", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now.Add(-2 * time.Hour)},
				{id: 11, orderID: 1, eventTicketID: 3, namaTiket: "CAT1 - Festival", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now.Add(-3 * time.Hour)},
			},
			paymentsList: []stubPaymentRow{
				{id: 301, orderID: 3, metodePembayaran: "cash", jumlahBayar: 157500, status: "verified", verifiedBy: 77, notes: "INTERNAL CASHIER NOTE"},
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

		bodyStr := string(b)
		for _, forbidden := range []string{`"created_by"`, `"creator"`, `"verifier"`, `"verified_by"`, `"notes"`, `"organizer"`, `"kuota"`, `"terjual"`, "INTERNAL CASHIER NOTE", "FTX-20261214-OTHER999"} {
			if strings.Contains(bodyStr, forbidden) {
				t.Errorf("response leaked forbidden internal/other-user content %s: %s", forbidden, bodyStr)
			}
		}

		var parsed customerOrderListResponse
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if parsed.Pagination.Page != 1 || parsed.Pagination.Limit != 100 || parsed.Pagination.Total != 25 || parsed.Pagination.TotalPages != 1 {
			t.Errorf("unexpected pagination: %+v", parsed.Pagination)
		}
		if len(parsed.Data) != 4 {
			t.Fatalf("expected 4 orders (pending, paid, expired, cancelled) for customer 10, got %d", len(parsed.Data))
		}
		if parsed.Data[0].Status != "pending" || parsed.Data[0].PaymentStatus != "pending" || parsed.Data[0].ExpiredAt == nil ||
			parsed.Data[1].Status != "paid" || parsed.Data[1].PaymentStatus != "verified" || parsed.Data[1].ExpiredAt != nil ||
			parsed.Data[2].Status != "expired" || parsed.Data[3].Status != "cancelled" {
			t.Errorf("unexpected order statuses/channels/payment_statuses: %+v", parsed.Data)
		}
		if parsed.Data[0].Event == nil || parsed.Data[0].Event.NamaKonser != "Konser FastTix Live" || parsed.Data[0].Event.NamaVenue != "Stadion Utama GBK" || parsed.Data[0].Venue == nil {
			t.Errorf("expected event and venue summary in list DTO, got event=%+v venue=%+v", parsed.Data[0].Event, parsed.Data[0].Venue)
		}
		if parsed.Data[1].Payment == nil || parsed.Data[1].Payment.MetodePembayaran != "cash" || parsed.Data[1].Payment.Status != "verified" {
			t.Errorf("expected sanitized payment summary on paid order, got %+v", parsed.Data[1].Payment)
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
		var parsed customerOrderListResponse
		_ = json.Unmarshal(b, &parsed)
		if parsed.Pagination.Limit != 20 || parsed.Pagination.Total != 0 || parsed.Pagination.TotalPages != 0 || len(parsed.Data) != 0 {
			t.Errorf("unexpected empty order pagination: %+v", parsed)
		}
	})

	t.Run("GetMyOrderByID returns event, venue, payment, tickets only when paid, and 404 for other customer", func(t *testing.T) {
		state := &stubOrderDBState{
			tickets: map[int64]stubOrderTicketRow{
				4: {id: 4, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 50, terjual: 5},
			},
			eventsMap: map[int64]stubEventRow{
				1: {id: 1, namaKonser: "Konser FastTix Live", foto: "https://cdn.example.com/konser.jpg", tanggalMulai: now.Add(48 * time.Hour), venueID: 10},
			},
			venuesMap: map[int64]stubVenueRow{
				10: {id: 10, nama: "Stadion Utama GBK", kota: "Jakarta"},
			},
			orders: []stubOrderRow{
				{
					id: 5, kodeOrder: "FTX-20261213-PAID0005", userID: 10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 300000, adminFee: 15000, totalHarga: 315000,
					status: "paid", salesChannel: "online", expiredAt: &exp, paidAt: &paidAt, createdAt: now, updatedAt: now,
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
					subtotal: 100000, adminFee: 5000, totalHarga: 105000,
					status: "paid", salesChannel: "online", expiredAt: &exp, paidAt: &paidAt, createdAt: now, updatedAt: now,
				},
			},
			orderItems: []stubOrderItemRow{
				{id: 21, orderID: 5, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 2, subtotal: 300000, createdAt: now},
				{id: 22, orderID: 6, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
				{id: 23, orderID: 7, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
				{id: 24, orderID: 8, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
				{id: 25, orderID: 9, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 100000, quantity: 1, subtotal: 100000, createdAt: now},
			},
			paymentsList: []stubPaymentRow{
				{id: 401, orderID: 5, metodePembayaran: "transfer", jumlahBayar: 315000, status: "verified", verifiedBy: 77, notes: "SECRET NOTE"},
			},
			ticketsList: []stubTicketRow{
				{id: 901, orderItemID: 21, kodeTiket: "TIX-20261214-AAAA1111", qrToken: "550e8400-e29b-41d4-a716-446655440001", status: "valid", issuedAt: &paidAt},
				{id: 902, orderItemID: 21, kodeTiket: "TIX-20261214-BBBB2222", qrToken: "550e8400-e29b-41d4-a716-446655440002", status: "valid", issuedAt: &paidAt},
				// Stale ticket under non-paid order must NEVER be returned
				{id: 903, orderItemID: 22, kodeTiket: "TIX-20261214-STALE003", qrToken: "550e8400-e29b-41d4-a716-446655440003", status: "valid", issuedAt: &paidAt},
			},
		}
		setupStubOrderDB(t, state)

		app := newCustomerApp(10)

		// Paid order -> 200 with tickets, QR tokens, event, venue, and sanitized payment
		respOwn, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/5", nil))
		bOwn, _ := io.ReadAll(respOwn.Body)
		if respOwn.StatusCode != fiber.StatusOK {
			t.Fatalf("own paid order status = %d, expected 200, body = %s", respOwn.StatusCode, string(bOwn))
		}
		bodyOwnStr := string(bOwn)
		for _, forbidden := range []string{`"created_by"`, `"creator"`, `"verifier"`, `"verified_by"`, `"notes"`, `"organizer"`, `"kuota"`, `"terjual"`, "SECRET NOTE"} {
			if strings.Contains(bodyOwnStr, forbidden) {
				t.Errorf("detail response leaked forbidden field %s: %s", forbidden, bodyOwnStr)
			}
		}
		var parsedOwn customerOrderDetailResponse
		if err := json.Unmarshal(bOwn, &parsedOwn); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if parsedOwn.Data == nil || parsedOwn.Data.ID != 5 || len(parsedOwn.Data.Tickets) != 2 ||
			parsedOwn.Data.Tickets[0].QRToken == "" || parsedOwn.Data.Event == nil || parsedOwn.Data.Venue == nil || parsedOwn.Data.Payment == nil {
			t.Errorf("unexpected paid order detail response: %+v", parsedOwn.Data)
		}

		// Pending, expired, and cancelled orders -> 200 with empty tickets [] and NO QR tokens
		for _, oid := range []string{"6", "7", "8"} {
			state.ticketsQueried = 0
			respNonPaid, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/"+oid, nil))
			bNonPaid, _ := io.ReadAll(respNonPaid.Body)
			if respNonPaid.StatusCode != fiber.StatusOK {
				t.Fatalf("order %s status = %d, expected 200, body = %s", oid, respNonPaid.StatusCode, string(bNonPaid))
			}
			var parsedNonPaid customerOrderDetailResponse
			_ = json.Unmarshal(bNonPaid, &parsedNonPaid)
			if parsedNonPaid.Data == nil || len(parsedNonPaid.Data.Tickets) != 0 || strings.Contains(string(bNonPaid), "qr_token") || state.ticketsQueried != 0 {
				t.Errorf("order %s must return empty tickets without querying/exposing qr_token, got %s (queried=%d)", oid, string(bNonPaid), state.ticketsQueried)
			}
		}

		// Another customer's order -> 404 (prevents leaking existence)
		respOther, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/9", nil))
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

func TestGetOrders_DeterministicLatestPayment(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	baseTime := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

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

	// Setup mencakup semua 6 skenario sekaligus pada GET /api/orders dan diverifikasi juga per ID pada GET /api/orders/:id:
	// - Order 1: 1 payment saja (pending)
	// - Order 2: beberapa payment beda created_at (lama rejected, terbaru verified) -> urutan di stub dibalik sengaja
	// - Order 3: 2 payment dengan created_at PERSIS sama -> ID lebih besar (302) harus dipilih meski muncul lebih dulu/belakangan
	// - Order 4: 0 payment (tanpa payment)
	// - Order 5: payment order berbeda agar memastikan tidak tertukar antar order
	state := &stubOrderDBState{
		orderTotal: 5,
		orders: []stubOrderRow{
			{
				id: 5, kodeOrder: "FTX-ORDER-5", userID: 10,
				namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
				subtotal: 500000, adminFee: 25000, totalHarga: 525000,
				status: "pending", salesChannel: "online", createdAt: baseTime.Add(4 * time.Minute), updatedAt: baseTime.Add(4 * time.Minute),
			},
			{
				id: 4, kodeOrder: "FTX-ORDER-4", userID: 10,
				namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
				subtotal: 400000, adminFee: 20000, totalHarga: 420000,
				status: "pending", salesChannel: "online", createdAt: baseTime.Add(3 * time.Minute), updatedAt: baseTime.Add(3 * time.Minute),
			},
			{
				id: 3, kodeOrder: "FTX-ORDER-3", userID: 10,
				namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
				subtotal: 300000, adminFee: 15000, totalHarga: 315000,
				status: "pending", salesChannel: "online", createdAt: baseTime.Add(2 * time.Minute), updatedAt: baseTime.Add(2 * time.Minute),
			},
			{
				id: 2, kodeOrder: "FTX-ORDER-2", userID: 10,
				namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
				subtotal: 200000, adminFee: 10000, totalHarga: 210000,
				status: "paid", salesChannel: "online", createdAt: baseTime.Add(1 * time.Minute), updatedAt: baseTime.Add(1 * time.Minute),
			},
			{
				id: 1, kodeOrder: "FTX-ORDER-1", userID: 10,
				namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
				subtotal: 100000, adminFee: 5000, totalHarga: 105000,
				status: "pending", salesChannel: "online", createdAt: baseTime, updatedAt: baseTime,
			},
		},
		paymentsList: []stubPaymentRow{
			// Order 1: satu payment
			{id: 101, orderID: 1, metodePembayaran: "midtrans", jumlahBayar: 105000, status: "pending", paymentType: "qris", transactionStatus: "pending", createdAt: baseTime},
			// Order 2: terbaru (verified) muncul di awal, yang lama (rejected) muncul di akhir (menguji agar tidak tertimpa balik ke lama)
			{id: 202, orderID: 2, metodePembayaran: "midtrans", jumlahBayar: 210000, status: "verified", paymentType: "qris", transactionStatus: "settlement", createdAt: baseTime.Add(5 * time.Minute)},
			{id: 201, orderID: 2, metodePembayaran: "midtrans", jumlahBayar: 210000, status: "rejected", paymentType: "echannel", transactionStatus: "deny", createdAt: baseTime.Add(1 * time.Minute)},
			// Order 3: dua payment dengan created_at identik -> ID lebih besar (302, bank_transfer/pending) harus menang atas 301 (credit_card/rejected)
			{id: 302, orderID: 3, metodePembayaran: "midtrans", jumlahBayar: 315000, status: "pending", paymentType: "bank_transfer", transactionStatus: "pending", createdAt: baseTime.Add(2 * time.Minute)},
			{id: 301, orderID: 3, metodePembayaran: "midtrans", jumlahBayar: 315000, status: "rejected", paymentType: "credit_card", transactionStatus: "deny", createdAt: baseTime.Add(2 * time.Minute)},
			// Order 4: tanpa payment (tidak ada entri)
			// Order 5: payment milik order 5 sendiri
			{id: 501, orderID: 5, metodePembayaran: "midtrans", jumlahBayar: 525000, status: "rejected", paymentType: "gopay", transactionStatus: "expire", createdAt: baseTime.Add(4 * time.Minute)},
		},
	}
	setupStubOrderDB(t, state)
	app := newCustomerApp(10)

	t.Run("GET /api/orders returns newest deterministic payment per order across single, multi, tie, empty, and distinct orders", func(t *testing.T) {
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders", nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}

		var parsed customerOrderListResponse
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if len(parsed.Data) != 5 {
			t.Fatalf("expected 5 orders, got %d", len(parsed.Data))
		}

		byOrderID := make(map[int64]customerOrderSummaryDTO, len(parsed.Data))
		for _, ord := range parsed.Data {
			byOrderID[ord.ID] = ord
		}

		// 1. Order 1: single payment
		o1 := byOrderID[1]
		if o1.Payment == nil || o1.Payment.Status != "pending" || o1.Payment.JumlahBayar != 105000 {
			t.Errorf("Order 1 single payment mismatch: %+v", o1.Payment)
		}

		// 2 & 3. Order 2: newest verified wins over older rejected
		o2 := byOrderID[2]
		if o2.Payment == nil || o2.Payment.Status != "verified" || o2.PaymentStatus != "verified" ||
			o2.Payment.TransactionStatus == nil || *o2.Payment.TransactionStatus != "settlement" ||
			o2.Payment.PaymentType == nil || *o2.Payment.PaymentType != "qris" {
			t.Errorf("Order 2 expected newest verified/settlement/qris payment, got payment=%+v status=%q", o2.Payment, o2.PaymentStatus)
		}

		// 4. Order 3: same created_at -> largest ID (302 -> bank_transfer/pending) wins over 301
		o3 := byOrderID[3]
		if o3.Payment == nil || o3.Payment.Status != "pending" ||
			o3.Payment.PaymentType == nil || *o3.Payment.PaymentType != "bank_transfer" {
			t.Errorf("Order 3 expected tie-breaker largest ID payment (bank_transfer/pending), got %+v", o3.Payment)
		}

		// 5. Order 4: no payment -> nil payment without error or dummy
		o4 := byOrderID[4]
		if o4.Payment != nil || o4.PaymentStatus != "pending" {
			t.Errorf("Order 4 without payment expected nil payment and fallback status pending, got payment=%+v payment_status=%q", o4.Payment, o4.PaymentStatus)
		}

		// 6. Order 5: separate order payment does not mix with Order 1-4
		o5 := byOrderID[5]
		if o5.Payment == nil || o5.Payment.Status != "rejected" || o5.Payment.JumlahBayar != 525000 ||
			o5.Payment.PaymentType == nil || *o5.Payment.PaymentType != "gopay" {
			t.Errorf("Order 5 payment mismatch or cross-order leak: %+v", o5.Payment)
		}

		hasDeterministicOrderBy := false
		for _, q := range state.paymentQueries {
			if strings.Contains(strings.ToLower(q), "order by created_at desc, id desc") {
				hasDeterministicOrderBy = true
			}
		}
		if !hasDeterministicOrderBy {
			t.Errorf("expected SQL query with ORDER BY created_at DESC, id DESC, got %v", state.paymentQueries)
		}
	})

	t.Run("GET /api/orders/:id also selects newest deterministic payment and handles tie and empty payment", func(t *testing.T) {
		// Order 2 detail -> newest verified payment
		resp2, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/2", nil))
		b2, _ := io.ReadAll(resp2.Body)
		var res2 customerOrderDetailResponse
		_ = json.Unmarshal(b2, &res2)
		if resp2.StatusCode != fiber.StatusOK || res2.Data == nil || res2.Data.Payment == nil ||
			res2.Data.Payment.Status != "verified" {
			t.Errorf("GET /api/orders/2 expected verified payment, got code=%d data=%+v", resp2.StatusCode, res2.Data)
		}

		// Order 3 detail -> tie-breaker largest ID payment
		resp3, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/3", nil))
		b3, _ := io.ReadAll(resp3.Body)
		var res3 customerOrderDetailResponse
		_ = json.Unmarshal(b3, &res3)
		if resp3.StatusCode != fiber.StatusOK || res3.Data == nil || res3.Data.Payment == nil ||
			res3.Data.Payment.Status != "pending" || res3.Data.Payment.PaymentType == nil || *res3.Data.Payment.PaymentType != "bank_transfer" {
			t.Errorf("GET /api/orders/3 expected tie-breaker payment 302, got code=%d data=%+v", resp3.StatusCode, res3.Data)
		}

		// Order 4 detail -> no payment
		resp4, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/4", nil))
		b4, _ := io.ReadAll(resp4.Body)
		var res4 customerOrderDetailResponse
		_ = json.Unmarshal(b4, &res4)
		if resp4.StatusCode != fiber.StatusOK || res4.Data == nil || res4.Data.Payment != nil {
			t.Errorf("GET /api/orders/4 expected nil payment, got code=%d data=%+v", resp4.StatusCode, res4.Data)
		}
	})

	t.Run("selects newest payment regardless of ascending or descending database row return order", func(t *testing.T) {
		ascState := &stubOrderDBState{
			orderTotal: 2,
			orders: []stubOrderRow{
				{id: 2, kodeOrder: "FTX-ORDER-2", userID: 10, totalHarga: 210000, status: "paid", salesChannel: "online", createdAt: baseTime},
				{id: 3, kodeOrder: "FTX-ORDER-3", userID: 10, totalHarga: 315000, status: "pending", salesChannel: "online", createdAt: baseTime},
			},
			paymentsList: []stubPaymentRow{
				// Urutan ASC (lama dulu baru terbaru, ID kecil dulu baru besar)
				{id: 201, orderID: 2, metodePembayaran: "midtrans", jumlahBayar: 210000, status: "rejected", transactionStatus: "deny", createdAt: baseTime.Add(1 * time.Minute)},
				{id: 202, orderID: 2, metodePembayaran: "midtrans", jumlahBayar: 210000, status: "verified", transactionStatus: "settlement", createdAt: baseTime.Add(5 * time.Minute)},
				{id: 301, orderID: 3, metodePembayaran: "midtrans", jumlahBayar: 315000, status: "rejected", paymentType: "credit_card", createdAt: baseTime.Add(2 * time.Minute)},
				{id: 302, orderID: 3, metodePembayaran: "midtrans", jumlahBayar: 315000, status: "pending", paymentType: "bank_transfer", createdAt: baseTime.Add(2 * time.Minute)},
			},
		}
		setupStubOrderDB(t, ascState)
		ascApp := newCustomerApp(10)

		resp, _ := ascApp.Test(httptest.NewRequest(http.MethodGet, "/api/orders", nil))
		b, _ := io.ReadAll(resp.Body)
		var parsed customerOrderListResponse
		_ = json.Unmarshal(b, &parsed)
		byID := make(map[int64]customerOrderSummaryDTO, len(parsed.Data))
		for _, ord := range parsed.Data {
			byID[ord.ID] = ord
		}
		if byID[2].Payment == nil || byID[2].Payment.Status != "verified" {
			t.Errorf("Order 2 ASC order expected verified payment, got %+v", byID[2].Payment)
		}
		if byID[3].Payment == nil || byID[3].Payment.PaymentType == nil || *byID[3].Payment.PaymentType != "bank_transfer" {
			t.Errorf("Order 3 ASC order expected largest ID 302, got %+v", byID[3].Payment)
		}
	})
}

func TestCustomerOrderAndTicketSeatMetadata(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	seatID := int64(88)
	barisA := "A"
	paidAt := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	state := &stubOrderDBState{
		orders: []stubOrderRow{
			{id: 50, kodeOrder: "FTX-SEAT-01", userID: 10, namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "08123", subtotal: 300000, adminFee: 15000, totalHarga: 315000, status: "paid", salesChannel: "online", paidAt: &paidAt, createdAt: paidAt, updatedAt: paidAt},
		},
		orderItems: []stubOrderItemRow{
			{id: 501, orderID: 50, eventTicketID: 71, namaTiket: "Regular - CAT 1", harga: 150000, quantity: 1, subtotal: 150000, createdAt: paidAt},
			{id: 502, orderID: 50, eventTicketID: 72, namaTiket: "Festival - Standing", harga: 150000, quantity: 1, subtotal: 150000, createdAt: paidAt},
		},
		tickets: map[int64]stubOrderTicketRow{
			71: {id: 71, eventID: 1, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 100, terjual: 1},
			72: {id: 72, eventID: 1, kategoriID: 2, venueAreaID: 5, harga: 150000, kuota: 100, terjual: 1},
		},
		eventsMap: map[int64]stubEventRow{
			1: {id: 1, namaKonser: "FastTix Fest", tanggalMulai: paidAt.Add(24 * time.Hour), venueID: 10},
		},
		venuesMap: map[int64]stubVenueRow{
			10: {id: 10, nama: "Indonesia Arena", kota: "Jakarta"},
		},
		venueAreasMap: map[int64]stubVenueAreaRow{
			4: {id: 4, venueID: 10, namaArea: "CAT 1", tipe: "seating"},
			5: {id: 5, venueID: 10, namaArea: "Festival", tipe: "standing"},
		},
		venueSeatsMap: map[int64]stubVenueSeatRow{
			88: {id: 88, venueAreaID: 4, nomorKursi: "A12", baris: &barisA},
		},
		ticketsList: []stubTicketRow{
			{id: 701, orderItemID: 501, kodeTiket: "TIX-SEAT-A12", qrToken: "550e8400-e29b-41d4-a716-446655440011", status: "valid", venueSeatID: &seatID, issuedAt: &paidAt},
			{id: 702, orderItemID: 502, kodeTiket: "TIX-STAND-01", qrToken: "550e8400-e29b-41d4-a716-446655440012", status: "valid", venueSeatID: nil, issuedAt: &paidAt},
		},
	}
	setupStubOrderDB(t, state)

	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("userID", 10)
		c.Locals("userRole", "customer")
		return c.Next()
	})
	app.Get("/api/orders/:id", GetMyOrderByID)
	app.Get("/api/orders/:id/tickets", GetMyOrderTickets)
	app.Get("/api/tickets/:identifier", GetMyTicketDetail)

	// 1. Order detail includes seat metadata + tipe_area
	respOrder, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/50", nil))
	bOrder, _ := io.ReadAll(respOrder.Body)
	if respOrder.StatusCode != fiber.StatusOK {
		t.Fatalf("GET /api/orders/50 = %d, body = %s", respOrder.StatusCode, string(bOrder))
	}
	var parsedOrder customerOrderDetailResponse
	if err := json.Unmarshal(bOrder, &parsedOrder); err != nil {
		t.Fatalf("unmarshal order detail: %v", err)
	}
	if len(parsedOrder.Data.Tickets) != 2 {
		t.Fatalf("expected 2 tickets, got %d", len(parsedOrder.Data.Tickets))
	}
	t0, t1 := parsedOrder.Data.Tickets[0], parsedOrder.Data.Tickets[1]
	if t0.VenueSeatID == nil || *t0.VenueSeatID != 88 || t0.NomorKursi == nil || *t0.NomorKursi != "A12" ||
		t0.BarisKursi == nil || *t0.BarisKursi != "A" || t0.TipeArea != "seating" {
		t.Errorf("unexpected seated ticket DTO on order detail: %+v", t0)
	}
	if t1.VenueSeatID != nil || t1.NomorKursi != nil || t1.BarisKursi != nil || t1.TipeArea != "standing" {
		t.Errorf("unexpected standing ticket DTO on order detail: %+v", t1)
	}

	// 2. Order tickets list endpoint
	respList, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/orders/50/tickets", nil))
	bList, _ := io.ReadAll(respList.Body)
	if respList.StatusCode != fiber.StatusOK {
		t.Fatalf("GET /api/orders/50/tickets = %d, body = %s", respList.StatusCode, string(bList))
	}
	var parsedList customerTicketListResponse
	if err := json.Unmarshal(bList, &parsedList); err != nil {
		t.Fatalf("unmarshal ticket list: %v", err)
	}
	if len(parsedList.Data) != 2 || parsedList.Data[0].NomorKursi == nil || *parsedList.Data[0].NomorKursi != "A12" || parsedList.Data[1].TipeArea != "standing" {
		t.Errorf("unexpected ticket list DTOs: %+v", parsedList.Data)
	}

	// 3. Single ticket detail endpoint
	respSingle, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/tickets/TIX-SEAT-A12", nil))
	bSingle, _ := io.ReadAll(respSingle.Body)
	if respSingle.StatusCode != fiber.StatusOK {
		t.Fatalf("GET /api/tickets/TIX-SEAT-A12 = %d, body = %s", respSingle.StatusCode, string(bSingle))
	}
	var parsedSingle customerTicketDetailResponse
	if err := json.Unmarshal(bSingle, &parsedSingle); err != nil {
		t.Fatalf("unmarshal ticket detail: %v", err)
	}
	if parsedSingle.Data == nil || parsedSingle.Data.NomorKursi == nil || *parsedSingle.Data.NomorKursi != "A12" ||
		parsedSingle.Data.BarisKursi == nil || *parsedSingle.Data.BarisKursi != "A" || parsedSingle.Data.TipeArea != "seating" {
		t.Errorf("unexpected single ticket DTO: %+v", parsedSingle.Data)
	}
}
