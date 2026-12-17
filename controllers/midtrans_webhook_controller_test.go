package controllers

import (
	"context"
	"crypto/sha512"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fasttix-backend/config"
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type stubWebhookTicketRow struct {
	id          int64
	orderItemID int64
	kodeTiket   string
	qrToken     string
	status      string
	issuedAt    *time.Time
	usedAt      *time.Time
	createdAt   *time.Time
	updatedAt   *time.Time
}

type stubWebhookDBState struct {
	mu                 sync.Mutex
	txMu               sync.Mutex
	orders             map[int64]stubPayOrderRow
	orderItems         []stubPayOrderItemRow
	eventStatus        string
	payments           map[int64]stubPayPaymentRow
	refunds            map[int64]stubRefundDBRow
	nextRefundID       int64
	tickets            []stubWebhookTicketRow
	nextTicketID       int64
	commitCount        int
	rollbackCount      int
	lockedOrderIDs     []int64
	lockedPaymentIDs   []int64
	insertTicketsErr   error
	failNextTicketsErr error
}

func newStubWebhookDBState() *stubWebhookDBState {
	return &stubWebhookDBState{
		orders:       make(map[int64]stubPayOrderRow),
		eventStatus:  "ongoing",
		payments:     make(map[int64]stubPayPaymentRow),
		refunds:      make(map[int64]stubRefundDBRow),
		nextRefundID: 1,
		nextTicketID: 1,
	}
}

var stubWebhookDriverCounter atomic.Int64

type stubWebhookDriver struct {
	state *stubWebhookDBState
}

func (d *stubWebhookDriver) Open(_ string) (driver.Conn, error) {
	return &stubWebhookConn{state: d.state}, nil
}

type stubWebhookConn struct {
	state *stubWebhookDBState
	tx    *stubWebhookTx
}

type stubWebhookTx struct {
	conn          *stubWebhookConn
	stageOrders   map[int64]stubPayOrderRow
	stagePayments map[int64]stubPayPaymentRow
	stageRefunds  map[int64]stubRefundDBRow
	stageTickets  []stubWebhookTicketRow
	stageNextTID  int64
	stageNextRID  int64
}

func cloneWebhookOrders(src map[int64]stubPayOrderRow) map[int64]stubPayOrderRow {
	dst := make(map[int64]stubPayOrderRow, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func cloneWebhookPayments(src map[int64]stubPayPaymentRow) map[int64]stubPayPaymentRow {
	dst := make(map[int64]stubPayPaymentRow, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func cloneWebhookTickets(src []stubWebhookTicketRow) []stubWebhookTicketRow {
	dst := make([]stubWebhookTicketRow, len(src))
	copy(dst, src)
	return dst
}

func cloneWebhookRefunds(src map[int64]stubRefundDBRow) map[int64]stubRefundDBRow {
	dst := make(map[int64]stubRefundDBRow, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (c *stubWebhookConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *stubWebhookConn) Close() error { return nil }

func (c *stubWebhookConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *stubWebhookConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.state.txMu.Lock()
	c.state.mu.Lock()
	tx := &stubWebhookTx{
		conn:          c,
		stageOrders:   cloneWebhookOrders(c.state.orders),
		stagePayments: cloneWebhookPayments(c.state.payments),
		stageRefunds:  cloneWebhookRefunds(c.state.refunds),
		stageTickets:  cloneWebhookTickets(c.state.tickets),
		stageNextTID:  c.state.nextTicketID,
		stageNextRID:  c.state.nextRefundID,
	}
	c.state.mu.Unlock()
	c.tx = tx
	return tx, nil
}

func (t *stubWebhookTx) Commit() error {
	t.conn.state.mu.Lock()
	t.conn.state.orders = t.stageOrders
	t.conn.state.payments = t.stagePayments
	t.conn.state.refunds = t.stageRefunds
	t.conn.state.tickets = t.stageTickets
	t.conn.state.nextTicketID = t.stageNextTID
	t.conn.state.nextRefundID = t.stageNextRID
	t.conn.state.commitCount++
	t.conn.state.mu.Unlock()
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (t *stubWebhookTx) Rollback() error {
	t.conn.state.mu.Lock()
	t.conn.state.rollbackCount++
	t.conn.state.mu.Unlock()
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (c *stubWebhookConn) activeOrders() map[int64]stubPayOrderRow {
	if c.tx != nil {
		return c.tx.stageOrders
	}
	return c.state.orders
}

func (c *stubWebhookConn) activePayments() map[int64]stubPayPaymentRow {
	if c.tx != nil {
		return c.tx.stagePayments
	}
	return c.state.payments
}

func (c *stubWebhookConn) activeTickets() []stubWebhookTicketRow {
	if c.tx != nil {
		return c.tx.stageTickets
	}
	return c.state.tickets
}

func (c *stubWebhookConn) activeRefunds() map[int64]stubRefundDBRow {
	if c.tx != nil {
		return c.tx.stageRefunds
	}
	return c.state.refunds
}

var reSQLParamAssign = regexp.MustCompile(`(?:"?([a-zA-Z0-9_]+)"?)\s*=\s*\$(\d+)`)

func extractUpdateClauseValues(query string, args []driver.NamedValue) (setMap map[string]interface{}, whereMap map[string]interface{}, err error) {
	setIdx := strings.Index(strings.ToLower(query), " set ")
	whereIdx := strings.Index(strings.ToLower(query), " where ")
	if setIdx < 0 || whereIdx < 0 || whereIdx <= setIdx {
		return nil, nil, fmt.Errorf("unexpected UPDATE syntax: %s", query)
	}

	setPart := query[setIdx+5 : whereIdx]
	wherePart := query[whereIdx+7:]

	parsePart := func(part string) (map[string]interface{}, error) {
		out := make(map[string]interface{})
		// Cocokkan baik "col"=$N maupun col = $N (WHERE buatan manual memakai col tanpa tanda kutip)
		matches := reSQLParamAssign.FindAllStringSubmatch(part, -1)
		for _, m := range matches {
			col := strings.ToLower(m[1])
			paramIdx, convErr := strconv.Atoi(m[2])
			if convErr != nil || paramIdx <= 0 || paramIdx > len(args) {
				return nil, fmt.Errorf("invalid placeholder $%s in %s", m[2], part)
			}
			out[col] = args[paramIdx-1].Value
		}
		return out, nil
	}

	setMap, err = parsePart(setPart)
	if err != nil {
		return nil, nil, err
	}
	whereMap, err = parsePart(wherePart)
	if err != nil {
		return nil, nil, err
	}
	return setMap, whereMap, nil
}

func (c *stubWebhookConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `update "payments"`) {
		setMap, whereMap, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}

		targetID, _ := whereMap["id"].(int64)
		paymentsMap := c.activePayments()
		p, ok := paymentsMap[targetID]
		if !ok {
			return driver.RowsAffected(0), nil
		}
		if expectedStatus, hasStatus := whereMap["status"].(string); hasStatus && p.status != expectedStatus {
			return driver.RowsAffected(0), nil
		}

		for col, val := range setMap {
			switch col {
			case "status":
				if s, ok := val.(string); ok {
					p.status = s
				}
			case "verified_at":
				p.verifiedAt = driverValTimePtr(val)
			case "settlement_time":
				p.settlementTime = driverValTimePtr(val)
			case "transaction_status":
				p.transactionStatus = driverValStringPtr(val)
			case "midtrans_transaction_id":
				p.midtransTransactionID = driverValStringPtr(val)
			case "payment_type":
				p.paymentType = driverValStringPtr(val)
			case "notes":
				p.notes = driverValStringPtr(val)
			case "updated_at":
				if tm, ok := val.(time.Time); ok {
					p.updatedAt = tm
				}
			}
		}
		paymentsMap[targetID] = p
		return driver.RowsAffected(1), nil
	}

	if strings.Contains(qLower, `update "orders"`) {
		setMap, whereMap, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}

		targetID, _ := whereMap["id"].(int64)
		ordersMap := c.activeOrders()
		ord, ok := ordersMap[targetID]
		if !ok {
			return driver.RowsAffected(0), nil
		}
		if expectedStatus, hasStatus := whereMap["status"].(string); hasStatus && ord.status != expectedStatus {
			return driver.RowsAffected(0), nil
		}
		if expectedChannel, hasChan := whereMap["sales_channel"].(string); hasChan && ord.salesChannel != expectedChannel {
			return driver.RowsAffected(0), nil
		}

		for col, val := range setMap {
			switch col {
			case "status":
				if s, ok := val.(string); ok {
					ord.status = s
				}
			case "paid_at":
				ord.paidAt = driverValTimePtr(val)
			case "updated_at":
				if tm, ok := val.(time.Time); ok {
					ord.updatedAt = tm
				}
			}
		}
		ordersMap[targetID] = ord
		return driver.RowsAffected(1), nil
	}

	if strings.Contains(qLower, `update "tickets"`) {
		setMap, _, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}
		targetIDs := extractWhereIntIDs(query, args)
		tks := c.activeTickets()
		var affected int64
		for i := range tks {
			if len(targetIDs) > 0 && !targetIDs[tks[i].orderItemID] {
				continue
			}
			if st, ok := setMap["status"].(string); ok {
				tks[i].status = st
			}
			if tm, ok := setMap["updated_at"].(time.Time); ok {
				tks[i].updatedAt = &tm
			}
			affected++
		}
		if c.tx != nil {
			c.tx.stageTickets = tks
		} else {
			c.state.tickets = tks
		}
		return driver.RowsAffected(affected), nil
	}

	if strings.Contains(qLower, `update "refunds"`) {
		setMap, _, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}
		targetIDs := extractWhereIntIDs(query, args)
		rfMap := c.activeRefunds()
		var affected int64
		for rid, rf := range rfMap {
			if len(targetIDs) > 0 && !targetIDs[rid] {
				continue
			}
			for col, val := range setMap {
				switch col {
				case "status":
					if s, ok := val.(string); ok {
						rf.status = s
					}
				case "failure_reason":
					rf.failureReason = driverValStringPtr(val)
				case "processed_at":
					rf.processedAt = driverValTimePtr(val)
				case "updated_at":
					if tm, ok := val.(time.Time); ok {
						rf.updatedAt = tm
					}
				}
			}
			rfMap[rid] = rf
			affected++
		}
		return driver.RowsAffected(affected), nil
	}

	return driver.RowsAffected(1), nil
}

func (c *stubWebhookConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)

	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `insert into "tickets"`) {
		if c.state.insertTicketsErr != nil {
			return nil, c.state.insertTicketsErr
		}
		if c.state.failNextTicketsErr != nil {
			err := c.state.failNextTicketsErr
			c.state.failNextTicketsErr = nil
			return nil, err
		}

		cols := parseInsertColumnList(query)
		if len(cols) == 0 || len(args)%len(cols) != 0 {
			return nil, fmt.Errorf("insert tickets cols=%d args=%d mismatch", len(cols), len(args))
		}
		numRows := len(args) / len(cols)

		existingTickets := c.activeTickets()
		returningRows := make([][]driver.Value, 0, numRows)

		for r := 0; r < numRows; r++ {
			rowArgs := args[r*len(cols) : (r+1)*len(cols)]
			var tk stubWebhookTicketRow
			for idx, col := range cols {
				val := rowArgs[idx].Value
				switch col {
				case "order_item_id":
					tk.orderItemID, _ = val.(int64)
				case "kode_tiket":
					tk.kodeTiket, _ = val.(string)
				case "qr_token":
					tk.qrToken, _ = val.(string)
				case "status":
					tk.status, _ = val.(string)
				case "issued_at":
					tk.issuedAt = driverValTimePtr(val)
				case "used_at":
					tk.usedAt = driverValTimePtr(val)
				case "created_at":
					tk.createdAt = driverValTimePtr(val)
				case "updated_at":
					tk.updatedAt = driverValTimePtr(val)
				}
			}

			for _, ex := range existingTickets {
				if ex.kodeTiket == tk.kodeTiket || ex.qrToken == tk.qrToken {
					return nil, errors.New(`ERROR: duplicate key value violates unique constraint "tickets_kode_tiket_key" (SQLSTATE 23505)`)
				}
			}

			if c.tx != nil {
				tk.id = c.tx.stageNextTID
				c.tx.stageNextTID++
				c.tx.stageTickets = append(c.tx.stageTickets, tk)
				existingTickets = c.tx.stageTickets
			} else {
				tk.id = c.state.nextTicketID
				c.state.nextTicketID++
				c.state.tickets = append(c.state.tickets, tk)
				existingTickets = c.state.tickets
			}
			returningRows = append(returningRows, []driver.Value{tk.id})
		}

		return &stubGenericRows{cols: []string{"id"}, rows: returningRows}, nil
	}

	if strings.Contains(qLower, `from "payments"`) {
		paymentsMap := c.activePayments()

		var matched *stubPayPaymentRow
		if strings.Contains(qLower, "midtrans_order_id =") && len(args) >= 1 {
			targetMid, _ := args[0].Value.(string)
			for _, p := range paymentsMap {
				if p.midtransOrderID != nil && *p.midtransOrderID == targetMid {
					pCopy := p
					matched = &pCopy
					break
				}
			}
		} else if len(args) >= 1 {
			targetID, _ := args[0].Value.(int64)
			var filterOrderID int64
			hasOrderFilter := strings.Contains(qLower, "order_id =") && len(args) >= 2
			if hasOrderFilter {
				filterOrderID, _ = args[1].Value.(int64)
			}
			if p, ok := paymentsMap[targetID]; ok && (!hasOrderFilter || p.orderID == filterOrderID) {
				pCopy := p
				matched = &pCopy
			}
		}

		if strings.Contains(qLower, "for update") && matched != nil {
			c.state.lockedPaymentIDs = append(c.state.lockedPaymentIDs, matched.id)
		}

		if matched == nil {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}

		return &stubGenericRows{
			cols: []string{
				"id", "order_id", "metode_pembayaran", "jumlah_bayar",
				"bukti_pembayaran", "status", "verified_by", "verified_at",
				"notes", "midtrans_order_id", "midtrans_transaction_id",
				"payment_type", "transaction_status", "settlement_time",
				"snap_token", "snap_redirect_url", "created_at", "updated_at",
			},
			rows: [][]driver.Value{{
				matched.id, matched.orderID, matched.metodePembayaran, matched.jumlahBayar,
				stringPtrDriverVal(matched.buktiPembayaran), matched.status,
				int64PtrDriverVal(matched.verifiedBy), timePtrDriverVal(matched.verifiedAt),
				stringPtrDriverVal(matched.notes), stringPtrDriverVal(matched.midtransOrderID),
				stringPtrDriverVal(matched.midtransTransactionID), stringPtrDriverVal(matched.paymentType),
				stringPtrDriverVal(matched.transactionStatus), timePtrDriverVal(matched.settlementTime),
				stringPtrDriverVal(matched.snapToken), stringPtrDriverVal(matched.snapRedirectURL),
				matched.createdAt, matched.updatedAt,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "refunds"`) {
		var oid int64
		var ch string
		if len(args) >= 2 {
			oid = driverValInt64(args[0].Value)
			ch, _ = args[1].Value.(string)
		}
		var rows [][]driver.Value
		for _, rf := range c.activeRefunds() {
			if (oid > 0 && rf.orderID != oid) || (ch != "" && rf.refundChannel != ch) {
				continue
			}
			var reqByVal, procByVal driver.Value
			if rf.requestedBy != nil {
				reqByVal = int64(*rf.requestedBy)
			}
			if rf.processedBy != nil {
				procByVal = int64(*rf.processedBy)
			}
			rows = append(rows, []driver.Value{
				rf.id, rf.orderID, rf.paymentID, int64(rf.eventID), reqByVal, procByVal,
				rf.refundType, rf.refundChannel, rf.refundKey, stringPtrDriverVal(rf.midtransRefundID),
				rf.ticketAmount, rf.adminFeeAmount, rf.lateSettlementAmount, rf.totalRefundAmount,
				rf.status, stringPtrDriverVal(rf.reason), stringPtrDriverVal(rf.manualReference),
				stringPtrDriverVal(rf.failureReason), rf.requestedAt, timePtrDriverVal(rf.processedAt),
				rf.createdAt, rf.updatedAt,
			})
		}
		return &stubGenericRows{
			cols: []string{
				"id", "order_id", "payment_id", "event_id", "requested_by", "processed_by",
				"refund_type", "refund_channel", "refund_key", "midtrans_refund_id",
				"ticket_amount", "admin_fee_amount", "late_settlement_amount", "total_refund_amount",
				"status", "reason", "manual_reference", "failure_reason", "requested_at", "processed_at",
				"created_at", "updated_at",
			},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "orders"`) {
		var targetID int64
		if len(args) >= 1 {
			targetID, _ = args[0].Value.(int64)
		}
		if strings.Contains(qLower, "for update") {
			c.state.lockedOrderIDs = append(c.state.lockedOrderIDs, targetID)
		}
		ord, ok := c.activeOrders()[targetID]
		if !ok {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}

		return &stubGenericRows{
			cols: []string{
				"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp",
				"subtotal", "admin_fee", "total_harga", "status", "sales_channel",
				"created_by", "expired_at", "paid_at", "created_at", "updated_at",
			},
			rows: [][]driver.Value{{
				ord.id, ord.kodeOrder, int64PtrDriverVal(ord.userID), ord.namaPemesan, ord.emailPemesan, ord.noHP,
				ord.subtotal, ord.adminFee, ord.totalHarga, ord.status, ord.salesChannel,
				int64PtrDriverVal(ord.createdBy), timePtrDriverVal(ord.expiredAt), timePtrDriverVal(ord.paidAt), ord.createdAt, ord.updatedAt,
			}},
		}, nil
	}

	if strings.Contains(qLower, `from "order_items"`) {
		var targetOrderID int64
		if len(args) >= 1 {
			targetOrderID, _ = args[0].Value.(int64)
		}
		var rows [][]driver.Value
		if strings.Contains(qLower, `select "id" from`) || strings.Contains(qLower, "select id from") {
			for _, it := range c.state.orderItems {
				if it.orderID == targetOrderID {
					rows = append(rows, []driver.Value{it.id})
				}
			}
			return &stubGenericRows{cols: []string{"id"}, rows: rows}, nil
		}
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

	if strings.Contains(qLower, `from "event_tickets"`) {
		var rows [][]driver.Value
		seen := make(map[int64]bool)
		for _, a := range args {
			if ticketID, ok := a.Value.(int64); ok && !seen[ticketID] {
				seen[ticketID] = true
				rows = append(rows, []driver.Value{
					ticketID, int64(7), int64(1), int64(4), int64(150000), int64(100), int64(3), time.Now(), time.Now(),
				})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "events"`) {
		evID := int64(7)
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

	if strings.Contains(qLower, `from "tickets"`) && strings.Contains(qLower, "count(") {
		itemIDs := make(map[int64]bool, len(args))
		for _, a := range args {
			if id, ok := a.Value.(int64); ok {
				itemIDs[id] = true
			}
		}
		var count int64
		for _, tk := range c.activeTickets() {
			if itemIDs[tk.orderItemID] {
				count++
			}
		}
		return &stubGenericRows{
			cols: []string{"count"},
			rows: [][]driver.Value{{count}},
		}, nil
	}

	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubWebhookDB(t *testing.T, state *stubWebhookDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_webhook_pg_%d", stubWebhookDriverCounter.Add(1))
	sql.Register(driverName, &stubWebhookDriver{state: state})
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

func computeWebhookSignature(orderID, statusCode, grossAmount, sigSecret string) string {
	sum := sha512.Sum512([]byte(orderID + statusCode + grossAmount + sigSecret))
	return hex.EncodeToString(sum[:])
}

func buildSignedMidtransWebhookPayload(t *testing.T, orderID, statusCode, grossAmount, trxStatus, fraudStatus, trxID, payType, settlementTime, sigSecret string) string {
	t.Helper()
	sig := computeWebhookSignature(orderID, statusCode, grossAmount, sigSecret)
	payload := map[string]string{
		"order_id":           orderID,
		"status_code":        statusCode,
		"gross_amount":       grossAmount,
		"signature_key":      sig,
		"transaction_status": trxStatus,
		"fraud_status":       fraudStatus,
		"transaction_id":     trxID,
		"payment_type":       payType,
		"settlement_time":    settlementTime,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("failed marshaling webhook payload: %v", err)
	}
	return string(raw)
}

func TestHandleMidtransNotification_AllScenarios(t *testing.T) {
	savedDB := config.DB
	origNow := paymentNowFunc
	defer func() {
		config.DB = savedDB
		paymentNowFunc = origNow
	}()

	const sigSecret = "SB-Mid-sig-WEBHOOK_TEST_KEY"
	nowUTC := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC)
	uid10 := int64(10)

	setupWebhookEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv("MIDTRANS_ENVIRONMENT", "sandbox")
		t.Setenv("MIDTRANS_SERVER_KEY", "SB-Mid-server-WEBHOOK_TEST_KEY")
		t.Setenv("MIDTRANS_CLIENT_KEY", "SB-Mid-client-WEBHOOK_TEST_KEY")
		t.Setenv("MIDTRANS_SIGNATURE_KEY", sigSecret)
	}

	newWebhookApp := func() *fiber.App {
		app := fiber.New()
		// Endpoint webhook bersifat public tanpa middleware Protected.
		app.Post("/api/payments/midtrans/notification", HandleMidtransNotification)
		return app
	}

	seedPendingOrderAndPayment := func(orderID, paymentID int64, midOrderID string, totalHarga int64, orderStatus, paymentStatus string) *stubWebhookDBState {
		expFuture := nowUTC.Add(10 * time.Minute)
		state := newStubWebhookDBState()
		state.orders[orderID] = stubPayOrderRow{
			id: orderID, kodeOrder: "FTX-20261215-TEST0001", userID: &uid10,
			namaPemesan: "Budi Santoso", emailPemesan: "budi@example.com", noHP: "081234567890",
			subtotal: 300000, adminFee: 15000, totalHarga: totalHarga,
			status: orderStatus, salesChannel: "online", expiredAt: &expFuture, createdAt: nowUTC.Add(-5 * time.Minute),
		}
		state.orderItems = []stubPayOrderItemRow{
			{id: 201, orderID: orderID, eventTicketID: 4, namaTiket: "VIP - Tribun A", harga: 150000, quantity: 2, subtotal: 300000},
			{id: 202, orderID: orderID, eventTicketID: 5, namaTiket: "CAT1 - Festival", harga: 15000, quantity: 1, subtotal: 15000},
		}
		state.payments[paymentID] = stubPayPaymentRow{
			id: paymentID, orderID: orderID, metodePembayaran: "midtrans",
			jumlahBayar: totalHarga, status: paymentStatus, midtransOrderID: &midOrderID,
		}
		return state
	}

	t.Run("1. valid signature and settlement verifies payment, marks order paid, and issues all tickets", func(t *testing.T) {
		setupWebhookEnv(t)
		paymentNowFunc = func() time.Time { return nowUTC }
		midID := "FTX-20261215-TEST0001-AAAA1111"
		state := seedPendingOrderAndPayment(1, 10, midID, 315000, "pending", "pending")
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "settlement", "accept", "trx-mid-001", "qris", "2026-12-15 21:00:05", sigSecret)
		app := newWebhookApp()
		req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		b, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}
		for _, secret := range []string{sigSecret, "SB-Mid-server-WEBHOOK_TEST_KEY", "SB-Mid-client-WEBHOOK_TEST_KEY"} {
			if strings.Contains(string(b), secret) {
				t.Fatalf("response leaked secret: %s", string(b))
			}
		}

		pay := state.payments[10]
		ord := state.orders[1]
		if pay.status != "verified" || ord.status != "paid" || ord.paidAt == nil || pay.verifiedAt == nil || pay.settlementTime == nil {
			t.Errorf("expected payment verified & order paid with timestamps, got pay=%+v ord=%+v", pay, ord)
		}
		if pay.midtransTransactionID == nil || *pay.midtransTransactionID != "trx-mid-001" ||
			pay.paymentType == nil || *pay.paymentType != "qris" ||
			pay.transactionStatus == nil || *pay.transactionStatus != "settlement" {
			t.Errorf("expected Midtrans transaction metadata saved, got pay=%+v", pay)
		}
		// Total quantity = 2 + 1 = 3 tickets
		if len(state.tickets) != 3 {
			t.Fatalf("expected 3 issued tickets, got %d", len(state.tickets))
		}
		uuidRegex := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
		for _, tk := range state.tickets {
			if !strings.HasPrefix(tk.kodeTiket, "TIX-") || !uuidRegex.MatchString(tk.qrToken) || tk.status != "valid" || tk.issuedAt == nil {
				t.Errorf("invalid issued ticket row: %+v", tk)
			}
		}
	})

	t.Run("2. invalid signature rejects with 401 without mutating DB or issuing tickets", func(t *testing.T) {
		setupWebhookEnv(t)
		midID := "FTX-20261215-TEST0001-BADSIG"
		state := seedPendingOrderAndPayment(2, 20, midID, 315000, "pending", "pending")
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "settlement", "accept", "trx-2", "qris", "", "WRONG_SECRET_KEY")
		app := newWebhookApp()
		req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)

		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Fatalf("status = %d, expected 401", resp.StatusCode)
		}
		if state.payments[20].status != "pending" || state.orders[2].status != "pending" || len(state.tickets) != 0 {
			t.Errorf("invalid signature must not modify DB or issue tickets")
		}
	})

	t.Run("3. payment not found returns 404 without mutating DB", func(t *testing.T) {
		setupWebhookEnv(t)
		state := seedPendingOrderAndPayment(3, 30, "FTX-EXISTS", 315000, "pending", "pending")
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, "FTX-NONEXISTENT-9999", "200", "315000.00", "settlement", "accept", "trx-3", "qris", "", sigSecret)
		app := newWebhookApp()
		req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)

		if resp.StatusCode != fiber.StatusNotFound {
			t.Fatalf("status = %d, expected 404", resp.StatusCode)
		}
		if len(state.tickets) != 0 {
			t.Errorf("must not issue tickets when payment not found")
		}
	})

	t.Run("4. mismatched or fractional gross_amount returns 400 without mutating DB", func(t *testing.T) {
		setupWebhookEnv(t)
		midID := "FTX-20261215-TEST0001-BADAMT"
		state := seedPendingOrderAndPayment(4, 40, midID, 315000, "pending", "pending")
		setupStubWebhookDB(t, state)

		app := newWebhookApp()
		for _, badAmt := range []string{"1000.00", "315000.50", "0.00"} {
			body := buildSignedMidtransWebhookPayload(t, midID, "200", badAmt, "settlement", "accept", "trx-4", "qris", "", sigSecret)
			req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("amount %q -> status %d, expected 400", badAmt, resp.StatusCode)
			}
		}
		if state.payments[40].status != "pending" || state.orders[4].status != "pending" || len(state.tickets) != 0 {
			t.Errorf("mismatched amount must not modify DB or issue tickets")
		}
	})

	t.Run("5. pending notification keeps payment and order pending without tickets", func(t *testing.T) {
		setupWebhookEnv(t)
		midID := "FTX-20261215-TEST0001-PEND"
		state := seedPendingOrderAndPayment(5, 50, midID, 315000, "pending", "pending")
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, midID, "201", "315000.00", "pending", "", "trx-5", "bank_transfer", "", sigSecret)
		app := newWebhookApp()
		req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)

		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200", resp.StatusCode)
		}
		pay := state.payments[50]
		if pay.status != "pending" || state.orders[5].status != "pending" || len(state.tickets) != 0 {
			t.Errorf("pending notification mutated unexpected status: pay=%q ord=%q tickets=%d", pay.status, state.orders[5].status, len(state.tickets))
		}
		if pay.transactionStatus == nil || *pay.transactionStatus != "pending" || pay.paymentType == nil || *pay.paymentType != "bank_transfer" {
			t.Errorf("expected transaction_status=pending and payment_type saved, got %+v", pay)
		}
	})

	t.Run("6, 7, 8. deny, cancel, and expire reject payment while keeping order pending for retry", func(t *testing.T) {
		setupWebhookEnv(t)
		app := newWebhookApp()

		for idx, trxStatus := range []string{"deny", "cancel", "expire"} {
			orderID := int64(60 + idx)
			payID := int64(600 + idx)
			midID := fmt.Sprintf("FTX-20261215-FAIL-%s", strings.ToUpper(trxStatus))
			state := seedPendingOrderAndPayment(orderID, payID, midID, 315000, "pending", "pending")
			setupStubWebhookDB(t, state)

			body := buildSignedMidtransWebhookPayload(t, midID, "202", "315000.00", trxStatus, trxStatus, "trx-fail-"+trxStatus, "echannel", "", sigSecret)
			req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := app.Test(req)

			if resp.StatusCode != fiber.StatusOK {
				t.Fatalf("[%s] status = %d, expected 200", trxStatus, resp.StatusCode)
			}
			pay := state.payments[payID]
			ord := state.orders[orderID]
			if pay.status != "rejected" || pay.transactionStatus == nil || *pay.transactionStatus != trxStatus {
				t.Errorf("[%s] expected payment status=rejected and trx=%s, got status=%q trx=%v", trxStatus, trxStatus, pay.status, pay.transactionStatus)
			}
			if ord.status != "pending" {
				t.Errorf("[%s] order MUST remain pending for customer retry, got %q", trxStatus, ord.status)
			}
			if len(state.tickets) != 0 {
				t.Errorf("[%s] must not issue tickets on failed payment", trxStatus)
			}
		}
	})

	t.Run("9 and 10. capture with fraud_status accept succeeds and challenge stays pending", func(t *testing.T) {
		setupWebhookEnv(t)
		app := newWebhookApp()

		// 9. capture + accept -> paid & tickets issued
		midAccept := "FTX-20261215-CAP-ACC"
		stateAccept := seedPendingOrderAndPayment(9, 90, midAccept, 315000, "pending", "pending")
		setupStubWebhookDB(t, stateAccept)

		bodyAccept := buildSignedMidtransWebhookPayload(t, midAccept, "200", "315000.00", "capture", "accept", "trx-cap-1", "credit_card", "2026-12-15 21:05:00", sigSecret)
		reqAccept := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(bodyAccept))
		reqAccept.Header.Set("Content-Type", "application/json")
		respAccept, _ := app.Test(reqAccept)
		if respAccept.StatusCode != fiber.StatusOK || stateAccept.payments[90].status != "verified" ||
			stateAccept.orders[9].status != "paid" || len(stateAccept.tickets) != 3 {
			t.Errorf("capture+accept failed: code=%d pay=%q ord=%q tickets=%d",
				respAccept.StatusCode, stateAccept.payments[90].status, stateAccept.orders[9].status, len(stateAccept.tickets))
		}

		// 10. capture + challenge -> remains pending without tickets
		midChal := "FTX-20261215-CAP-CHAL"
		stateChal := seedPendingOrderAndPayment(10, 100, midChal, 315000, "pending", "pending")
		setupStubWebhookDB(t, stateChal)

		bodyChal := buildSignedMidtransWebhookPayload(t, midChal, "200", "315000.00", "capture", "challenge", "trx-cap-2", "credit_card", "", sigSecret)
		reqChal := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(bodyChal))
		reqChal.Header.Set("Content-Type", "application/json")
		respChal, _ := app.Test(reqChal)
		if respChal.StatusCode != fiber.StatusOK || stateChal.payments[100].status != "pending" ||
			stateChal.orders[10].status != "pending" || len(stateChal.tickets) != 0 {
			t.Errorf("capture+challenge must stay pending without tickets: code=%d pay=%q ord=%q tickets=%d",
				respChal.StatusCode, stateChal.payments[100].status, stateChal.orders[10].status, len(stateChal.tickets))
		}
	})

	t.Run("11 and 12. duplicate and concurrent settlement webhooks are idempotent and never issue duplicate tickets", func(t *testing.T) {
		setupWebhookEnv(t)
		midID := "FTX-20261215-IDEM-01"
		state := seedPendingOrderAndPayment(11, 110, midID, 315000, "pending", "pending")
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "settlement", "accept", "trx-11", "qris", "2026-12-15 21:10:00", sigSecret)
		app := newWebhookApp()

		// 12. Dua request bersamaan (concurrent)
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req, -1)
				if resp.StatusCode != fiber.StatusOK {
					t.Errorf("concurrent webhook status = %d, expected 200", resp.StatusCode)
				}
			}()
		}
		wg.Wait()

		// 11. Kirim duplikat lagi secara berurutan
		reqDup := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		reqDup.Header.Set("Content-Type", "application/json")
		respDup, _ := app.Test(reqDup)
		if respDup.StatusCode != fiber.StatusOK {
			t.Fatalf("duplicate webhook status = %d, expected 200", respDup.StatusCode)
		}

		if len(state.tickets) != 3 {
			t.Fatalf("expected exactly 3 tickets (no duplicates), got %d", len(state.tickets))
		}
		if len(state.lockedOrderIDs) < 3 || len(state.lockedPaymentIDs) < 3 {
			t.Errorf("expected FOR UPDATE locks on order and payment across webhooks, ordLocks=%d payLocks=%d",
				len(state.lockedOrderIDs), len(state.lockedPaymentIDs))
		}
	})

	t.Run("13 and 14. late settlement after order expired or cancelled does not activate order or issue tickets", func(t *testing.T) {
		setupWebhookEnv(t)
		app := newWebhookApp()

		for idx, st := range []string{"expired", "cancelled"} {
			orderID := int64(130 + idx)
			payID := int64(1300 + idx)
			midID := fmt.Sprintf("FTX-20261215-LATE-%s", strings.ToUpper(st))
			state := seedPendingOrderAndPayment(orderID, payID, midID, 315000, st, "pending")
			setupStubWebhookDB(t, state)

			body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "settlement", "accept", "trx-late-"+st, "gopay", "2026-12-15 21:20:00", sigSecret)
			req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := app.Test(req)

			if resp.StatusCode != fiber.StatusOK {
				t.Fatalf("[%s] status = %d, expected 200", st, resp.StatusCode)
			}
			ord := state.orders[orderID]
			pay := state.payments[payID]
			if ord.status != st || ord.paidAt != nil {
				t.Errorf("[%s] late settlement must NOT re-activate order, got status=%q paidAt=%v", st, ord.status, ord.paidAt)
			}
			if pay.status == "verified" || pay.transactionStatus == nil || *pay.transactionStatus != "settlement" ||
				pay.settlementTime == nil || pay.notes == nil || !strings.Contains(*pay.notes, "refund") {
				t.Errorf("[%s] expected non-verified anomaly recorded with settlement metadata, got pay=%+v", st, pay)
			}
			if len(state.tickets) != 0 {
				t.Errorf("[%s] must NOT issue tickets for late settlement, got %d", st, len(state.tickets))
			}
		}
	})

	t.Run("15. ticket issuance failure rolls back status changes cleanly and allows safe retry", func(t *testing.T) {
		setupWebhookEnv(t)
		midID := "FTX-20261215-ROLLBACK-15"
		state := seedPendingOrderAndPayment(15, 150, midID, 315000, "pending", "pending")
		state.failNextTicketsErr = errors.New("simulated ticket insert failure")
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "settlement", "accept", "trx-15", "qris", "2026-12-15 21:25:00", sigSecret)
		app := newWebhookApp()

		// Percobaan pertama gagal saat insert tickets -> harus rollback penuh & kembalikan 500 agar Midtrans retry.
		req1 := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req1.Header.Set("Content-Type", "application/json")
		resp1, _ := app.Test(req1)
		if resp1.StatusCode != fiber.StatusInternalServerError {
			t.Fatalf("expected 500 when ticket creation fails, got %d", resp1.StatusCode)
		}
		if state.payments[150].status != "pending" || state.orders[15].status != "pending" ||
			state.orders[15].paidAt != nil || len(state.tickets) != 0 || state.rollbackCount != 1 {
			t.Errorf("failed ticket issuance must roll back all status updates: pay=%q ord=%q paidAt=%v tickets=%d rollbacks=%d",
				state.payments[150].status, state.orders[15].status, state.orders[15].paidAt, len(state.tickets), state.rollbackCount)
		}

		// Retry dari Midtrans tanpa error DB -> harus berhasil penuh dan terbitkan 3 tiket.
		req2 := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req2.Header.Set("Content-Type", "application/json")
		resp2, _ := app.Test(req2)
		if resp2.StatusCode != fiber.StatusOK {
			b2, _ := io.ReadAll(resp2.Body)
			t.Fatalf("retry after rollback expected 200, got %d body=%s", resp2.StatusCode, string(b2))
		}
		if state.payments[150].status != "verified" || state.orders[15].status != "paid" || len(state.tickets) != 3 {
			t.Errorf("retry failed: pay=%q ord=%q tickets=%d", state.payments[150].status, state.orders[15].status, len(state.tickets))
		}
	})

	t.Run("16. unknown notification status leaves order pending and issues zero tickets", func(t *testing.T) {
		setupWebhookEnv(t)
		midID := "FTX-20261215-UNKNOWN-16"
		state := seedPendingOrderAndPayment(16, 160, midID, 315000, "pending", "pending")
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "authorize", "", "trx-16", "credit_card", "", sigSecret)
		app := newWebhookApp()
		req := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)

		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200", resp.StatusCode)
		}
		if state.payments[160].status != "pending" || state.orders[16].status != "pending" || len(state.tickets) != 0 {
			t.Errorf("unknown status must not verify payment, pay order, or issue tickets: pay=%q ord=%q tickets=%d",
				state.payments[160].status, state.orders[16].status, len(state.tickets))
		}
	})

	t.Run("17. settlement webhook on cancelled or draft event issues zero tickets, records manual refund anomaly, and stays idempotent on duplicate", func(t *testing.T) {
		setupWebhookEnv(t)
		app := newWebhookApp()

		for idx, evStatus := range []string{"cancelled", "draft"} {
			orderID := int64(170 + idx)
			payID := int64(1700 + idx)
			midID := fmt.Sprintf("FTX-20261215-EV-%s", strings.ToUpper(evStatus))
			state := seedPendingOrderAndPayment(orderID, payID, midID, 315000, "pending", "pending")
			state.eventStatus = evStatus
			setupStubWebhookDB(t, state)

			body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "settlement", "accept", "trx-ev-"+evStatus, "qris", "2026-12-15 21:30:00", sigSecret)

			// Notifikasi pertama
			req1 := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
			req1.Header.Set("Content-Type", "application/json")
			resp1, _ := app.Test(req1)
			if resp1.StatusCode != fiber.StatusOK {
				b1, _ := io.ReadAll(resp1.Body)
				t.Fatalf("[%s] first webhook status = %d, expected 200, body = %s", evStatus, resp1.StatusCode, string(b1))
			}

			ord := state.orders[orderID]
			pay := state.payments[payID]
			if ord.status == "paid" || ord.paidAt != nil {
				t.Errorf("[%s] order must NOT become paid when event is %s, got status=%q paidAt=%v", evStatus, evStatus, ord.status, ord.paidAt)
			}
			if pay.status != "rejected" || pay.verifiedAt != nil || pay.settlementTime == nil {
				t.Errorf("[%s] expected rejected payment anomaly without verification, got pay=%+v", evStatus, pay)
			}
			if pay.notes == nil || !strings.Contains(*pay.notes, "refund manual") || !strings.Contains(*pay.notes, evStatus) {
				t.Errorf("[%s] expected manual refund anomaly note referencing event status, got %v", evStatus, pay.notes)
			}
			if len(state.tickets) != 0 {
				t.Fatalf("[%s] expected 0 tickets issued, got %d", evStatus, len(state.tickets))
			}

			// Notifikasi duplikat tidak boleh menerbitkan tiket atau mengubah order menjadi paid
			req2 := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
			req2.Header.Set("Content-Type", "application/json")
			resp2, _ := app.Test(req2)
			if resp2.StatusCode != fiber.StatusOK {
				b2, _ := io.ReadAll(resp2.Body)
				t.Fatalf("[%s] duplicate webhook status = %d, expected 200, body = %s", evStatus, resp2.StatusCode, string(b2))
			}

			ordDup := state.orders[orderID]
			payDup := state.payments[payID]
			if ordDup.status == "paid" || ordDup.paidAt != nil || payDup.status != "rejected" {
				t.Errorf("[%s] duplicate webhook corrupted state: ord=%q pay=%q", evStatus, ordDup.status, payDup.status)
			}
			if payDup.notes == nil || !strings.Contains(*payDup.notes, "refund manual") {
				t.Errorf("[%s] duplicate webhook must preserve manual refund anomaly note, got %v", evStatus, payDup.notes)
			}
			if len(state.tickets) != 0 {
				t.Errorf("[%s] duplicate webhook must issue 0 tickets, got %d", evStatus, len(state.tickets))
			}
		}
	})

	t.Run("18. refund webhook reconciles processing midtrans refund to succeeded and marks order and tickets cancelled idempotently", func(t *testing.T) {
		setupWebhookEnv(t)
		app := newWebhookApp()

		paidAt := time.Now().UTC().Add(-1 * time.Hour)
		midID := "FTX-20261215-REFUND-180"
		state := seedPendingOrderAndPayment(180, 1800, midID, 315000, "paid", "verified")
		ord := state.orders[180]
		ord.paidAt = &paidAt
		state.orders[180] = ord
		state.tickets = []stubWebhookTicketRow{
			{id: 1, orderItemID: 201, kodeTiket: "TIX-REF-1", qrToken: "550e8400-e29b-41d4-a716-446655440999", status: "valid", issuedAt: &paidAt},
		}
		reason := "Event dibatalkan"
		state.refunds[77] = stubRefundDBRow{
			id: 77, orderID: 180, paymentID: 1800, eventID: 7,
			refundType: "organizer_cancellation", refundChannel: "midtrans",
			refundKey: "evt-7-ord-180-cancel", ticketAmount: 300000, adminFeeAmount: 15000,
			totalRefundAmount: 315000, status: "processing", reason: &reason,
			requestedAt: paidAt, createdAt: paidAt, updatedAt: paidAt,
		}
		setupStubWebhookDB(t, state)

		body := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "refund", "accept", "trx-refund-180", "qris", "2026-12-15 22:00:00", sigSecret)
		req1 := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body))
		req1.Header.Set("Content-Type", "application/json")
		resp1, _ := app.Test(req1)
		if resp1.StatusCode != fiber.StatusOK {
			b1, _ := io.ReadAll(resp1.Body)
			t.Fatalf("refund webhook status = %d, expected 200, body = %s", resp1.StatusCode, string(b1))
		}

		if state.refunds[77].status != "succeeded" || state.refunds[77].processedAt == nil {
			t.Errorf("expected refund 77 succeeded with processed_at, got %+v", state.refunds[77])
		}
		if state.orders[180].status != "cancelled" || state.tickets[0].status != "cancelled" {
			t.Errorf("expected order and ticket cancelled, got order=%q ticket=%q", state.orders[180].status, state.tickets[0].status)
		}

		// Duplicate partial_refund stays idempotent
		body2 := buildSignedMidtransWebhookPayload(t, midID, "200", "315000.00", "partial_refund", "accept", "trx-refund-180", "qris", "2026-12-15 22:00:00", sigSecret)
		req2 := httptest.NewRequest(http.MethodPost, "/api/payments/midtrans/notification", strings.NewReader(body2))
		req2.Header.Set("Content-Type", "application/json")
		resp2, _ := app.Test(req2)
		if resp2.StatusCode != fiber.StatusOK {
			t.Fatalf("duplicate refund webhook status = %d", resp2.StatusCode)
		}
		if state.refunds[77].status != "succeeded" || state.orders[180].status != "cancelled" {
			t.Errorf("duplicate refund webhook mutated state unexpectedly")
		}
	})
}
