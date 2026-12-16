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
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type stubPayOrderRow struct {
	id           int64
	kodeOrder    string
	userID       *int64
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

type stubPayOrderItemRow struct {
	id            int64
	orderID       int64
	eventTicketID int64
	namaTiket     string
	harga         int64
	quantity      int
	subtotal      int64
	createdAt     time.Time
}

type stubPayPaymentRow struct {
	id                    int64
	orderID               int64
	metodePembayaran      string
	jumlahBayar           int64
	buktiPembayaran       *string
	status                string
	verifiedBy            *int64
	verifiedAt            *time.Time
	notes                 *string
	midtransOrderID       *string
	midtransTransactionID *string
	paymentType           *string
	transactionStatus     *string
	settlementTime        *time.Time
	snapToken             *string
	snapRedirectURL       *string
	createdAt             time.Time
	updatedAt             time.Time
}

type stubPayTicketRow struct {
	id          int64
	orderItemID int64
	kodeTiket   string
	qrToken     string
	status      string
	venueSeatID *int64
}

type stubPayDBState struct {
	mu              sync.Mutex
	txMu            sync.Mutex
	orders          map[int64]stubPayOrderRow
	orderItems      []stubPayOrderItemRow
	eventStatus     string
	payments        []stubPayPaymentRow
	tickets         []stubPayTicketRow
	nextPaymentID   int64
	nextTicketID    int64
	commitCount     int
	rollbackCount   int
	insertPayErr    error
	checkOrderLocks int
}

func newStubPayDBState() *stubPayDBState {
	return &stubPayDBState{
		orders:        make(map[int64]stubPayOrderRow),
		eventStatus:   "ongoing",
		nextPaymentID: 1,
		nextTicketID:  1,
	}
}

var stubPayDriverCounter atomic.Int64

type stubPayDriver struct {
	state *stubPayDBState
}

func (d *stubPayDriver) Open(_ string) (driver.Conn, error) {
	return &stubPayConn{state: d.state}, nil
}

type stubPayConn struct {
	state *stubPayDBState
	tx    *stubPayTx
}

type stubPayTx struct {
	conn          *stubPayConn
	stagePayments []stubPayPaymentRow
	stageNextID   int64
}

func clonePaySlice(src []stubPayPaymentRow) []stubPayPaymentRow {
	dst := make([]stubPayPaymentRow, len(src))
	copy(dst, src)
	return dst
}

func (c *stubPayConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *stubPayConn) Close() error { return nil }

func (c *stubPayConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *stubPayConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.state.txMu.Lock()
	c.state.mu.Lock()
	tx := &stubPayTx{
		conn:          c,
		stagePayments: clonePaySlice(c.state.payments),
		stageNextID:   c.state.nextPaymentID,
	}
	c.state.mu.Unlock()
	c.tx = tx
	return tx, nil
}

func (t *stubPayTx) Commit() error {
	t.conn.state.mu.Lock()
	t.conn.state.payments = t.stagePayments
	t.conn.state.nextPaymentID = t.stageNextID
	t.conn.state.commitCount++
	t.conn.state.mu.Unlock()
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (t *stubPayTx) Rollback() error {
	t.conn.state.mu.Lock()
	t.conn.state.rollbackCount++
	t.conn.state.mu.Unlock()
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (c *stubPayConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `update "payments"`) {
		cols := parseSetColumns(query, args)
		rawID, ok := parseWhereClauseArg(reWhereIDArg, query, args)
		if !ok && len(args) > 0 {
			rawID = args[len(args)-1].Value
		}
		targetID, _ := extractInt64FromDriverValue(rawID)

		targetSlice := c.state.payments
		if c.tx != nil {
			targetSlice = c.tx.stagePayments
		}
		updated := int64(0)
		for i := range targetSlice {
			if targetID > 0 && targetSlice[i].id != targetID {
				continue
			}
			if st, ok := cols["status"].(string); ok {
				targetSlice[i].status = st
			}
			if ts, ok := cols["transaction_status"].(string); ok {
				tsCopy := ts
				targetSlice[i].transactionStatus = &tsCopy
			}
			if pt, ok := cols["payment_type"].(string); ok {
				ptCopy := pt
				targetSlice[i].paymentType = &ptCopy
			}
			if tid, ok := cols["midtrans_transaction_id"].(string); ok {
				tidCopy := tid
				targetSlice[i].midtransTransactionID = &tidCopy
			}
			if tm, ok := cols["settlement_time"].(time.Time); ok {
				tmCopy := tm
				targetSlice[i].settlementTime = &tmCopy
			}
			updated++
		}
		return driver.RowsAffected(updated), nil
	}

	if strings.Contains(qLower, `update "orders"`) {
		cols := parseSetColumns(query, args)
		rawID, ok := parseWhereClauseArg(reWhereIDArg, query, args)
		if !ok && len(args) > 0 {
			rawID = args[len(args)-1].Value
		}
		targetID, _ := extractInt64FromDriverValue(rawID)
		if ord, exists := c.state.orders[targetID]; exists {
			if st, ok := cols["status"].(string); ok {
				ord.status = st
			}
			if tm, ok := cols["paid_at"].(time.Time); ok {
				tmCopy := tm
				ord.paidAt = &tmCopy
			}
			c.state.orders[targetID] = ord
			return driver.RowsAffected(1), nil
		}
		return driver.RowsAffected(0), nil
	}

	return driver.RowsAffected(1), nil
}

func parseInsertColumnList(query string) []string {
	openIdx := strings.IndexByte(query, '(')
	closeIdx := strings.IndexByte(query, ')')
	if openIdx < 0 || closeIdx <= openIdx {
		return nil
	}
	rawCols := strings.Split(query[openIdx+1:closeIdx], ",")
	cols := make([]string, 0, len(rawCols))
	for _, col := range rawCols {
		clean := strings.Trim(strings.TrimSpace(col), `"`)
		cols = append(cols, strings.ToLower(clean))
	}
	return cols
}

func driverValStringPtr(v interface{}) *string {
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}

func driverValInt64Ptr(v interface{}) *int64 {
	if v == nil {
		return nil
	}
	n, ok := v.(int64)
	if !ok {
		return nil
	}
	return &n
}

func driverValTimePtr(v interface{}) *time.Time {
	if v == nil {
		return nil
	}
	tm, ok := v.(time.Time)
	if !ok {
		return nil
	}
	return &tm
}

func (c *stubPayConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)

	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `insert into "payments"`) {
		if c.state.insertPayErr != nil {
			return nil, c.state.insertPayErr
		}
		cols := parseInsertColumnList(query)
		if len(cols) != len(args) {
			return nil, fmt.Errorf("insert payments column/arg mismatch: %d cols vs %d args", len(cols), len(args))
		}

		var row stubPayPaymentRow
		for idx, colName := range cols {
			val := args[idx].Value
			switch colName {
			case "order_id":
				row.orderID, _ = val.(int64)
			case "metode_pembayaran":
				row.metodePembayaran, _ = val.(string)
			case "jumlah_bayar":
				row.jumlahBayar, _ = val.(int64)
			case "bukti_pembayaran":
				row.buktiPembayaran = driverValStringPtr(val)
			case "status":
				row.status, _ = val.(string)
			case "verified_by":
				row.verifiedBy = driverValInt64Ptr(val)
			case "verified_at":
				row.verifiedAt = driverValTimePtr(val)
			case "notes":
				row.notes = driverValStringPtr(val)
			case "midtrans_order_id":
				row.midtransOrderID = driverValStringPtr(val)
			case "midtrans_transaction_id":
				row.midtransTransactionID = driverValStringPtr(val)
			case "payment_type":
				row.paymentType = driverValStringPtr(val)
			case "transaction_status":
				row.transactionStatus = driverValStringPtr(val)
			case "settlement_time":
				row.settlementTime = driverValTimePtr(val)
			case "snap_token":
				row.snapToken = driverValStringPtr(val)
			case "snap_redirect_url":
				row.snapRedirectURL = driverValStringPtr(val)
			case "created_at":
				if tm, ok := val.(time.Time); ok {
					row.createdAt = tm
				}
			case "updated_at":
				if tm, ok := val.(time.Time); ok {
					row.updatedAt = tm
				}
			}
		}

		// Cek unique midtrans_order_id terhadap state yang berlaku.
		paymentsSlice := c.state.payments
		if c.tx != nil {
			paymentsSlice = c.tx.stagePayments
		}
		if row.midtransOrderID != nil {
			for _, existing := range paymentsSlice {
				if existing.midtransOrderID != nil && *existing.midtransOrderID == *row.midtransOrderID {
					return nil, errors.New(`ERROR: duplicate key value violates unique constraint "payments_midtrans_order_id_key" (SQLSTATE 23505)`)
				}
			}
		}

		if c.tx != nil {
			row.id = c.tx.stageNextID
			c.tx.stageNextID++
			c.tx.stagePayments = append(c.tx.stagePayments, row)
		} else {
			row.id = c.state.nextPaymentID
			c.state.nextPaymentID++
			c.state.payments = append(c.state.payments, row)
		}

		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{row.id}}}, nil
	}

	if strings.Contains(qLower, `from "orders"`) {
		if strings.Contains(qLower, "for update") {
			c.state.checkOrderLocks++
		}
		var orderID, userID int64
		hasUserFilter := strings.Contains(qLower, "user_id =")
		if len(args) >= 1 {
			orderID, _ = args[0].Value.(int64)
		}
		if hasUserFilter && len(args) >= 2 {
			userID, _ = args[1].Value.(int64)
		}

		ord, ok := c.state.orders[orderID]
		if !ok || (hasUserFilter && (ord.userID == nil || *ord.userID != userID)) {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}

		var uIDVal, createdByVal, expiredAtVal, paidAtVal driver.Value
		if ord.userID != nil {
			uIDVal = *ord.userID
		}
		if ord.createdBy != nil {
			createdByVal = *ord.createdBy
		}
		if ord.expiredAt != nil {
			expiredAtVal = *ord.expiredAt
		}
		if ord.paidAt != nil {
			paidAtVal = *ord.paidAt
		}

		return &stubGenericRows{
			cols: []string{
				"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp",
				"subtotal", "admin_fee", "total_harga", "status", "sales_channel",
				"created_by", "expired_at", "paid_at", "created_at", "updated_at",
			},
			rows: [][]driver.Value{{
				ord.id, ord.kodeOrder, uIDVal, ord.namaPemesan, ord.emailPemesan, ord.noHP,
				ord.subtotal, ord.adminFee, ord.totalHarga, ord.status, ord.salesChannel,
				createdByVal, expiredAtVal, paidAtVal, ord.createdAt, ord.updatedAt,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "order_items"`) {
		var targetOrderID int64
		if len(args) >= 1 {
			targetOrderID, _ = args[0].Value.(int64)
		}
		var rows [][]driver.Value
		for _, it := range c.state.orderItems {
			if it.orderID == targetOrderID {
				rows = append(rows, []driver.Value{
					it.id, it.orderID, it.eventTicketID, it.namaTiket, it.harga, int64(it.quantity), it.subtotal, it.createdAt,
				})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "event_ticket_id", "nama_tiket", "harga", "quantity", "subtotal", "created_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "tickets"`) {
		if strings.Contains(qLower, "count(") {
			var targetOrderID int64
			if len(args) >= 1 {
				targetOrderID, _ = extractInt64FromDriverValue(args[0].Value)
			}
			orderItemIDs := make(map[int64]bool)
			for _, it := range c.state.orderItems {
				if targetOrderID == 0 || it.orderID == targetOrderID {
					orderItemIDs[it.id] = true
				}
			}
			var count int64
			for _, tk := range c.state.tickets {
				if orderItemIDs[tk.orderItemID] {
					count++
				}
			}
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{count}}}, nil
		}
		var itemIDs = make(map[int64]bool)
		for _, a := range args {
			if id, ok := extractInt64FromDriverValue(a.Value); ok {
				itemIDs[id] = true
			}
		}
		var rows [][]driver.Value
		for _, tk := range c.state.tickets {
			if len(itemIDs) > 0 && !itemIDs[tk.orderItemID] {
				continue
			}
			rows = append(rows, []driver.Value{tk.id, tk.orderItemID, tk.kodeTiket, tk.qrToken, tk.status})
		}
		return &stubGenericRows{cols: []string{"id", "order_item_id", "kode_tiket", "qr_token", "status"}, rows: rows}, nil
	}

	if strings.Contains(qLower, `insert into "tickets"`) {
		cols := parseInsertColumnList(query)
		if len(cols) > 0 && len(args) >= len(cols) {
			numRows := len(args) / len(cols)
			retRows := make([][]driver.Value, 0, numRows)
			for r := 0; r < numRows; r++ {
				var tk stubPayTicketRow
				for colIdx, colName := range cols {
					val := args[r*len(cols)+colIdx].Value
					switch colName {
					case "order_item_id":
						tk.orderItemID, _ = extractInt64FromDriverValue(val)
					case "kode_tiket":
						tk.kodeTiket, _ = val.(string)
					case "qr_token":
						tk.qrToken, _ = val.(string)
					case "status":
						tk.status, _ = val.(string)
					case "venue_seat_id":
						if sid, ok := extractInt64FromDriverValue(val); ok {
							tk.venueSeatID = &sid
						}
					}
				}
				tk.id = c.state.nextTicketID
				c.state.nextTicketID++
				c.state.tickets = append(c.state.tickets, tk)
				retRows = append(retRows, []driver.Value{tk.id})
			}
			return &stubGenericRows{cols: []string{"id"}, rows: retRows}, nil
		}
		return &stubGenericRows{cols: []string{"id"}}, nil
	}

	if strings.Contains(qLower, `from "payments"`) {
		paymentsSlice := c.state.payments
		if c.tx != nil {
			paymentsSlice = c.tx.stagePayments
		}

		var targetOrderID int64
		var filterMidtransOrderID string
		var filterStatus, filterMetode string
		var filterPaymentID int64
		hasMidtransFilter := strings.Contains(qLower, "midtrans_order_id =")
		hasCompositeFilter := strings.Contains(qLower, "status =") && strings.Contains(qLower, "metode_pembayaran =")
		hasIDAndOrderFilter := strings.Contains(qLower, "where id =") && strings.Contains(qLower, "and order_id =")
		if hasMidtransFilter && len(args) >= 1 {
			filterMidtransOrderID, _ = args[0].Value.(string)
		} else if hasIDAndOrderFilter && len(args) >= 2 {
			filterPaymentID, _ = args[0].Value.(int64)
			targetOrderID, _ = args[1].Value.(int64)
		} else {
			if len(args) >= 1 {
				targetOrderID, _ = args[0].Value.(int64)
			}
			if hasCompositeFilter && len(args) >= 3 {
				filterStatus, _ = args[1].Value.(string)
				filterMetode, _ = args[2].Value.(string)
			}
		}

		var rows [][]driver.Value
		for i := len(paymentsSlice) - 1; i >= 0; i-- {
			p := paymentsSlice[i]
			if hasMidtransFilter {
				if p.midtransOrderID == nil || *p.midtransOrderID != filterMidtransOrderID {
					continue
				}
			} else {
				if p.orderID != targetOrderID {
					continue
				}
				if hasIDAndOrderFilter && p.id != filterPaymentID {
					continue
				}
				if hasCompositeFilter {
					if p.status != filterStatus || p.metodePembayaran != filterMetode {
						continue
					}
				}
			}
			rows = append(rows, []driver.Value{
				p.id, p.orderID, p.metodePembayaran, p.jumlahBayar,
				stringPtrDriverVal(p.buktiPembayaran), p.status,
				int64PtrDriverVal(p.verifiedBy), timePtrDriverVal(p.verifiedAt),
				stringPtrDriverVal(p.notes), stringPtrDriverVal(p.midtransOrderID),
				stringPtrDriverVal(p.midtransTransactionID), stringPtrDriverVal(p.paymentType),
				stringPtrDriverVal(p.transactionStatus), timePtrDriverVal(p.settlementTime),
				stringPtrDriverVal(p.snapToken), stringPtrDriverVal(p.snapRedirectURL),
				p.createdAt, p.updatedAt,
			})
		}

		return &stubGenericRows{
			cols: []string{
				"id", "order_id", "metode_pembayaran", "jumlah_bayar",
				"bukti_pembayaran", "status", "verified_by", "verified_at",
				"notes", "midtrans_order_id", "midtrans_transaction_id",
				"payment_type", "transaction_status", "settlement_time",
				"snap_token", "snap_redirect_url", "created_at", "updated_at",
			},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "event_tickets"`) {
		var rows [][]driver.Value
		seen := make(map[int64]bool)
		for _, a := range args {
			if ticketID, ok := a.Value.(int64); ok && !seen[ticketID] {
				seen[ticketID] = true
				rows = append(rows, []driver.Value{
					ticketID, int64(1), int64(1), int64(4), int64(150000), int64(100), int64(2), time.Now(), time.Now(),
				})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "events"`) {
		evID := int64(1)
		if len(args) >= 1 {
			if id, ok := args[0].Value.(int64); ok && id > 0 {
				evID = id
			}
		}
		evStatus := c.state.eventStatus
		if evStatus == "" {
			evStatus = "ongoing"
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "status", "penjualan_dibuka", "category_id", "created_at", "updated_at"},
			rows: [][]driver.Value{{evID, "Konser FastTix", evStatus, true, int64(1), time.Now(), time.Now()}},
		}, nil
	}

	return &stubGenericRows{cols: []string{"id"}}, nil
}

func stringPtrDriverVal(p *string) driver.Value {
	if p == nil {
		return nil
	}
	return *p
}

func int64PtrDriverVal(p *int64) driver.Value {
	if p == nil {
		return nil
	}
	return *p
}

func timePtrDriverVal(p *time.Time) driver.Value {
	if p == nil {
		return nil
	}
	return *p
}

func setupStubPayDB(t *testing.T, state *stubPayDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_pay_pg_%d", stubPayDriverCounter.Add(1))
	sql.Register(driverName, &stubPayDriver{state: state})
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

func setupTestMidtransEnvAndHook(t *testing.T, srv *httptest.Server, timeout time.Duration) {
	t.Helper()
	t.Setenv("MIDTRANS_ENVIRONMENT", "sandbox")
	t.Setenv("MIDTRANS_SERVER_KEY", "SB-Mid-server-SECRET_UNIT_TEST")
	t.Setenv("MIDTRANS_CLIENT_KEY", "SB-Mid-client-SECRET_UNIT_TEST")
	t.Setenv("MIDTRANS_SIGNATURE_KEY", "SB-Mid-sig-SECRET_UNIT_TEST")

	origLoad := loadMidtransConfigFunc
	t.Cleanup(func() { loadMidtransConfigFunc = origLoad })

	loadMidtransConfigFunc = func() (*config.MidtransConfig, error) {
		cfg, err := config.LoadMidtransConfig()
		if err != nil {
			return nil, err
		}
		if srv != nil {
			cfg.SnapBaseURL = srv.URL
			cfg.CoreAPIBaseURL = srv.URL
			if timeout > 0 {
				cfg.HTTPClient = &http.Client{Timeout: timeout}
			} else {
				cfg.HTTPClient = srv.Client()
			}
		}
		return cfg, nil
	}
}

func TestCreateOrderPayment_AuthorizationAndValidation(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token with 401", func(t *testing.T) {
		app := fiber.New()
		app.Post("/api/orders/:id/pay", middleware.Protected, CreateOrderPayment)

		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/1/pay", nil))
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("status = %d, expected 401", resp.StatusCode)
		}
	})

	t.Run("non-customer roles are rejected with 403", func(t *testing.T) {
		for _, role := range []string{"admin", "superadmin", "organizer"} {
			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				c.Locals("userID", 1)
				c.Locals("userRole", role)
				return c.Next()
			})
			app.Post("/api/orders/:id/pay", CreateOrderPayment)

			resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/1/pay", nil))
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("role %s status = %d, expected 403", role, resp.StatusCode)
			}
		}
	})

	t.Run("invalid order ID returns 400 and valid ID reaches DB guard 500", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Post("/api/orders/:id/pay", CreateOrderPayment)

		for _, tc := range []struct {
			path         string
			expectedCode int
		}{
			{"/api/orders/abc/pay", fiber.StatusBadRequest},
			{"/api/orders/0/pay", fiber.StatusBadRequest},
			{"/api/orders/-5/pay", fiber.StatusBadRequest},
			{"/api/orders/1/pay", fiber.StatusInternalServerError},
		} {
			resp, _ := app.Test(httptest.NewRequest(http.MethodPost, tc.path, nil))
			if resp.StatusCode != tc.expectedCode {
				t.Errorf("POST %s = %d, expected %d", tc.path, resp.StatusCode, tc.expectedCode)
			}
		}
	})
}

func TestCreateOrderPayment_WithStubDB(t *testing.T) {
	savedDB := config.DB
	origNow := paymentNowFunc
	defer func() {
		config.DB = savedDB
		paymentNowFunc = origNow
	}()

	nowUTC := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	uid10 := int64(10)
	uid20 := int64(20)

	newCustomerApp := func(userID int) *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Post("/api/orders/:id/pay", CreateOrderPayment)
		return app
	}

	t.Run("customer successfully creates Snap transaction with remaining expiry and stores pending payment", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		state := newStubPayDBState()
		// Order memiliki sisa waktu 10 menit 40 detik -> durasi Snap harus dibulatkan ke bawah menjadi 10 menit.
		exp := nowUTC.Add(10*time.Minute + 40*time.Second)
		state.orders[1] = stubPayOrderRow{
			id: 1, kodeOrder: "FTX-20261215-ABCD1234", userID: &uid10,
			namaPemesan: "Budi Santoso", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 300000, adminFee: 15000, totalHarga: 315000,
			status: "pending", salesChannel: "online", expiredAt: &exp, createdAt: nowUTC.Add(-4*time.Minute - 20*time.Second),
		}
		state.orderItems = []stubPayOrderItemRow{
			{id: 11, orderID: 1, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 2, subtotal: 300000},
		}
		setupStubPayDB(t, state)

		var snapCalls atomic.Int32
		var capturedReq config.SnapTransactionRequest
		var gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			snapCalls.Add(1)
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&capturedReq)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"snap-tok-001","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-tok-001"}`))
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		app := newCustomerApp(10)
		// Kirim body gross_amount palsu untuk memastikan backend tetap menggunakan orders.total_harga DB.
		req := httptest.NewRequest(http.MethodPost, "/api/orders/1/pay", strings.NewReader(`{"gross_amount":1}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		b, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(b))
		}
		if snapCalls.Load() != 1 {
			t.Fatalf("expected 1 Snap call, got %d", snapCalls.Load())
		}
		if !strings.HasPrefix(gotAuth, "Basic ") {
			t.Errorf("expected Basic auth to Midtrans, got %q", gotAuth)
		}
		if capturedReq.TransactionDetails.GrossAmount != 315000 {
			t.Errorf("Snap gross_amount = %d, expected 315000 from DB", capturedReq.TransactionDetails.GrossAmount)
		}
		if !strings.HasPrefix(capturedReq.TransactionDetails.OrderID, "FTX-20261215-ABCD1234-") {
			t.Errorf("unexpected midtrans_order_id: %q", capturedReq.TransactionDetails.OrderID)
		}
		if capturedReq.Expiry == nil || capturedReq.Expiry.Unit != "minute" || capturedReq.Expiry.Duration != 10 {
			t.Errorf("expected Snap expiry unit=minute duration=10 (floored from 10m40s), got %+v", capturedReq.Expiry)
		} else {
			parsedStart, err := time.Parse("2006-01-02 15:04:05 -0700", capturedReq.Expiry.StartTime)
			if err != nil {
				t.Errorf("invalid Snap expiry start_time %q: %v", capturedReq.Expiry.StartTime, err)
			} else {
				snapEnd := parsedStart.Add(time.Duration(capturedReq.Expiry.Duration) * time.Minute)
				if parsedStart.UTC().Before(nowUTC) {
					t.Errorf("Snap expiry start_time %v must not be before now %v", parsedStart, nowUTC)
				}
				if snapEnd.UTC().After(exp) {
					t.Errorf("Snap end %v must NOT exceed order expired_at %v", snapEnd, exp)
				}
			}
		}
		var itemSum int64
		for _, it := range capturedReq.ItemDetails {
			itemSum += it.Price * int64(it.Quantity)
		}
		if itemSum != 315000 {
			t.Errorf("Snap item_details sum = %d, expected 315000", itemSum)
		}

		// Cek response aman dan tidak membocorkan secret Midtrans
		bodyStr := string(b)
		for _, secret := range []string{"SB-Mid-server-SECRET_UNIT_TEST", "SB-Mid-client-SECRET_UNIT_TEST", "SB-Mid-sig-SECRET_UNIT_TEST"} {
			if strings.Contains(bodyStr, secret) {
				t.Fatalf("response leaked secret %s: %s", secret, bodyStr)
			}
		}

		var res payOrderResponse
		if err := json.Unmarshal(b, &res); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if res.Data == nil || res.Data.OrderID != 1 || res.Data.PaymentID != 1 ||
			res.Data.PaymentStatus != "pending" || res.Data.SnapToken != "snap-tok-001" ||
			res.Data.RedirectURL != "https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-tok-001" {
			t.Errorf("unexpected response payload: %+v", res.Data)
		}

		// Pastikan status order tetap pending dan Payment tersimpan dengan metode midtrans.
		if state.orders[1].status != "pending" {
			t.Errorf("order status must remain pending, got %q", state.orders[1].status)
		}
		if len(state.payments) != 1 || state.payments[0].metodePembayaran != "midtrans" ||
			state.payments[0].status != "pending" || state.payments[0].jumlahBayar != 315000 ||
			state.payments[0].snapToken == nil || *state.payments[0].snapToken != "snap-tok-001" {
			t.Errorf("unexpected saved payment row: %+v", state.payments)
		}
	})

	t.Run("validation rejects other user order, offline order, expired order, paid order, and zero-total order without calling Snap", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		expFuture := nowUTC.Add(10 * time.Minute)
		expUnderOneMin := nowUTC.Add(45 * time.Second)
		expPast := nowUTC.Add(-1 * time.Minute)

		state := newStubPayDBState()
		state.orders[2] = stubPayOrderRow{id: 2, kodeOrder: "FTX-OTHER", userID: &uid20, totalHarga: 100000, status: "pending", salesChannel: "online", expiredAt: &expFuture}
		state.orders[3] = stubPayOrderRow{id: 3, kodeOrder: "FTX-OFFLINE", userID: &uid10, totalHarga: 100000, status: "pending", salesChannel: "offline", expiredAt: nil}
		state.orders[4] = stubPayOrderRow{id: 4, kodeOrder: "FTX-EXP-STATUS", userID: &uid10, totalHarga: 100000, status: "expired", salesChannel: "online", expiredAt: &expPast}
		state.orders[5] = stubPayOrderRow{id: 5, kodeOrder: "FTX-EXP-TIME", userID: &uid10, totalHarga: 100000, status: "pending", salesChannel: "online", expiredAt: &expPast}
		state.orders[6] = stubPayOrderRow{id: 6, kodeOrder: "FTX-PAID", userID: &uid10, totalHarga: 100000, status: "paid", salesChannel: "online", expiredAt: &expFuture}
		state.orders[7] = stubPayOrderRow{id: 7, kodeOrder: "FTX-ZERO", userID: &uid10, totalHarga: 0, status: "pending", salesChannel: "online", expiredAt: &expFuture}
		state.orders[8] = stubPayOrderRow{id: 8, kodeOrder: "FTX-SHORT", userID: &uid10, totalHarga: 100000, status: "pending", salesChannel: "online", expiredAt: &expUnderOneMin}
		setupStubPayDB(t, state)

		var snapCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			snapCalls.Add(1)
			w.WriteHeader(http.StatusCreated)
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		app := newCustomerApp(10)
		cases := []struct {
			name string
			path string
			code int
		}{
			{"other customer order -> 404", "/api/orders/2/pay", fiber.StatusNotFound},
			{"offline order -> 409", "/api/orders/3/pay", fiber.StatusConflict},
			{"expired status -> 409", "/api/orders/4/pay", fiber.StatusConflict},
			{"expired_at passed -> 409", "/api/orders/5/pay", fiber.StatusConflict},
			{"paid order -> 409", "/api/orders/6/pay", fiber.StatusConflict},
			{"zero total order -> 400", "/api/orders/7/pay", fiber.StatusBadRequest},
			{"remaining under 1 minute -> 409", "/api/orders/8/pay", fiber.StatusConflict},
		}
		for _, tc := range cases {
			resp, _ := app.Test(httptest.NewRequest(http.MethodPost, tc.path, nil))
			if resp.StatusCode != tc.code {
				b, _ := io.ReadAll(resp.Body)
				t.Errorf("[%s] status = %d, expected %d, body = %s", tc.name, resp.StatusCode, tc.code, string(b))
			}
		}
		if snapCalls.Load() != 0 {
			t.Fatalf("Snap API must NOT be called for rejected orders, got %d calls", snapCalls.Load())
		}
		if state.orders[8].expiredAt == nil || !state.orders[8].expiredAt.Equal(expUnderOneMin) {
			t.Errorf("order expired_at must not be extended on rejection, got %v", state.orders[8].expiredAt)
		}
	})

	t.Run("Snap API failure and incomplete response return 502 without saving payment or leaking secrets", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		expFuture := nowUTC.Add(10 * time.Minute)
		state := newStubPayDBState()
		state.orders[10] = stubPayOrderRow{
			id: 10, kodeOrder: "FTX-SNAPERR", userID: &uid10,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 100000, adminFee: 5000, totalHarga: 105000,
			status: "pending", salesChannel: "online", expiredAt: &expFuture,
		}
		state.orderItems = []stubPayOrderItemRow{{id: 101, orderID: 10, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
		setupStubPayDB(t, state)

		srvFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error_messages":["midtrans internal error SB-Mid-server-SECRET_UNIT_TEST"]}`))
		}))
		defer srvFail.Close()
		setupTestMidtransEnvAndHook(t, srvFail, 0)

		app := newCustomerApp(10)
		respFail, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/10/pay", nil))
		bFail, _ := io.ReadAll(respFail.Body)
		if respFail.StatusCode != fiber.StatusBadGateway {
			t.Fatalf("Snap HTTP 500 -> status %d, expected 502", respFail.StatusCode)
		}
		if strings.Contains(string(bFail), "SECRET_UNIT_TEST") {
			t.Fatalf("response leaked credential: %s", string(bFail))
		}

		srvIncomplete := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"only-token","redirect_url":""}`))
		}))
		defer srvIncomplete.Close()
		setupTestMidtransEnvAndHook(t, srvIncomplete, 0)

		respInc, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/10/pay", nil))
		if respInc.StatusCode != fiber.StatusBadGateway {
			t.Fatalf("incomplete Snap response -> status %d, expected 502", respInc.StatusCode)
		}
		if len(state.payments) != 0 {
			t.Errorf("no payment row should be saved when Snap fails/incomplete, got %d", len(state.payments))
		}
	})

	t.Run("reuses active pending Midtrans payment without calling Snap API again", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		expFuture := nowUTC.Add(8 * time.Minute)
		existingMidID := "FTX-20261215-REUSE-11112222"
		existingTok := "snap-reuse-token"
		existingURL := "https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-reuse-token"

		state := newStubPayDBState()
		state.orders[11] = stubPayOrderRow{
			id: 11, kodeOrder: "FTX-20261215-REUSE", userID: &uid10,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 200000, adminFee: 10000, totalHarga: 210000,
			status: "pending", salesChannel: "online", expiredAt: &expFuture,
		}
		state.orderItems = []stubPayOrderItemRow{{id: 102, orderID: 11, eventTicketID: 4, namaTiket: "VIP", harga: 200000, quantity: 1, subtotal: 200000}}
		state.payments = []stubPayPaymentRow{
			{
				id: 55, orderID: 11, metodePembayaran: "midtrans", jumlahBayar: 210000, status: "pending",
				midtransOrderID: &existingMidID, snapToken: &existingTok, snapRedirectURL: &existingURL,
			},
		}
		state.nextPaymentID = 56
		setupStubPayDB(t, state)

		var snapCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			snapCalls.Add(1)
			w.WriteHeader(http.StatusCreated)
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		app := newCustomerApp(10)
		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/11/pay", nil))
		b, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200 for reuse, body = %s", resp.StatusCode, string(b))
		}
		if snapCalls.Load() != 0 {
			t.Errorf("Snap API must not be called when reusable pending payment exists, got %d", snapCalls.Load())
		}
		if len(state.payments) != 1 {
			t.Errorf("must not insert duplicate payment row, got %d", len(state.payments))
		}
		var res payOrderResponse
		_ = json.Unmarshal(b, &res)
		if res.Data == nil || res.Data.PaymentID != 55 || res.Data.MidtransOrderID != existingMidID || res.Data.SnapToken != existingTok {
			t.Errorf("unexpected reused response: %+v", res.Data)
		}
	})

	t.Run("creates new attempt with distinct midtrans_order_id when previous payment is rejected or unusable", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		expFuture := nowUTC.Add(7 * time.Minute)
		oldMidID := "FTX-20261215-RETRY-OLD12345"
		oldTok := "snap-old-token"
		oldURL := "https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-old-token"
		denyStatus := "deny"

		state := newStubPayDBState()
		state.orders[12] = stubPayOrderRow{
			id: 12, kodeOrder: "FTX-20261215-RETRY", userID: &uid10,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 100000, adminFee: 5000, totalHarga: 105000,
			status: "pending", salesChannel: "online", expiredAt: &expFuture,
		}
		state.orderItems = []stubPayOrderItemRow{{id: 103, orderID: 12, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
		state.payments = []stubPayPaymentRow{
			{
				id: 60, orderID: 12, metodePembayaran: "midtrans", jumlahBayar: 105000, status: "rejected",
				midtransOrderID: &oldMidID, transactionStatus: &denyStatus,
				snapToken: &oldTok, snapRedirectURL: &oldURL,
			},
		}
		state.nextPaymentID = 61
		setupStubPayDB(t, state)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"snap-new-token","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-new-token"}`))
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		app := newCustomerApp(10)
		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/12/pay", nil))
		b, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(b))
		}
		var res payOrderResponse
		_ = json.Unmarshal(b, &res)
		if res.Data == nil || res.Data.PaymentID != 61 || res.Data.SnapToken != "snap-new-token" {
			t.Fatalf("unexpected retry response: %+v", res.Data)
		}
		if res.Data.MidtransOrderID == "" || res.Data.MidtransOrderID == oldMidID {
			t.Errorf("new attempt must generate distinct midtrans_order_id, got %q vs old %q", res.Data.MidtransOrderID, oldMidID)
		}
		if len(state.payments) != 2 {
			t.Errorf("expected 2 payment rows (old rejected + new pending), got %d", len(state.payments))
		}
	})

	t.Run("concurrent requests on same order do not create duplicate Snap transactions or payment rows", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		expFuture := nowUTC.Add(10 * time.Minute)
		state := newStubPayDBState()
		state.orders[13] = stubPayOrderRow{
			id: 13, kodeOrder: "FTX-20261215-RACE", userID: &uid10,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 100000, adminFee: 5000, totalHarga: 105000,
			status: "pending", salesChannel: "online", expiredAt: &expFuture,
		}
		state.orderItems = []stubPayOrderItemRow{{id: 104, orderID: 13, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
		setupStubPayDB(t, state)

		var snapCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			snapCalls.Add(1)
			time.Sleep(40 * time.Millisecond)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"snap-race-token","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-race-token"}`))
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		app := newCustomerApp(10)
		var wg sync.WaitGroup
		codes := make([]int, 2)
		tokens := make([]string, 2)
		paymentIDs := make([]int64, 2)

		for i := 0; i < 2; i++ {
			idx := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/13/pay", nil), -1)
				codes[idx] = resp.StatusCode
				b, _ := io.ReadAll(resp.Body)
				var res payOrderResponse
				_ = json.Unmarshal(b, &res)
				if res.Data != nil {
					tokens[idx] = res.Data.SnapToken
					paymentIDs[idx] = res.Data.PaymentID
				}
			}()
		}
		wg.Wait()

		if snapCalls.Load() != 1 {
			t.Fatalf("expected exactly 1 Snap API call across concurrent requests, got %d", snapCalls.Load())
		}
		if len(state.payments) != 1 {
			t.Fatalf("expected exactly 1 saved Payment row, got %d", len(state.payments))
		}
		if tokens[0] != "snap-race-token" || tokens[1] != "snap-race-token" || paymentIDs[0] != paymentIDs[1] {
			t.Errorf("concurrent callers got inconsistent data: codes=%v tokens=%v ids=%v", codes, tokens, paymentIDs)
		}
		// Salah satu harus 201 Created dan yang menunggu mendapat 200 OK (reuse).
		if !((codes[0] == fiber.StatusCreated && codes[1] == fiber.StatusOK) || (codes[1] == fiber.StatusCreated && codes[0] == fiber.StatusOK)) {
			t.Errorf("expected one 201 and one 200 from concurrent requests, got %v", codes)
		}
	})

	t.Run("order that expires while Snap HTTP request is in flight is NOT saved as active payment", func(t *testing.T) {
		currentNow := nowUTC
		paymentNowFunc = func() time.Time { return currentNow }
		expSoon := nowUTC.Add(70 * time.Second)

		state := newStubPayDBState()
		state.orders[14] = stubPayOrderRow{
			id: 14, kodeOrder: "FTX-20261215-MIDEXP", userID: &uid10,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 100000, adminFee: 5000, totalHarga: 105000,
			status: "pending", salesChannel: "online", expiredAt: &expSoon,
		}
		state.orderItems = []stubPayOrderItemRow{{id: 105, orderID: 14, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
		setupStubPayDB(t, state)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// Simulasikan expiry worker selesai mengubah order menjadi expired selama HTTP call berlangsung.
			state.mu.Lock()
			ord := state.orders[14]
			ord.status = "expired"
			state.orders[14] = ord
			state.mu.Unlock()

			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"snap-late-token","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-late-token"}`))
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		app := newCustomerApp(10)
		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/14/pay", nil))
		b, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != fiber.StatusConflict {
			t.Fatalf("status = %d, expected 409 Conflict when order expired mid-HTTP, body = %s", resp.StatusCode, string(b))
		}
		if len(state.payments) != 0 {
			t.Errorf("no payment row should become active when order expired mid-flight, got %+v", state.payments)
		}
		if state.checkOrderLocks == 0 || state.rollbackCount == 0 {
			t.Errorf("expected post-HTTP FOR UPDATE re-check and rollback, locks=%d rollbacks=%d", state.checkOrderLocks, state.rollbackCount)
		}
	})

	t.Run("order whose clock passes expired_at during Snap HTTP call is rejected before saving payment", func(t *testing.T) {
		var clockMu sync.Mutex
		currentNow := nowUTC
		paymentNowFunc = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return currentNow
		}
		expSoon := nowUTC.Add(70 * time.Second)

		state := newStubPayDBState()
		state.orders[15] = stubPayOrderRow{
			id: 15, kodeOrder: "FTX-20261215-CLKEXP", userID: &uid10,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 100000, adminFee: 5000, totalHarga: 105000,
			status: "pending", salesChannel: "online", expiredAt: &expSoon,
		}
		state.orderItems = []stubPayOrderItemRow{{id: 106, orderID: 15, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
		setupStubPayDB(t, state)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			clockMu.Lock()
			currentNow = expSoon.Add(2 * time.Second)
			clockMu.Unlock()

			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"snap-clk-token","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-clk-token"}`))
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		app := newCustomerApp(10)
		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/15/pay", nil))
		if resp.StatusCode != fiber.StatusConflict {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, expected 409 Conflict when clock passes expired_at mid-HTTP, body = %s", resp.StatusCode, string(b))
		}
		if len(state.payments) != 0 {
			t.Errorf("expected 0 saved payments when clock expired mid-HTTP, got %d", len(state.payments))
		}
	})

	t.Run("missing Midtrans config and DB insert error return 500 safely", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		expFuture := nowUTC.Add(10 * time.Minute)
		state := newStubPayDBState()
		state.orders[16] = stubPayOrderRow{
			id: 16, kodeOrder: "FTX-20261215-CFGERR", userID: &uid10,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 100000, adminFee: 5000, totalHarga: 105000,
			status: "pending", salesChannel: "online", expiredAt: &expFuture,
		}
		state.orderItems = []stubPayOrderItemRow{{id: 107, orderID: 16, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
		setupStubPayDB(t, state)

		t.Setenv("MIDTRANS_ENVIRONMENT", "")
		t.Setenv("MIDTRANS_SERVER_KEY", "secret-key-should-not-leak")
		origLoad := loadMidtransConfigFunc
		loadMidtransConfigFunc = config.LoadMidtransConfig
		t.Cleanup(func() { loadMidtransConfigFunc = origLoad })

		app := newCustomerApp(10)
		respCfg, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/16/pay", nil))
		bCfg, _ := io.ReadAll(respCfg.Body)
		if respCfg.StatusCode != fiber.StatusInternalServerError {
			t.Fatalf("missing Midtrans config -> status %d, expected 500", respCfg.StatusCode)
		}
		if strings.Contains(string(bCfg), "secret-key-should-not-leak") {
			t.Fatalf("response leaked credential: %s", string(bCfg))
		}

		// Uji gagal insert payment ke database
		state.insertPayErr = errors.New("db insert payment failed")
		srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"snap-db-err","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-db-err"}`))
		}))
		defer srvOK.Close()
		setupTestMidtransEnvAndHook(t, srvOK, 0)

		respDB, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/16/pay", nil))
		if respDB.StatusCode != fiber.StatusInternalServerError {
			t.Fatalf("DB insert error -> status %d, expected 500", respDB.StatusCode)
		}
		if len(state.payments) != 0 || state.rollbackCount == 0 {
			t.Errorf("expected rollback on payment insert failure, payments=%d rollbacks=%d", len(state.payments), state.rollbackCount)
		}
	})

	t.Run("cancelled and draft events reject Snap token creation without calling Midtrans", func(t *testing.T) {
		paymentNowFunc = func() time.Time { return nowUTC }
		expFuture := nowUTC.Add(10 * time.Minute)

		for _, tc := range []struct {
			name         string
			eventStatus  string
			withReusable bool
		}{
			{name: "cancelled event rejected", eventStatus: "cancelled"},
			{name: "cancelled event blocks stale reusable payment", eventStatus: "cancelled", withReusable: true},
			{name: "draft event rejected", eventStatus: "draft"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state := newStubPayDBState()
				state.eventStatus = tc.eventStatus
				state.orders[17] = stubPayOrderRow{
					id: 17, kodeOrder: "FTX-20261215-EVSTAT", userID: &uid10,
					namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
					subtotal: 100000, adminFee: 5000, totalHarga: 105000,
					status: "pending", salesChannel: "online", expiredAt: &expFuture,
				}
				state.orderItems = []stubPayOrderItemRow{{id: 108, orderID: 17, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
				if tc.withReusable {
					midID := "FTX-20261215-STALE-1"
					tok := "snap-stale-token"
					url := "https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-stale-token"
					state.payments = []stubPayPaymentRow{
						{
							id: 70, orderID: 17, metodePembayaran: "midtrans", jumlahBayar: 105000, status: "pending",
							midtransOrderID: &midID, snapToken: &tok, snapRedirectURL: &url,
						},
					}
				}
				setupStubPayDB(t, state)

				var snapCalls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					snapCalls.Add(1)
					w.WriteHeader(http.StatusCreated)
				}))
				defer srv.Close()
				setupTestMidtransEnvAndHook(t, srv, 0)

				app := newCustomerApp(10)
				resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/17/pay", nil))
				b, _ := io.ReadAll(resp.Body)

				if resp.StatusCode != fiber.StatusConflict {
					t.Fatalf("status = %d, expected 409 Conflict, body = %s", resp.StatusCode, string(b))
				}
				if snapCalls.Load() != 0 {
					t.Errorf("Snap API must NOT be called when event is %s, got %d calls", tc.eventStatus, snapCalls.Load())
				}
				if !tc.withReusable && len(state.payments) != 0 {
					t.Errorf("expected 0 saved payments for %s event, got %d", tc.eventStatus, len(state.payments))
				}
			})
		}

		t.Run("event cancelled while Snap HTTP request is in flight rolls back and rejects saving payment", func(t *testing.T) {
			state := newStubPayDBState()
			state.eventStatus = "upcoming"
			state.orders[18] = stubPayOrderRow{
				id: 18, kodeOrder: "FTX-20261215-MIDCANCEL", userID: &uid10,
				namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
				subtotal: 100000, adminFee: 5000, totalHarga: 105000,
				status: "pending", salesChannel: "online", expiredAt: &expFuture,
			}
			state.orderItems = []stubPayOrderItemRow{{id: 109, orderID: 18, eventTicketID: 4, namaTiket: "VIP", harga: 100000, quantity: 1, subtotal: 100000}}
			setupStubPayDB(t, state)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				state.mu.Lock()
				state.eventStatus = "cancelled"
				state.mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"token":"snap-race-cancel","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-race-cancel"}`))
			}))
			defer srv.Close()
			setupTestMidtransEnvAndHook(t, srv, 0)

			app := newCustomerApp(10)
			resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/orders/18/pay", nil))
			if resp.StatusCode != fiber.StatusConflict {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, expected 409 Conflict when event cancelled mid-HTTP, body = %s", resp.StatusCode, string(b))
			}
			if len(state.payments) != 0 || state.rollbackCount == 0 {
				t.Errorf("expected rollback and 0 saved payments, payments=%d rollbacks=%d", len(state.payments), state.rollbackCount)
			}
		})
	})
}

func TestSyncOrderPayment_ValidationAndMidtransStatus(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	uid10 := int64(10)
	uid20 := int64(20)
	nowUTC := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	expFuture := nowUTC.Add(12 * time.Minute)
	midID := "FTX-20261216-SYNC1-1"
	trxStatusPending := "pending"
	trxStatusSettle := "settlement"

	newCustomerSyncApp := func(userID int, role string) *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", role)
			return c.Next()
		})
		app.Post("/api/orders/:id/sync-payment", SyncOrderPayment)
		return app
	}

	t.Run("non-customer role rejected 403 and unowned order returns 404", func(t *testing.T) {
		state := newStubPayDBState()
		state.orders[1] = stubPayOrderRow{id: 1, kodeOrder: "FTX-1", userID: &uid20, status: "pending", salesChannel: "online", totalHarga: 105000, expiredAt: &expFuture}
		setupStubPayDB(t, state)

		respOrg, _ := newCustomerSyncApp(10, "organizer").Test(httptest.NewRequest(http.MethodPost, "/api/orders/1/sync-payment", nil))
		if respOrg.StatusCode != fiber.StatusForbidden {
			t.Errorf("organizer sync status = %d, expected 403", respOrg.StatusCode)
		}

		respOther, _ := newCustomerSyncApp(10, "customer").Test(httptest.NewRequest(http.MethodPost, "/api/orders/1/sync-payment", nil))
		if respOther.StatusCode != fiber.StatusNotFound {
			t.Errorf("other user sync status = %d, expected 404", respOther.StatusCode)
		}
	})

	t.Run("already paid order short-circuits without calling Midtrans", func(t *testing.T) {
		state := newStubPayDBState()
		state.orders[2] = stubPayOrderRow{id: 2, kodeOrder: "FTX-2", userID: &uid10, status: "paid", salesChannel: "online", totalHarga: 105000}
		state.orderItems = []stubPayOrderItemRow{{id: 11, orderID: 2, eventTicketID: 4, quantity: 2}}
		state.payments = []stubPayPaymentRow{
			{id: 21, orderID: 2, metodePembayaran: "midtrans", jumlahBayar: 105000, status: "verified", midtransOrderID: &midID, transactionStatus: &trxStatusSettle},
		}
		state.tickets = []stubPayTicketRow{
			{id: 101, orderItemID: 11, kodeTiket: "TIX-1", status: "valid"},
			{id: 102, orderItemID: 11, kodeTiket: "TIX-2", status: "valid"},
		}
		setupStubPayDB(t, state)

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		resp, _ := newCustomerSyncApp(10, "customer").Test(httptest.NewRequest(http.MethodPost, "/api/orders/2/sync-payment", nil))
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}
		if calls.Load() != 0 {
			t.Errorf("Midtrans API should not be called for already-paid order, calls=%d", calls.Load())
		}
		var parsed midtransWebhookResponse
		_ = json.Unmarshal(b, &parsed)
		if parsed.Data == nil || parsed.Data.OrderStatus != "paid" || parsed.Data.TotalTiket != 2 {
			t.Errorf("unexpected paid short-circuit response: %+v", parsed.Data)
		}
	})

	t.Run("Midtrans 404 or pending keeps order pending cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			respBody string
		}{
			{name: "Midtrans 404 status_code", respBody: `{"status_code":"404","status_message":"Transaction doesn't exist."}`},
			{name: "Midtrans pending", respBody: fmt.Sprintf(`{"status_code":"201","order_id":%q,"transaction_status":"pending","gross_amount":"105000.00","payment_type":"qris","transaction_id":"trx-pend"}`, midID)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state := newStubPayDBState()
				state.orders[3] = stubPayOrderRow{id: 3, kodeOrder: "FTX-3", userID: &uid10, status: "pending", salesChannel: "online", totalHarga: 105000, expiredAt: &expFuture}
				state.orderItems = []stubPayOrderItemRow{{id: 12, orderID: 3, eventTicketID: 4, quantity: 2}}
				state.payments = []stubPayPaymentRow{
					{id: 31, orderID: 3, metodePembayaran: "midtrans", jumlahBayar: 105000, status: "pending", midtransOrderID: &midID, transactionStatus: &trxStatusPending},
				}
				setupStubPayDB(t, state)

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tc.respBody))
				}))
				defer srv.Close()
				setupTestMidtransEnvAndHook(t, srv, 0)

				resp, _ := newCustomerSyncApp(10, "customer").Test(httptest.NewRequest(http.MethodPost, "/api/orders/3/sync-payment", nil))
				b, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != fiber.StatusOK {
					t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
				}
				var parsed midtransWebhookResponse
				_ = json.Unmarshal(b, &parsed)
				if parsed.Data == nil || parsed.Data.OrderStatus != "pending" || parsed.Data.TotalTiket != 0 {
					t.Errorf("expected pending response with 0 tickets, got %+v", parsed.Data)
				}
				if len(state.tickets) != 0 {
					t.Errorf("expected 0 tickets created, got %d", len(state.tickets))
				}
			})
		}
	})

	t.Run("Midtrans settlement marks order paid, payment verified, and issues tickets", func(t *testing.T) {
		state := newStubPayDBState()
		state.orders[4] = stubPayOrderRow{id: 4, kodeOrder: "FTX-4", userID: &uid10, status: "pending", salesChannel: "online", totalHarga: 210000, expiredAt: &expFuture}
		state.orderItems = []stubPayOrderItemRow{{id: 13, orderID: 4, eventTicketID: 4, quantity: 2}}
		state.payments = []stubPayPaymentRow{
			{id: 41, orderID: 4, metodePembayaran: "midtrans", jumlahBayar: 210000, status: "pending", midtransOrderID: &midID, transactionStatus: &trxStatusPending},
		}
		setupStubPayDB(t, state)

		var seenPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, `{
				"status_code": "200",
				"order_id": %q,
				"transaction_id": "trx-settle-001",
				"payment_type": "qris",
				"transaction_status": "settlement",
				"fraud_status": "accept",
				"gross_amount": "210000.00",
				"settlement_time": "2026-12-16 12:05:00"
			}`, midID)
		}))
		defer srv.Close()
		setupTestMidtransEnvAndHook(t, srv, 0)

		resp, _ := newCustomerSyncApp(10, "customer").Test(httptest.NewRequest(http.MethodPost, "/api/orders/4/sync-payment", nil))
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}
		if seenPath != "/v2/"+midID+"/status" {
			t.Errorf("unexpected Midtrans Core API path = %q", seenPath)
		}
		var parsed midtransWebhookResponse
		_ = json.Unmarshal(b, &parsed)
		if parsed.Data == nil || parsed.Data.OrderStatus != "paid" || parsed.Data.PaymentStatus != "verified" || parsed.Data.TotalTiket != 2 {
			t.Errorf("unexpected settlement response: %+v", parsed.Data)
		}
		if state.orders[4].status != "paid" || len(state.payments) == 0 || state.payments[0].status != "verified" || len(state.tickets) != 2 {
			t.Errorf("state not updated properly: order=%q pay=%+v tickets=%d", state.orders[4].status, state.payments[0], len(state.tickets))
		}
	})
}
