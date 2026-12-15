package services

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type stubExpiryOrderRow struct {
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

type stubExpiryOrderItemRow struct {
	id            int64
	orderID       int64
	eventTicketID int64
	namaTiket     string
	harga         int64
	quantity      int
	subtotal      int64
	createdAt     time.Time
}

type stubExpiryEventTicketRow struct {
	id          int64
	eventID     int
	kategoriID  int
	venueAreaID int64
	harga       int64
	kuota       int
	terjual     int
	createdAt   time.Time
	updatedAt   time.Time
}

type stubExpiryPaymentRow struct {
	id                int64
	orderID           int64
	metodePembayaran  string
	jumlahBayar       int64
	status            string
	transactionStatus string
	updatedAt         time.Time
}

type stubExpiryDBState struct {
	mu                       sync.Mutex
	txMu                     sync.Mutex
	orders                   map[int64]stubExpiryOrderRow
	orderItems               []stubExpiryOrderItemRow
	eventTickets             map[int64]stubExpiryEventTicketRow
	payments                 map[int64]stubExpiryPaymentRow
	commitCount              int
	rollbackCount            int
	orderUpdates             int
	paymentUpdates           int
	ticketUpdates            int
	lockedOrderIDs           []int64
	lockedEventTicketIDs     []int64
	failOrderUpdateID        int64
	failPaymentUpdateOrderID int64
	failTicketUpdateID       int64
	forceOrderUpdateErr      error
	forcePaymentUpdateErr    error
	forceTicketUpdateErr     error
	forceTicketRowsZeroID    int64
}

func newStubExpiryDBState() *stubExpiryDBState {
	return &stubExpiryDBState{
		orders:       make(map[int64]stubExpiryOrderRow),
		eventTickets: make(map[int64]stubExpiryEventTicketRow),
		payments:     make(map[int64]stubExpiryPaymentRow),
	}
}

var stubExpiryDriverCounter atomic.Int64

type stubExpiryDriver struct {
	state *stubExpiryDBState
}

func (d *stubExpiryDriver) Open(_ string) (driver.Conn, error) {
	return &stubExpiryConn{state: d.state}, nil
}

type stubExpiryConn struct {
	state *stubExpiryDBState
	tx    *stubExpiryTx
}

type stubExpiryTx struct {
	conn          *stubExpiryConn
	stageOrders   map[int64]stubExpiryOrderRow
	stageTickets  map[int64]stubExpiryEventTicketRow
	stagePayments map[int64]stubExpiryPaymentRow
}

func cloneOrders(src map[int64]stubExpiryOrderRow) map[int64]stubExpiryOrderRow {
	dst := make(map[int64]stubExpiryOrderRow, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func cloneTickets(src map[int64]stubExpiryEventTicketRow) map[int64]stubExpiryEventTicketRow {
	dst := make(map[int64]stubExpiryEventTicketRow, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func clonePayments(src map[int64]stubExpiryPaymentRow) map[int64]stubExpiryPaymentRow {
	dst := make(map[int64]stubExpiryPaymentRow, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (c *stubExpiryConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *stubExpiryConn) Close() error { return nil }

func (c *stubExpiryConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *stubExpiryConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	// Serialisasi transaksi meniru row lock sehingga Commit/Rollback konsisten antar goroutine.
	c.state.txMu.Lock()
	c.state.mu.Lock()
	tx := &stubExpiryTx{
		conn:          c,
		stageOrders:   cloneOrders(c.state.orders),
		stageTickets:  cloneTickets(c.state.eventTickets),
		stagePayments: clonePayments(c.state.payments),
	}
	c.state.mu.Unlock()
	c.tx = tx
	return tx, nil
}

func (t *stubExpiryTx) Commit() error {
	t.conn.state.mu.Lock()
	t.conn.state.orders = t.stageOrders
	t.conn.state.eventTickets = t.stageTickets
	t.conn.state.payments = t.stagePayments
	t.conn.state.commitCount++
	t.conn.state.mu.Unlock()
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (t *stubExpiryTx) Rollback() error {
	t.conn.state.mu.Lock()
	t.conn.state.rollbackCount++
	t.conn.state.mu.Unlock()
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (c *stubExpiryConn) activeOrdersLocked() map[int64]stubExpiryOrderRow {
	if c.tx != nil {
		return c.tx.stageOrders
	}
	return c.state.orders
}

func (c *stubExpiryConn) activeTicketsLocked() map[int64]stubExpiryEventTicketRow {
	if c.tx != nil {
		return c.tx.stageTickets
	}
	return c.state.eventTickets
}

func (c *stubExpiryConn) activePaymentsLocked() map[int64]stubExpiryPaymentRow {
	if c.tx != nil {
		return c.tx.stagePayments
	}
	return c.state.payments
}

func (c *stubExpiryConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `update "orders"`) {
		if len(args) < 6 {
			return nil, fmt.Errorf("unexpected update orders args count: %d", len(args))
		}
		newStatus, _ := args[0].Value.(string)
		updatedAt, _ := args[1].Value.(time.Time)
		orderID, _ := args[2].Value.(int64)
		salesChannel, _ := args[3].Value.(string)
		expectedStatus, _ := args[4].Value.(string)
		nowCutoff, _ := args[5].Value.(time.Time)

		if c.state.forceOrderUpdateErr != nil && (c.state.failOrderUpdateID == 0 || c.state.failOrderUpdateID == orderID) {
			return nil, c.state.forceOrderUpdateErr
		}

		ordersMap := c.activeOrdersLocked()
		ord, ok := ordersMap[orderID]
		if !ok ||
			strings.ToLower(ord.salesChannel) != strings.ToLower(salesChannel) ||
			strings.ToLower(ord.status) != strings.ToLower(expectedStatus) ||
			ord.expiredAt == nil ||
			ord.expiredAt.UTC().After(nowCutoff.UTC()) {
			return driver.RowsAffected(0), nil
		}

		ord.status = newStatus
		ord.updatedAt = updatedAt
		ordersMap[orderID] = ord
		c.state.orderUpdates++
		return driver.RowsAffected(1), nil
	}

	if strings.Contains(qLower, `update "payments"`) {
		if len(args) < 5 {
			return nil, fmt.Errorf("unexpected update payments args count: %d", len(args))
		}
		newStatus, _ := args[0].Value.(string)
		newTrxStatus, _ := args[1].Value.(string)
		updatedAt, _ := args[2].Value.(time.Time)
		targetOrderID, _ := args[3].Value.(int64)
		expectedStatus, _ := args[4].Value.(string)

		if c.state.forcePaymentUpdateErr != nil && (c.state.failPaymentUpdateOrderID == 0 || c.state.failPaymentUpdateOrderID == targetOrderID) {
			return nil, c.state.forcePaymentUpdateErr
		}

		paymentsMap := c.activePaymentsLocked()
		var affected int64
		for id, p := range paymentsMap {
			if p.orderID == targetOrderID && strings.ToLower(p.status) == strings.ToLower(expectedStatus) {
				p.status = newStatus
				p.transactionStatus = newTrxStatus
				p.updatedAt = updatedAt
				paymentsMap[id] = p
				affected++
			}
		}
		c.state.paymentUpdates += int(affected)
		return driver.RowsAffected(affected), nil
	}

	if strings.Contains(qLower, `update "event_tickets"`) {
		if len(args) < 4 {
			return nil, fmt.Errorf("unexpected update event_tickets args count: %d", len(args))
		}
		decQty, _ := args[0].Value.(int64)
		updatedAt, _ := args[1].Value.(time.Time)
		ticketID, _ := args[2].Value.(int64)
		minTerjual, _ := args[3].Value.(int64)

		if c.state.forceTicketUpdateErr != nil && (c.state.failTicketUpdateID == 0 || c.state.failTicketUpdateID == ticketID) {
			return nil, c.state.forceTicketUpdateErr
		}
		if c.state.forceTicketRowsZeroID == ticketID {
			return driver.RowsAffected(0), nil
		}

		ticketsMap := c.activeTicketsLocked()
		et, ok := ticketsMap[ticketID]
		if !ok || et.terjual < int(minTerjual) || et.terjual < int(decQty) {
			return driver.RowsAffected(0), nil
		}

		et.terjual -= int(decQty)
		et.updatedAt = updatedAt
		ticketsMap[ticketID] = et
		c.state.ticketUpdates++
		return driver.RowsAffected(1), nil
	}

	return driver.RowsAffected(1), nil
}

func (c *stubExpiryConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)

	if strings.Contains(qLower, "version()") {
		return &stubExpiryRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `from "orders"`) {
		if strings.Contains(qLower, `select "id" from "orders"`) {
			if len(args) < 4 {
				return nil, fmt.Errorf("unexpected pluck orders args count: %d", len(args))
			}
			lastSeenID, _ := args[0].Value.(int64)
			salesChannel, _ := args[1].Value.(string)
			statusFilter, _ := args[2].Value.(string)
			nowCutoff, _ := args[3].Value.(time.Time)

			ordersMap := c.activeOrdersLocked()
			var matched []int64
			for id, ord := range ordersMap {
				if id > lastSeenID &&
					strings.ToLower(ord.salesChannel) == strings.ToLower(salesChannel) &&
					strings.ToLower(ord.status) == strings.ToLower(statusFilter) &&
					ord.expiredAt != nil &&
					!ord.expiredAt.UTC().After(nowCutoff.UTC()) {
					matched = append(matched, id)
				}
			}
			// Urutkan ASC agar deterministik dan cocok dengan ORDER BY id ASC.
			for i := 0; i < len(matched); i++ {
				for j := i + 1; j < len(matched); j++ {
					if matched[j] < matched[i] {
						matched[i], matched[j] = matched[j], matched[i]
					}
				}
			}

			rows := make([][]driver.Value, 0, len(matched))
			for _, id := range matched {
				rows = append(rows, []driver.Value{id})
			}
			return &stubExpiryRows{cols: []string{"id"}, rows: rows}, nil
		}

		if len(args) < 1 {
			return &stubExpiryRows{cols: []string{"id"}}, nil
		}
		targetID, _ := args[0].Value.(int64)
		if strings.Contains(qLower, "for update") {
			c.state.lockedOrderIDs = append(c.state.lockedOrderIDs, targetID)
		}

		ord, ok := c.activeOrdersLocked()[targetID]
		if !ok {
			return &stubExpiryRows{cols: []string{"id"}}, nil
		}
		return &stubExpiryRows{
			cols: []string{
				"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp",
				"subtotal", "admin_fee", "total_harga", "status", "sales_channel",
				"created_by", "expired_at", "paid_at", "created_at", "updated_at",
			},
			rows: [][]driver.Value{{
				ord.id, ord.kodeOrder, int64PtrVal(ord.userID), ord.namaPemesan, ord.emailPemesan, ord.noHP,
				ord.subtotal, ord.adminFee, ord.totalHarga, ord.status, ord.salesChannel,
				int64PtrVal(ord.createdBy), timePtrVal(ord.expiredAt), timePtrVal(ord.paidAt), ord.createdAt, ord.updatedAt,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "order_items"`) {
		var orderID int64
		if len(args) > 0 {
			orderID, _ = args[0].Value.(int64)
		}
		var rows [][]driver.Value
		for _, it := range c.state.orderItems {
			if it.orderID == orderID {
				rows = append(rows, []driver.Value{
					it.id, it.orderID, it.eventTicketID, it.namaTiket, it.harga, int64(it.quantity), it.subtotal, it.createdAt,
				})
			}
		}
		return &stubExpiryRows{
			cols: []string{"id", "order_id", "event_ticket_id", "nama_tiket", "harga", "quantity", "subtotal", "created_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "event_tickets"`) {
		var ticketID int64
		if len(args) > 0 {
			ticketID, _ = args[0].Value.(int64)
		}
		if strings.Contains(qLower, "for update") {
			c.state.lockedEventTicketIDs = append(c.state.lockedEventTicketIDs, ticketID)
		}

		et, ok := c.activeTicketsLocked()[ticketID]
		if !ok {
			return &stubExpiryRows{cols: []string{"id"}}, nil
		}
		return &stubExpiryRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: [][]driver.Value{{
				et.id, int64(et.eventID), int64(et.kategoriID), et.venueAreaID, et.harga, int64(et.kuota), int64(et.terjual), et.createdAt, et.updatedAt,
			}},
		}, nil
	}

	return &stubExpiryRows{cols: []string{"id"}}, nil
}

type stubExpiryRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubExpiryRows) Columns() []string { return r.cols }
func (r *stubExpiryRows) Close() error      { return nil }
func (r *stubExpiryRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func int64PtrVal(p *int64) driver.Value {
	if p == nil {
		return nil
	}
	return *p
}

func timePtrVal(p *time.Time) driver.Value {
	if p == nil {
		return nil
	}
	return *p
}

func setupStubExpiryGormDB(t *testing.T, state *stubExpiryDBState) *gorm.DB {
	t.Helper()
	driverName := fmt.Sprintf("stub_expiry_pg_%d", stubExpiryDriverCounter.Add(1))
	sql.Register(driverName, &stubExpiryDriver{state: state})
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
	t.Cleanup(func() { _ = sqlDB.Close() })
	return gormDB
}

func TestOrderExpiryWorker_Scenarios(t *testing.T) {
	nowUTC := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	uid := int64(10)

	t.Run("1. online pending expired transitions to expired and decrements terjual without changing kuota", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-1 * time.Minute)
		state.orders[1] = stubExpiryOrderRow{
			id: 1, kodeOrder: "FTX-20261214-EXP00001", userID: &uid,
			namaPemesan: "Budi", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 300000, adminFee: 15000, totalHarga: 315000,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
			createdAt: expiredPast.Add(-15 * time.Minute), updatedAt: expiredPast.Add(-15 * time.Minute),
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 11, orderID: 1, eventTicketID: 100, namaTiket: "VIP", harga: 150000, quantity: 2, subtotal: 300000},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, eventID: 1, kategoriID: 1, venueAreaID: 1, harga: 150000, kuota: 100, terjual: 10}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if count != 1 {
			t.Fatalf("expected 1 expired order, got %d", count)
		}

		if got := state.orders[1].status; got != "expired" {
			t.Errorf("order status = %q, expected expired", got)
		}
		et := state.eventTickets[100]
		if et.kuota != 100 || et.terjual != 8 {
			t.Errorf("expected kuota=100 terjual=8, got kuota=%d terjual=%d", et.kuota, et.terjual)
		}
		if state.commitCount != 1 || state.rollbackCount != 0 {
			t.Errorf("expected commit=1 rollback=0, got commit=%d rollback=%d", state.commitCount, state.rollbackCount)
		}
		if len(state.lockedOrderIDs) != 1 || state.lockedOrderIDs[0] != 1 {
			t.Errorf("expected order 1 locked FOR UPDATE, got %v", state.lockedOrderIDs)
		}
	})

	t.Run("2. online pending not yet expired stays pending and preserves kuota/terjual", func(t *testing.T) {
		state := newStubExpiryDBState()
		notExpired := nowUTC.Add(5 * time.Minute)
		state.orders[2] = stubExpiryOrderRow{
			id: 2, kodeOrder: "FTX-20261214-ACT00002", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &notExpired,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 12, orderID: 2, eventTicketID: 100, quantity: 3},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 100, terjual: 10}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if count != 0 {
			t.Fatalf("expected 0 expired orders, got %d", count)
		}
		// Panggil ExpireOrder langsung juga harus menolak karena belum melewati expired_at.
		expired, err := worker.ExpireOrder(context.Background(), 2)
		if err != nil || expired {
			t.Fatalf("expected direct ExpireOrder to skip unexpired order, got expired=%v err=%v", expired, err)
		}
		if state.orders[2].status != "pending" || state.eventTickets[100].terjual != 10 {
			t.Errorf("unexpired order mutated: status=%q terjual=%d", state.orders[2].status, state.eventTickets[100].terjual)
		}
	})

	t.Run("3. online paid order stays paid and never refunds quota", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-10 * time.Minute)
		paidAt := nowUTC.Add(-20 * time.Minute)
		state.orders[3] = stubExpiryOrderRow{
			id: 3, kodeOrder: "FTX-20261214-PAID0003", userID: &uid,
			status: "paid", salesChannel: "online", expiredAt: &expiredPast, paidAt: &paidAt,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 13, orderID: 3, eventTicketID: 100, quantity: 2},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 100, terjual: 10}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 0 {
			t.Fatalf("expected count=0 err=nil, got count=%d err=%v", count, err)
		}
		expired, err := worker.ExpireOrder(context.Background(), 3)
		if err != nil || expired {
			t.Fatalf("expected paid order skipped, got expired=%v err=%v", expired, err)
		}
		if state.orders[3].status != "paid" || state.eventTickets[100].terjual != 10 {
			t.Errorf("paid order changed unexpectedly: status=%q terjual=%d", state.orders[3].status, state.eventTickets[100].terjual)
		}
	})

	t.Run("4. online cancelled order stays cancelled and never refunds quota", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-10 * time.Minute)
		state.orders[4] = stubExpiryOrderRow{
			id: 4, kodeOrder: "FTX-20261214-CANC0004", userID: &uid,
			status: "cancelled", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 14, orderID: 4, eventTicketID: 100, quantity: 4},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 100, terjual: 10}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 0 {
			t.Fatalf("expected count=0 err=nil, got count=%d err=%v", count, err)
		}
		expired, err := worker.ExpireOrder(context.Background(), 4)
		if err != nil || expired {
			t.Fatalf("expected cancelled order skipped, got expired=%v err=%v", expired, err)
		}
		if state.orders[4].status != "cancelled" || state.eventTickets[100].terjual != 10 {
			t.Errorf("cancelled order changed unexpectedly: status=%q terjual=%d", state.orders[4].status, state.eventTickets[100].terjual)
		}
	})

	t.Run("5. offline pending order with expired_at NULL stays pending and never refunds quota", func(t *testing.T) {
		state := newStubExpiryDBState()
		state.orders[5] = stubExpiryOrderRow{
			id: 5, kodeOrder: "FTX-20261214-OFF00005",
			status: "pending", salesChannel: "offline", expiredAt: nil,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 15, orderID: 5, eventTicketID: 100, quantity: 3},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 100, terjual: 10}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 0 {
			t.Fatalf("expected count=0 err=nil, got count=%d err=%v", count, err)
		}
		expired, err := worker.ExpireOrder(context.Background(), 5)
		if err != nil || expired {
			t.Fatalf("expected offline order skipped, got expired=%v err=%v", expired, err)
		}
		if state.orders[5].status != "pending" || state.eventTickets[100].terjual != 10 {
			t.Errorf("offline order mutated: status=%q terjual=%d", state.orders[5].status, state.eventTickets[100].terjual)
		}
	})

	t.Run("6. order with multiple order_items restores all quotas and locks tickets ascending", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-2 * time.Minute)
		state.orders[6] = stubExpiryOrderRow{
			id: 6, kodeOrder: "FTX-20261214-MULT0006", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 21, orderID: 6, eventTicketID: 30, quantity: 1},
			{id: 22, orderID: 6, eventTicketID: 10, quantity: 3},
			{id: 23, orderID: 6, eventTicketID: 20, quantity: 2},
		}
		state.eventTickets[10] = stubExpiryEventTicketRow{id: 10, kuota: 50, terjual: 12}
		state.eventTickets[20] = stubExpiryEventTicketRow{id: 20, kuota: 80, terjual: 5}
		state.eventTickets[30] = stubExpiryEventTicketRow{id: 30, kuota: 40, terjual: 1}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 1 {
			t.Fatalf("expected count=1 err=nil, got count=%d err=%v", count, err)
		}

		if state.orders[6].status != "expired" {
			t.Errorf("order status = %q, expected expired", state.orders[6].status)
		}
		if state.eventTickets[10].terjual != 9 || state.eventTickets[20].terjual != 3 || state.eventTickets[30].terjual != 0 {
			t.Errorf("unexpected terjual after multi-item expiry: t10=%d t20=%d t30=%d",
				state.eventTickets[10].terjual, state.eventTickets[20].terjual, state.eventTickets[30].terjual)
		}
		if len(state.lockedEventTicketIDs) != 3 ||
			state.lockedEventTicketIDs[0] != 10 ||
			state.lockedEventTicketIDs[1] != 20 ||
			state.lockedEventTicketIDs[2] != 30 {
			t.Errorf("expected tickets locked ascending [10 20 30], got %v", state.lockedEventTicketIDs)
		}
	})

	t.Run("7. processing expiry twice sequentially or concurrently restores quota only once", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-3 * time.Minute)
		state.orders[7] = stubExpiryOrderRow{
			id: 7, kodeOrder: "FTX-20261214-IDEM0007", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 31, orderID: 7, eventTicketID: 100, quantity: 4},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 100, terjual: 10}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		// Panggil dua worker secara bersamaan (goroutine race).
		var wg sync.WaitGroup
		results := make(chan bool, 2)
		errs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok, err := worker.ExpireOrder(context.Background(), 7)
				results <- ok
				errs <- err
			}()
		}
		wg.Wait()
		close(results)
		close(errs)

		for err := range errs {
			if err != nil {
				t.Fatalf("unexpected concurrent error: %v", err)
			}
		}
		trueCount := 0
		for ok := range results {
			if ok {
				trueCount++
			}
		}
		if trueCount != 1 {
			t.Fatalf("expected exactly 1 caller to expire order, got %d", trueCount)
		}

		// Panggil lagi RunOnce berikutnya -> tetap tidak memproses ulang.
		secondRunCount, err := worker.RunOnce(context.Background())
		if err != nil || secondRunCount != 0 {
			t.Fatalf("expected second RunOnce=0 err=nil, got count=%d err=%v", secondRunCount, err)
		}

		if state.orders[7].status != "expired" || state.eventTickets[100].terjual != 6 {
			t.Errorf("expected status=expired terjual=6 (once), got status=%q terjual=%d",
				state.orders[7].status, state.eventTickets[100].terjual)
		}
	})

	t.Run("8. database failure mid-transaction rolls back order status and all prior ticket updates", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-5 * time.Minute)
		state.orders[8] = stubExpiryOrderRow{
			id: 8, kodeOrder: "FTX-20261214-FAIL0008", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 41, orderID: 8, eventTicketID: 10, quantity: 2},
			{id: 42, orderID: 8, eventTicketID: 20, quantity: 3},
		}
		state.eventTickets[10] = stubExpiryEventTicketRow{id: 10, kuota: 50, terjual: 10}
		state.eventTickets[20] = stubExpiryEventTicketRow{id: 20, kuota: 50, terjual: 8}
		// Item pertama (10) berhasil di-update dalam staging, lalu item kedua (20) gagal.
		state.failTicketUpdateID = 20
		state.forceTicketUpdateErr = errors.New("simulated db failure on second ticket")

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		var logged []string
		worker.logf = func(format string, v ...interface{}) {
			logged = append(logged, fmt.Sprintf(format, v...))
		}

		count, err := worker.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("RunOnce should swallow per-order failure without returning fatal err, got %v", err)
		}
		if count != 0 {
			t.Fatalf("expected 0 expired orders after rollback, got %d", count)
		}
		if len(logged) == 0 || !strings.Contains(logged[0], "[ORDER EXPIRY ERROR]") {
			t.Errorf("expected [ORDER EXPIRY ERROR] log, got %v", logged)
		}
		// Bukti nyata rollback: status order TETAP pending dan terjual tiket 10 & 20 TETAP utuh.
		if state.orders[8].status != "pending" {
			t.Errorf("expected order status rolled back to pending, got %q", state.orders[8].status)
		}
		if state.eventTickets[10].terjual != 10 || state.eventTickets[20].terjual != 8 {
			t.Errorf("expected terjual rolled back to 10 & 8, got t10=%d t20=%d",
				state.eventTickets[10].terjual, state.eventTickets[20].terjual)
		}
		if state.commitCount != 0 || state.rollbackCount != 1 {
			t.Errorf("expected commit=0 rollback=1, got commit=%d rollback=%d", state.commitCount, state.rollbackCount)
		}
	})

	t.Run("9. guards against negative terjual via rollback and continues processing subsequent orders", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-5 * time.Minute)
		// Order 9 corrupt terjual (< quantity) -> harus rollback & lanjut ke Order 10
		state.orders[9] = stubExpiryOrderRow{
			id: 9, kodeOrder: "FTX-20261214-BAD00009", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orders[10] = stubExpiryOrderRow{
			id: 10, kodeOrder: "FTX-20261214-OK000010", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 51, orderID: 9, eventTicketID: 101, quantity: 5},
			{id: 52, orderID: 10, eventTicketID: 102, quantity: 2},
		}
		state.eventTickets[101] = stubExpiryEventTicketRow{id: 101, kuota: 50, terjual: 2}
		state.eventTickets[102] = stubExpiryEventTicketRow{id: 102, kuota: 50, terjual: 7}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.batchSize = 1 // sekalian uji pagination batch multi-iterasi
		worker.nowFunc = func() time.Time { return nowUTC }
		worker.logf = func(string, ...interface{}) {}

		count, err := worker.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if count != 1 {
			t.Fatalf("expected 1 order succeeded despite order 9 error, got %d", count)
		}
		if state.orders[9].status != "pending" || state.eventTickets[101].terjual != 2 {
			t.Errorf("order 9 should stay pending with terjual=2, got status=%q terjual=%d",
				state.orders[9].status, state.eventTickets[101].terjual)
		}
		if state.orders[10].status != "expired" || state.eventTickets[102].terjual != 5 {
			t.Errorf("order 10 should expire with terjual=5, got status=%q terjual=%d",
				state.orders[10].status, state.eventTickets[102].terjual)
		}
	})

	t.Run("10. background worker runs startup pass, periodic ticks, and stops cleanly on cancel", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-1 * time.Minute)
		state.orders[11] = stubExpiryOrderRow{
			id: 11, kodeOrder: "FTX-20261214-BOOT0011", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 61, orderID: 11, eventTicketID: 100, quantity: 1},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 4}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, 15*time.Millisecond)
		worker.nowFunc = func() time.Time { return nowUTC }
		worker.logf = func(string, ...interface{}) {}

		ctx, cancel := context.WithCancel(context.Background())
		done := worker.Start(ctx)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			state.mu.Lock()
			status := state.orders[11].status
			terjual := state.eventTickets[100].terjual
			state.mu.Unlock()
			if status == "expired" && terjual == 3 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		// Tambahkan order baru yang expired saat worker sudah berjalan -> akan diproses pada tick berikutnya.
		state.mu.Lock()
		state.orders[12] = stubExpiryOrderRow{
			id: 12, kodeOrder: "FTX-20261214-TICK0012", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = append(state.orderItems, stubExpiryOrderItemRow{id: 62, orderID: 12, eventTicketID: 100, quantity: 2})
		state.mu.Unlock()

		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			state.mu.Lock()
			status := state.orders[12].status
			terjual := state.eventTickets[100].terjual
			state.mu.Unlock()
			if status == "expired" && terjual == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("worker did not stop after context cancellation")
		}

		state.mu.Lock()
		defer state.mu.Unlock()
		if state.orders[11].status != "expired" || state.orders[12].status != "expired" || state.eventTickets[100].terjual != 1 {
			t.Errorf("unexpected worker results: o11=%q o12=%q terjual=%d",
				state.orders[11].status, state.orders[12].status, state.eventTickets[100].terjual)
		}
	})
}

func TestOrderExpiryWorker_PaymentSync(t *testing.T) {
	nowUTC := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	uid := int64(10)

	t.Run("1. expired online order updates pending payment to rejected/expire and restores quota", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-2 * time.Minute)
		state.orders[1] = stubExpiryOrderRow{
			id: 1, kodeOrder: "FTX-20261215-SYNC01", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 11, orderID: 1, eventTicketID: 100, quantity: 3},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 10}
		state.payments[10] = stubExpiryPaymentRow{
			id: 10, orderID: 1, metodePembayaran: "midtrans", jumlahBayar: 450000, status: "pending", transactionStatus: "pending",
		}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 1 {
			t.Fatalf("expected count=1 err=nil, got count=%d err=%v", count, err)
		}

		if state.orders[1].status != "expired" {
			t.Errorf("order status = %q, expected expired", state.orders[1].status)
		}
		if state.payments[10].status != "rejected" || state.payments[10].transactionStatus != "expire" {
			t.Errorf("expected payment status=rejected transaction_status=expire, got status=%q trx=%q",
				state.payments[10].status, state.payments[10].transactionStatus)
		}
		if state.eventTickets[100].terjual != 7 {
			t.Errorf("expected terjual=7, got %d", state.eventTickets[100].terjual)
		}
	})

	t.Run("2. expired online order without payment succeeds and restores quota", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-2 * time.Minute)
		state.orders[2] = stubExpiryOrderRow{
			id: 2, kodeOrder: "FTX-20261215-NOPAY02", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 12, orderID: 2, eventTicketID: 100, quantity: 2},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 5}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 1 {
			t.Fatalf("expected count=1 err=nil, got count=%d err=%v", count, err)
		}
		if state.orders[2].status != "expired" || state.eventTickets[100].terjual != 3 {
			t.Errorf("unexpected state: order=%q terjual=%d", state.orders[2].status, state.eventTickets[100].terjual)
		}
	})

	t.Run("3 and 4. verified and existing rejected payments remain unchanged", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-2 * time.Minute)
		state.orders[3] = stubExpiryOrderRow{
			id: 3, kodeOrder: "FTX-20261215-KEEPVER", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orders[4] = stubExpiryOrderRow{
			id: 4, kodeOrder: "FTX-20261215-KEEPREJ", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 13, orderID: 3, eventTicketID: 100, quantity: 1},
			{id: 14, orderID: 4, eventTicketID: 100, quantity: 1},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 5}
		state.payments[30] = stubExpiryPaymentRow{
			id: 30, orderID: 3, metodePembayaran: "midtrans", status: "verified", transactionStatus: "settlement",
		}
		state.payments[40] = stubExpiryPaymentRow{
			id: 40, orderID: 4, metodePembayaran: "midtrans", status: "rejected", transactionStatus: "deny",
		}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 2 {
			t.Fatalf("expected count=2 err=nil, got count=%d err=%v", count, err)
		}
		if state.payments[30].status != "verified" || state.payments[30].transactionStatus != "settlement" {
			t.Errorf("verified payment must NOT change, got %+v", state.payments[30])
		}
		if state.payments[40].status != "rejected" || state.payments[40].transactionStatus != "deny" {
			t.Errorf("rejected payment must preserve original transaction_status=deny, got %+v", state.payments[40])
		}
	})

	t.Run("5. multiple payments updates all pending payments for target order only and keeps verified/rejected/other orders untouched", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-2 * time.Minute)
		stillActive := nowUTC.Add(5 * time.Minute)

		state.orders[5] = stubExpiryOrderRow{
			id: 5, kodeOrder: "FTX-20261215-MULTI5", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orders[6] = stubExpiryOrderRow{
			id: 6, kodeOrder: "FTX-20261215-OTHER6", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &stillActive,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 15, orderID: 5, eventTicketID: 100, quantity: 2},
			{id: 16, orderID: 6, eventTicketID: 100, quantity: 1},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 10}

		state.payments[51] = stubExpiryPaymentRow{id: 51, orderID: 5, status: "pending", transactionStatus: "pending"}
		state.payments[52] = stubExpiryPaymentRow{id: 52, orderID: 5, status: "pending", transactionStatus: ""}
		state.payments[53] = stubExpiryPaymentRow{id: 53, orderID: 5, status: "verified", transactionStatus: "settlement"}
		state.payments[54] = stubExpiryPaymentRow{id: 54, orderID: 5, status: "rejected", transactionStatus: "cancel"}
		state.payments[61] = stubExpiryPaymentRow{id: 61, orderID: 6, status: "pending", transactionStatus: "pending"}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 1 {
			t.Fatalf("expected count=1 err=nil, got count=%d err=%v", count, err)
		}

		if state.payments[51].status != "rejected" || state.payments[51].transactionStatus != "expire" {
			t.Errorf("payment 51 must be rejected/expire, got %+v", state.payments[51])
		}
		if state.payments[52].status != "rejected" || state.payments[52].transactionStatus != "expire" {
			t.Errorf("payment 52 must be rejected/expire, got %+v", state.payments[52])
		}
		if state.payments[53].status != "verified" || state.payments[53].transactionStatus != "settlement" {
			t.Errorf("payment 53 verified must stay untouched, got %+v", state.payments[53])
		}
		if state.payments[54].status != "rejected" || state.payments[54].transactionStatus != "cancel" {
			t.Errorf("payment 54 rejected must stay cancel, got %+v", state.payments[54])
		}
		if state.payments[61].status != "pending" || state.payments[61].transactionStatus != "pending" {
			t.Errorf("other order payment 61 must NOT be modified, got %+v", state.payments[61])
		}
	})

	t.Run("6. failure updating payment or quota rolls back order, quota, and payment atomically", func(t *testing.T) {
		// 6a. Gagal saat update payment
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-2 * time.Minute)
		state.orders[7] = stubExpiryOrderRow{
			id: 7, kodeOrder: "FTX-20261215-PAYFAIL", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 17, orderID: 7, eventTicketID: 100, quantity: 2},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 10}
		state.payments[71] = stubExpiryPaymentRow{id: 71, orderID: 7, status: "pending", transactionStatus: "pending"}
		state.failPaymentUpdateOrderID = 7
		state.forcePaymentUpdateErr = errors.New("simulated payment update error")

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }
		var logged []string
		worker.logf = func(format string, v ...interface{}) {
			logged = append(logged, fmt.Sprintf(format, v...))
		}

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 0 {
			t.Fatalf("expected RunOnce count=0 err=nil on isolated order error, got count=%d err=%v", count, err)
		}
		if state.orders[7].status != "pending" || state.eventTickets[100].terjual != 10 || state.payments[71].status != "pending" || state.rollbackCount != 1 {
			t.Errorf("expected full rollback on payment update failure: ord=%q terjual=%d pay=%q rollbacks=%d",
				state.orders[7].status, state.eventTickets[100].terjual, state.payments[71].status, state.rollbackCount)
		}
		if len(logged) == 0 || !strings.Contains(logged[0], "[ORDER EXPIRY ERROR]") {
			t.Errorf("expected error log, got %v", logged)
		}

		// 6b. Update payment sempat sukses di staging, lalu gagal saat update event_tickets -> payment ikut rollback
		state2 := newStubExpiryDBState()
		state2.orders[8] = stubExpiryOrderRow{
			id: 8, kodeOrder: "FTX-20261215-TKTFAIL", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state2.orderItems = []stubExpiryOrderItemRow{
			{id: 18, orderID: 8, eventTicketID: 200, quantity: 2},
		}
		state2.eventTickets[200] = stubExpiryEventTicketRow{id: 200, kuota: 50, terjual: 10}
		state2.payments[81] = stubExpiryPaymentRow{id: 81, orderID: 8, status: "pending", transactionStatus: "pending"}
		state2.failTicketUpdateID = 200
		state2.forceTicketUpdateErr = errors.New("simulated ticket update error")

		db2 := setupStubExpiryGormDB(t, state2)
		worker2 := NewOrderExpiryWorker(db2, DefaultOrderExpiryInterval)
		worker2.nowFunc = func() time.Time { return nowUTC }
		worker2.logf = func(string, ...interface{}) {}

		count2, err2 := worker2.RunOnce(context.Background())
		if err2 != nil || count2 != 0 {
			t.Fatalf("expected count=0 err=nil, got count=%d err=%v", count2, err2)
		}
		if state2.orders[8].status != "pending" || state2.payments[81].status != "pending" ||
			state2.payments[81].transactionStatus != "pending" || state2.eventTickets[200].terjual != 10 {
			t.Errorf("payment update must roll back when ticket update fails: ord=%q pay=%+v terjual=%d",
				state2.orders[8].status, state2.payments[81], state2.eventTickets[200].terjual)
		}
	})

	t.Run("7. offline pending order and its pending payment are ignored by expiry worker", func(t *testing.T) {
		state := newStubExpiryDBState()
		state.orders[9] = stubExpiryOrderRow{
			id: 9, kodeOrder: "FTX-20261215-OFFLINE9",
			status: "pending", salesChannel: "offline", expiredAt: nil,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 19, orderID: 9, eventTicketID: 100, quantity: 2},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 10}
		state.payments[91] = stubExpiryPaymentRow{
			id: 91, orderID: 9, metodePembayaran: "cash", status: "pending", transactionStatus: "",
		}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		count, err := worker.RunOnce(context.Background())
		if err != nil || count != 0 {
			t.Fatalf("expected count=0 err=nil, got count=%d err=%v", count, err)
		}
		if state.orders[9].status != "pending" || state.payments[91].status != "pending" || state.eventTickets[100].terjual != 10 {
			t.Errorf("offline order/payment mutated unexpectedly: ord=%q pay=%+v terjual=%d",
				state.orders[9].status, state.payments[91], state.eventTickets[100].terjual)
		}
	})

	t.Run("8. repeated worker executions do not double-refund quota or re-update payment", func(t *testing.T) {
		state := newStubExpiryDBState()
		expiredPast := nowUTC.Add(-2 * time.Minute)
		state.orders[10] = stubExpiryOrderRow{
			id: 10, kodeOrder: "FTX-20261215-REPEAT10", userID: &uid,
			status: "pending", salesChannel: "online", expiredAt: &expiredPast,
		}
		state.orderItems = []stubExpiryOrderItemRow{
			{id: 20, orderID: 10, eventTicketID: 100, quantity: 4},
		}
		state.eventTickets[100] = stubExpiryEventTicketRow{id: 100, kuota: 50, terjual: 10}
		state.payments[101] = stubExpiryPaymentRow{
			id: 101, orderID: 10, metodePembayaran: "midtrans", status: "pending", transactionStatus: "pending",
		}

		db := setupStubExpiryGormDB(t, state)
		worker := NewOrderExpiryWorker(db, DefaultOrderExpiryInterval)
		worker.nowFunc = func() time.Time { return nowUTC }

		c1, err1 := worker.RunOnce(context.Background())
		c2, err2 := worker.RunOnce(context.Background())
		c3, err3 := worker.ExpireOrder(context.Background(), 10)
		if err1 != nil || c1 != 1 || err2 != nil || c2 != 0 || err3 != nil || c3 {
			t.Fatalf("unexpected repeated worker outputs: (%d,%v) (%d,%v) (%v,%v)", c1, err1, c2, err2, c3, err3)
		}

		if state.orders[10].status != "expired" || state.eventTickets[100].terjual != 6 ||
			state.payments[101].status != "rejected" || state.payments[101].transactionStatus != "expire" ||
			state.paymentUpdates != 1 || state.ticketUpdates != 1 {
			t.Errorf("unexpected repeated state: ord=%q terjual=%d pay=%+v payUpdates=%d ticketUpdates=%d",
				state.orders[10].status, state.eventTickets[100].terjual, state.payments[101], state.paymentUpdates, state.ticketUpdates)
		}
	})
}
