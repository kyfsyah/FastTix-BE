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
	"regexp"
	"strconv"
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

type stubRefundEventRow struct {
	id              int
	namaKonser      string
	status          string
	penjualanDibuka bool
	organizerID     int
	categoryID      int
}

type stubOrgMemberRow struct {
	id          int
	organizerID int
	userID      int
	role        string
	status      string
	orgName     string
	orgStatus   string
}

type stubRefundDBRow struct {
	id                   int64
	orderID              int64
	paymentID            int64
	eventID              int
	requestedBy          *int
	processedBy          *int
	refundType           string
	refundChannel        string
	refundKey            string
	midtransRefundID     *string
	ticketAmount         int64
	adminFeeAmount       int64
	lateSettlementAmount int64
	totalRefundAmount    int64
	status               string
	reason               *string
	manualReference      *string
	failureReason        *string
	requestedAt          time.Time
	processedAt          *time.Time
	createdAt            time.Time
	updatedAt            time.Time
}

type stubRefundDBState struct {
	mu           sync.Mutex
	txMu         sync.Mutex
	events       map[int]stubRefundEventRow
	members      []stubOrgMemberRow
	orders       map[int64]stubPayOrderRow
	orderItems   []stubPayOrderItemRow
	eventTickets map[int64]int // event_ticket_id -> event_id
	payments     map[int64]stubPayPaymentRow
	tickets      []stubWebhookTicketRow
	refunds      map[int64]stubRefundDBRow
	refundItems  []models.RefundItem
	nextRefundID int64
	nextItemID   int64
}

func newStubRefundDBState() *stubRefundDBState {
	return &stubRefundDBState{
		events:       make(map[int]stubRefundEventRow),
		orders:       make(map[int64]stubPayOrderRow),
		eventTickets: make(map[int64]int),
		payments:     make(map[int64]stubPayPaymentRow),
		refunds:      make(map[int64]stubRefundDBRow),
		nextRefundID: 1,
		nextItemID:   1,
	}
}

var stubRefundDriverCounter atomic.Int64

type stubRefundDriver struct {
	state *stubRefundDBState
}

func (d *stubRefundDriver) Open(_ string) (driver.Conn, error) {
	return &stubRefundConn{state: d.state}, nil
}

type stubRefundTx struct {
	conn         *stubRefundConn
	events       map[int]stubRefundEventRow
	orders       map[int64]stubPayOrderRow
	payments     map[int64]stubPayPaymentRow
	tickets      []stubWebhookTicketRow
	refunds      map[int64]stubRefundDBRow
	refundItems  []models.RefundItem
	nextRefundID int64
	nextItemID   int64
}

type stubRefundConn struct {
	state *stubRefundDBState
	tx    *stubRefundTx
}

func (c *stubRefundConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubRefundConn) Close() error              { return nil }
func (c *stubRefundConn) Begin() (driver.Tx, error) { return c.BeginTx(context.Background(), driver.TxOptions{}) }

func (c *stubRefundConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.state.txMu.Lock()
	c.state.mu.Lock()

	evCopy := make(map[int]stubRefundEventRow, len(c.state.events))
	for k, v := range c.state.events {
		evCopy[k] = v
	}
	rfCopy := make(map[int64]stubRefundDBRow, len(c.state.refunds))
	for k, v := range c.state.refunds {
		rfCopy[k] = v
	}
	riCopy := make([]models.RefundItem, len(c.state.refundItems))
	copy(riCopy, c.state.refundItems)

	tx := &stubRefundTx{
		conn:         c,
		events:       evCopy,
		orders:       cloneWebhookOrders(c.state.orders),
		payments:     cloneWebhookPayments(c.state.payments),
		tickets:      cloneWebhookTickets(c.state.tickets),
		refunds:      rfCopy,
		refundItems:  riCopy,
		nextRefundID: c.state.nextRefundID,
		nextItemID:   c.state.nextItemID,
	}
	c.state.mu.Unlock()
	c.tx = tx
	return tx, nil
}

func (t *stubRefundTx) Commit() error {
	t.conn.state.mu.Lock()
	t.conn.state.events = t.events
	t.conn.state.orders = t.orders
	t.conn.state.payments = t.payments
	t.conn.state.tickets = t.tickets
	t.conn.state.refunds = t.refunds
	t.conn.state.refundItems = t.refundItems
	t.conn.state.nextRefundID = t.nextRefundID
	t.conn.state.nextItemID = t.nextItemID
	t.conn.state.mu.Unlock()
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (t *stubRefundTx) Rollback() error {
	t.conn.tx = nil
	t.conn.state.txMu.Unlock()
	return nil
}

func (c *stubRefundConn) activeEvents() map[int]stubRefundEventRow {
	if c.tx != nil {
		return c.tx.events
	}
	return c.state.events
}

func (c *stubRefundConn) activeOrders() map[int64]stubPayOrderRow {
	if c.tx != nil {
		return c.tx.orders
	}
	return c.state.orders
}

func (c *stubRefundConn) activePayments() map[int64]stubPayPaymentRow {
	if c.tx != nil {
		return c.tx.payments
	}
	return c.state.payments
}

func (c *stubRefundConn) activeTickets() []stubWebhookTicketRow {
	if c.tx != nil {
		return c.tx.tickets
	}
	return c.state.tickets
}

func (c *stubRefundConn) setActiveTickets(tks []stubWebhookTicketRow) {
	if c.tx != nil {
		c.tx.tickets = tks
	} else {
		c.state.tickets = tks
	}
}

func (c *stubRefundConn) activeRefunds() map[int64]stubRefundDBRow {
	if c.tx != nil {
		return c.tx.refunds
	}
	return c.state.refunds
}

func driverValIntPtr(v interface{}) *int {
	if v == nil {
		return nil
	}
	if i64, ok := v.(int64); ok {
		val := int(i64)
		return &val
	}
	if i, ok := v.(int); ok {
		return &i
	}
	return nil
}

func driverValInt64(v interface{}) int64 {
	if i64, ok := v.(int64); ok {
		return i64
	}
	if r, ok := v.(models.Rupiah); ok {
		return int64(r)
	}
	return 0
}

func extractWhereIntIDs(query string, args []driver.NamedValue) map[int64]bool {
	out := make(map[int64]bool)
	whereIdx := strings.Index(strings.ToLower(query), " where ")
	if whereIdx < 0 {
		return out
	}
	wherePart := query[whereIdx:]
	reParam := regexp.MustCompile(`\$(\d+)`)
	for _, m := range reParam.FindAllStringSubmatch(wherePart, -1) {
		pIdx, err := strconv.Atoi(m[1])
		if err != nil || pIdx <= 0 || pIdx > len(args) {
			continue
		}
		if id, ok := args[pIdx-1].Value.(int64); ok {
			out[id] = true
		}
	}
	return out
}

func (c *stubRefundConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `update "events"`) {
		setMap, whereMap, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}
		idVal, _ := whereMap["id"].(int64)
		eventsMap := c.activeEvents()
		ev, ok := eventsMap[int(idVal)]
		if !ok {
			return driver.RowsAffected(0), nil
		}
		if st, ok := setMap["status"].(string); ok {
			ev.status = st
		}
		if pb, ok := setMap["penjualan_dibuka"].(bool); ok {
			ev.penjualanDibuka = pb
		}
		eventsMap[int(idVal)] = ev
		return driver.RowsAffected(1), nil
	}

	if strings.Contains(qLower, `update "orders"`) {
		setMap, _, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}
		targetIDs := extractWhereIntIDs(query, args)
		ordersMap := c.activeOrders()
		var affected int64
		for oid, ord := range ordersMap {
			if len(targetIDs) > 0 && !targetIDs[oid] {
				continue
			}
			if st, ok := setMap["status"].(string); ok {
				ord.status = st
			}
			if tm, ok := setMap["updated_at"].(time.Time); ok {
				ord.updatedAt = tm
			}
			ordersMap[oid] = ord
			affected++
		}
		return driver.RowsAffected(affected), nil
	}

	if strings.Contains(qLower, `update "tickets"`) {
		setMap, _, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}
		targetIDs := extractWhereIntIDs(query, args)
		tks := c.activeTickets()
		filterByOrderItems := strings.Contains(qLower, "order_item_id in")
		var affected int64
		for i := range tks {
			match := false
			if filterByOrderItems {
				match = targetIDs[tks[i].orderItemID]
			} else if len(targetIDs) == 0 || targetIDs[tks[i].id] {
				match = true
			}
			if !match {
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
		c.setActiveTickets(tks)
		return driver.RowsAffected(affected), nil
	}

	if strings.Contains(qLower, `update "refunds"`) {
		setMap, _, err := extractUpdateClauseValues(query, args)
		if err != nil {
			return nil, err
		}
		targetIDs := extractWhereIntIDs(query, args)
		refundsMap := c.activeRefunds()
		var affected int64
		for rid, rf := range refundsMap {
			if len(targetIDs) > 0 && !targetIDs[rid] {
				continue
			}
			for col, val := range setMap {
				switch col {
				case "status":
					if s, ok := val.(string); ok {
						rf.status = s
					}
				case "midtrans_refund_id":
					rf.midtransRefundID = driverValStringPtr(val)
				case "manual_reference":
					rf.manualReference = driverValStringPtr(val)
				case "failure_reason":
					rf.failureReason = driverValStringPtr(val)
				case "processed_by":
					rf.processedBy = driverValIntPtr(val)
				case "processed_at":
					rf.processedAt = driverValTimePtr(val)
				case "updated_at":
					if tm, ok := val.(time.Time); ok {
						rf.updatedAt = tm
					}
				}
			}
			refundsMap[rid] = rf
			affected++
		}
		return driver.RowsAffected(affected), nil
	}

	return driver.RowsAffected(1), nil
}

func (c *stubRefundConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)

	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `insert into "refunds"`) {
		cols := parseInsertColumnList(query)
		if len(cols) == 0 || len(args) < len(cols) {
			return nil, fmt.Errorf("insert refunds mismatch")
		}
		var rf stubRefundDBRow
		for idx, col := range cols {
			val := args[idx].Value
			switch col {
			case "order_id":
				rf.orderID = driverValInt64(val)
			case "payment_id":
				rf.paymentID = driverValInt64(val)
			case "event_id":
				rf.eventID = int(driverValInt64(val))
			case "requested_by":
				rf.requestedBy = driverValIntPtr(val)
			case "processed_by":
				rf.processedBy = driverValIntPtr(val)
			case "refund_type":
				rf.refundType, _ = val.(string)
			case "refund_channel":
				rf.refundChannel, _ = val.(string)
			case "refund_key":
				rf.refundKey, _ = val.(string)
			case "midtrans_refund_id":
				rf.midtransRefundID = driverValStringPtr(val)
			case "ticket_amount":
				rf.ticketAmount = driverValInt64(val)
			case "admin_fee_amount":
				rf.adminFeeAmount = driverValInt64(val)
			case "late_settlement_amount":
				rf.lateSettlementAmount = driverValInt64(val)
			case "total_refund_amount":
				rf.totalRefundAmount = driverValInt64(val)
			case "status":
				rf.status, _ = val.(string)
			case "reason":
				rf.reason = driverValStringPtr(val)
			case "manual_reference":
				rf.manualReference = driverValStringPtr(val)
			case "failure_reason":
				rf.failureReason = driverValStringPtr(val)
			case "requested_at":
				if tm, ok := val.(time.Time); ok {
					rf.requestedAt = tm
				}
			case "processed_at":
				rf.processedAt = driverValTimePtr(val)
			case "created_at":
				if tm, ok := val.(time.Time); ok {
					rf.createdAt = tm
				}
			case "updated_at":
				if tm, ok := val.(time.Time); ok {
					rf.updatedAt = tm
				}
			}
		}

		rfMap := c.activeRefunds()
		for _, ex := range rfMap {
			if ex.refundKey == rf.refundKey {
				return nil, errors.New(`duplicate key value violates unique constraint "refunds_refund_key_unique"`)
			}
		}
		if c.tx != nil {
			rf.id = c.tx.nextRefundID
			c.tx.nextRefundID++
			c.tx.refunds[rf.id] = rf
		} else {
			rf.id = c.state.nextRefundID
			c.state.nextRefundID++
			c.state.refunds[rf.id] = rf
		}
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{rf.id}}}, nil
	}

	if strings.Contains(qLower, `insert into "refund_items"`) {
		cols := parseInsertColumnList(query)
		if len(cols) == 0 || len(args)%len(cols) != 0 {
			return nil, fmt.Errorf("insert refund_items mismatch")
		}
		numRows := len(args) / len(cols)
		ret := make([][]driver.Value, 0, numRows)
		for r := 0; r < numRows; r++ {
			rowArgs := args[r*len(cols) : (r+1)*len(cols)]
			var item models.RefundItem
			for idx, col := range cols {
				val := rowArgs[idx].Value
				switch col {
				case "refund_id":
					item.RefundID = driverValInt64(val)
				case "ticket_id":
					item.TicketID = driverValInt64(val)
				case "ticket_amount":
					item.TicketAmount = models.Rupiah(driverValInt64(val))
				case "admin_fee_amount":
					item.AdminFeeAmount = models.Rupiah(driverValInt64(val))
				case "total_refund_amount":
					item.TotalRefundAmount = models.Rupiah(driverValInt64(val))
				case "status":
					item.Status, _ = val.(string)
				}
			}
			if c.tx != nil {
				item.ID = c.tx.nextItemID
				c.tx.nextItemID++
				c.tx.refundItems = append(c.tx.refundItems, item)
			} else {
				item.ID = c.state.nextItemID
				c.state.nextItemID++
				c.state.refundItems = append(c.state.refundItems, item)
			}
			ret = append(ret, []driver.Value{item.ID})
		}
		return &stubGenericRows{cols: []string{"id"}, rows: ret}, nil
	}

	if strings.Contains(qLower, `from "events"`) {
		var rows [][]driver.Value
		if len(args) >= 1 {
			id := int(driverValInt64(args[0].Value))
			if ev, ok := c.activeEvents()[id]; ok {
				rows = append(rows, []driver.Value{
					int64(ev.id), ev.namaKonser, ev.status, ev.penjualanDibuka, int64(ev.organizerID), int64(ev.categoryID), time.Now(), time.Now(),
				})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "status", "penjualan_dibuka", "organizer_id", "category_id", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "organizer_members"`) {
		var uID, oID int
		if len(args) >= 2 {
			uID = int(driverValInt64(args[0].Value))
			oID = int(driverValInt64(args[1].Value))
		}
		var rows [][]driver.Value
		for _, m := range c.state.members {
			if m.userID == uID && m.organizerID == oID {
				rows = append(rows, []driver.Value{
					int64(m.id), int64(m.organizerID), int64(m.userID), m.role, m.status, time.Now(), time.Now(),
				})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "organizer_id", "user_id", "role", "status", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "organizers"`) {
		var oID int
		if len(args) >= 1 {
			oID = int(driverValInt64(args[0].Value))
		}
		var rows [][]driver.Value
		for _, m := range c.state.members {
			if m.organizerID == oID {
				rows = append(rows, []driver.Value{int64(m.organizerID), m.orgName, m.orgStatus})
				break
			}
		}
		return &stubGenericRows{cols: []string{"id", "nama_organizer", "status"}, rows: rows}, nil
	}

	if strings.Contains(qLower, `from "order_items"`) {
		if strings.Contains(qLower, "distinct") && strings.Contains(qLower, "event_tickets.event_id =") && len(args) >= 1 {
			targetEvID := int(driverValInt64(args[0].Value))
			seen := make(map[int64]bool)
			var rows [][]driver.Value
			for _, it := range c.state.orderItems {
				if c.state.eventTickets[it.eventTicketID] == targetEvID && !seen[it.orderID] {
					seen[it.orderID] = true
					rows = append(rows, []driver.Value{it.orderID})
				}
			}
			return &stubGenericRows{cols: []string{"order_id"}, rows: rows}, nil
		}

		orderIDs := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok {
				orderIDs[id] = true
			}
		}
		var rows [][]driver.Value
		for _, it := range c.state.orderItems {
			if len(orderIDs) > 0 && !orderIDs[it.orderID] {
				continue
			}
			rows = append(rows, []driver.Value{
				it.id, it.orderID, it.eventTicketID, it.namaTiket, it.harga, int64(it.quantity), it.subtotal, it.createdAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "event_ticket_id", "nama_tiket", "harga", "quantity", "subtotal", "created_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "orders"`) {
		orderIDs := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok {
				orderIDs[id] = true
			}
		}
		ordersMap := c.activeOrders()
		var rows [][]driver.Value
		for oid := int64(1); oid < 1000; oid++ {
			ord, ok := ordersMap[oid]
			if !ok {
				continue
			}
			if len(orderIDs) > 0 && !orderIDs[oid] {
				continue
			}
			rows = append(rows, []driver.Value{
				ord.id, ord.kodeOrder, int64PtrDriverVal(ord.userID), ord.namaPemesan, ord.emailPemesan, ord.noHP,
				ord.subtotal, ord.adminFee, ord.totalHarga, ord.status, ord.salesChannel,
				int64PtrDriverVal(ord.createdBy), timePtrDriverVal(ord.expiredAt), timePtrDriverVal(ord.paidAt), ord.createdAt, ord.updatedAt,
			})
		}
		return &stubGenericRows{
			cols: []string{
				"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp",
				"subtotal", "admin_fee", "total_harga", "status", "sales_channel",
				"created_by", "expired_at", "paid_at", "created_at", "updated_at",
			},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "tickets"`) {
		itemIDs := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok {
				itemIDs[id] = true
			}
		}
		var rows [][]driver.Value
		for _, tk := range c.activeTickets() {
			if len(itemIDs) > 0 && !itemIDs[tk.orderItemID] {
				continue
			}
			rows = append(rows, []driver.Value{
				tk.id, tk.orderItemID, tk.kodeTiket, tk.qrToken, tk.status,
				timePtrDriverVal(tk.issuedAt), timePtrDriverVal(tk.usedAt),
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_item_id", "kode_tiket", "qr_token", "status", "issued_at", "used_at"},
			rows: rows,
		}, nil
	}

	if strings.Contains(qLower, `from "payments"`) {
		filterIDs := make(map[int64]bool)
		for _, a := range args {
			if id, ok := a.Value.(int64); ok {
				filterIDs[id] = true
			}
		}
		byID := strings.Contains(qLower, "where id =")
		paymentsMap := c.activePayments()
		var rows [][]driver.Value
		for _, p := range paymentsMap {
			if byID {
				if len(filterIDs) > 0 && !filterIDs[p.id] {
					continue
				}
			} else if len(filterIDs) > 0 && !filterIDs[p.orderID] {
				continue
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

	if strings.Contains(qLower, `from "refunds"`) {
		refundMap := c.activeRefunds()
		var rows [][]driver.Value
		for _, rf := range refundMap {
			if strings.Contains(qLower, "refund_key in") {
				matched := false
				for _, a := range args {
					if key, ok := a.Value.(string); ok && key == rf.refundKey {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			} else if strings.Contains(qLower, "event_id =") && len(args) >= 1 {
				if int(driverValInt64(args[0].Value)) != rf.eventID {
					continue
				}
			} else if strings.Contains(qLower, "where id =") && len(args) >= 1 {
				if driverValInt64(args[0].Value) != rf.id {
					continue
				}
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

	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubRefundDB(t *testing.T, state *stubRefundDBState) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("stub-refund-%d", stubRefundDriverCounter.Add(1))
	sql.Register(dsn, &stubRefundDriver{state: state})
	sqlDB, err := sql.Open(dsn, "")
	if err != nil {
		t.Fatalf("failed opening stub refund sql DB: %v", err)
	}
	gormDB, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("failed opening stub refund gorm DB: %v", err)
	}
	config.DB = gormDB
	t.Cleanup(func() { _ = sqlDB.Close() })
	return gormDB
}

func newRefundApp(userID int, role string) *fiber.App {
	app := fiber.New()
	if role != "" {
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", role)
			return c.Next()
		})
	}
	app.Post("/api/events/:id/cancel", CancelEventAndRefund)
	app.Get("/api/events/:id/refunds", GetEventRefunds)
	app.Post("/api/refunds/:id/process", ProcessRefund)
	return app
}

func TestEventCancelAndRefund_AuthorizationAndValidation(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected and AdminOrOrganizer reject unauthenticated and customer access", func(t *testing.T) {
		app := fiber.New()
		app.Post("/api/events/:id/cancel", middleware.Protected, middleware.AdminOrOrganizer, CancelEventAndRefund)
		app.Get("/api/events/:id/refunds", middleware.Protected, middleware.AdminOrOrganizer, GetEventRefunds)
		app.Post("/api/refunds/:id/process", middleware.Protected, middleware.AdminOrOrganizer, ProcessRefund)

		for _, tc := range []struct{ method, path string }{
			{http.MethodPost, "/api/events/1/cancel"},
			{http.MethodGet, "/api/events/1/refunds"},
			{http.MethodPost, "/api/refunds/1/process"},
		} {
			resp, _ := app.Test(httptest.NewRequest(tc.method, tc.path, nil))
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("%s %s without auth = %d, expected 401", tc.method, tc.path, resp.StatusCode)
			}
		}

		custApp := fiber.New()
		custApp.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 9)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		custApp.Post("/api/events/:id/cancel", middleware.AdminOrOrganizer, CancelEventAndRefund)
		custApp.Get("/api/events/:id/refunds", middleware.AdminOrOrganizer, GetEventRefunds)
		custApp.Post("/api/refunds/:id/process", middleware.AdminOrOrganizer, ProcessRefund)

		for _, tc := range []struct{ method, path string }{
			{http.MethodPost, "/api/events/1/cancel"},
			{http.MethodGet, "/api/events/1/refunds"},
			{http.MethodPost, "/api/refunds/1/process"},
		} {
			resp, _ := custApp.Test(httptest.NewRequest(tc.method, tc.path, nil))
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("customer %s %s = %d, expected 403", tc.method, tc.path, resp.StatusCode)
			}
		}
	})

	t.Run("non-member or ticketing organizer is forbidden while owner and admin are allowed, and completed event returns 409", func(t *testing.T) {
		state := newStubRefundDBState()
		state.events[1] = stubRefundEventRow{id: 1, namaKonser: "Konser Active", status: "upcoming", penjualanDibuka: true, organizerID: 10, categoryID: 1}
		state.events[2] = stubRefundEventRow{id: 2, namaKonser: "Konser Selesai", status: "completed", penjualanDibuka: false, organizerID: 10, categoryID: 1}
		state.members = []stubOrgMemberRow{
			{id: 1, organizerID: 10, userID: 101, role: "owner", status: "active", orgName: "Promoter A", orgStatus: "active"},
			{id: 2, organizerID: 10, userID: 102, role: "ticketing", status: "active", orgName: "Promoter A", orgStatus: "active"},
		}
		setupStubRefundDB(t, state)

		ticketingApp := newRefundApp(102, "organizer")
		respTicket, _ := ticketingApp.Test(httptest.NewRequest(http.MethodPost, "/api/events/1/cancel", nil))
		if respTicket.StatusCode != fiber.StatusForbidden {
			t.Errorf("ticketing role cancel status = %d, expected 403", respTicket.StatusCode)
		}

		outsiderApp := newRefundApp(999, "organizer")
		respOutsider, _ := outsiderApp.Test(httptest.NewRequest(http.MethodGet, "/api/events/1/refunds", nil))
		if respOutsider.StatusCode != fiber.StatusForbidden {
			t.Errorf("outsider organizer get refunds = %d, expected 403", respOutsider.StatusCode)
		}

		ownerApp := newRefundApp(101, "organizer")
		respCompleted, _ := ownerApp.Test(httptest.NewRequest(http.MethodPost, "/api/events/2/cancel", nil))
		if respCompleted.StatusCode != fiber.StatusConflict {
			t.Errorf("completed event cancel status = %d, expected 409", respCompleted.StatusCode)
		}
	})
}

func TestEventCancelAndRefund_EndToEndIdempotentAndMidtrans(t *testing.T) {
	savedDB := config.DB
	savedLoadCfg := loadMidtransConfigFunc
	defer func() {
		config.DB = savedDB
		loadMidtransConfigFunc = savedLoadCfg
	}()

	now := time.Now().UTC()
	paidAt := now.Add(-2 * time.Hour)
	exp := now.Add(15 * time.Minute)
	midOrder1 := "FTX-MID-ORDER-1"
	uid1 := int64(10)

	seedMixedEventState := func() *stubRefundDBState {
		st := newStubRefundDBState()
		st.events[7] = stubRefundEventRow{id: 7, namaKonser: "Konser Refund Test", status: "upcoming", penjualanDibuka: true, organizerID: 10, categoryID: 1}
		st.members = []stubOrgMemberRow{
			{id: 1, organizerID: 10, userID: 101, role: "owner", status: "active", orgName: "Promoter A", orgStatus: "active"},
		}
		st.eventTickets[50] = 7
		st.orders[1] = stubPayOrderRow{
			id: 1, kodeOrder: "FTX-ORD-001", userID: &uid1, namaPemesan: "Andi", emailPemesan: "andi@example.com", noHP: "0811111111",
			subtotal: 300000, adminFee: 15000, totalHarga: 315000, status: "paid", salesChannel: "online", expiredAt: &exp, paidAt: &paidAt, createdAt: now, updatedAt: now,
		}
		st.orders[2] = stubPayOrderRow{
			id: 2, kodeOrder: "FTX-ORD-002", namaPemesan: "Kasir Buyer", emailPemesan: "cash@example.com", noHP: "0822222222",
			subtotal: 150000, adminFee: 0, totalHarga: 150000, status: "paid", salesChannel: "offline", paidAt: &paidAt, createdAt: now, updatedAt: now,
		}
		st.orders[3] = stubPayOrderRow{
			id: 3, kodeOrder: "FTX-ORD-003", userID: &uid1, namaPemesan: "Pending Buyer", emailPemesan: "pend@example.com", noHP: "0833333333",
			subtotal: 150000, adminFee: 7500, totalHarga: 157500, status: "pending", salesChannel: "online", expiredAt: &exp, createdAt: now, updatedAt: now,
		}
		st.orderItems = []stubPayOrderItemRow{
			{id: 101, orderID: 1, eventTicketID: 50, namaTiket: "VIP", harga: 150000, quantity: 2, subtotal: 300000, createdAt: now},
			{id: 102, orderID: 2, eventTicketID: 50, namaTiket: "VIP", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
			{id: 103, orderID: 3, eventTicketID: 50, namaTiket: "VIP", harga: 150000, quantity: 1, subtotal: 150000, createdAt: now},
		}
		st.payments[11] = stubPayPaymentRow{
			id: 11, orderID: 1, metodePembayaran: "midtrans", jumlahBayar: 315000, status: "verified", midtransOrderID: &midOrder1, createdAt: now, updatedAt: now,
		}
		st.payments[12] = stubPayPaymentRow{
			id: 12, orderID: 2, metodePembayaran: "cash", jumlahBayar: 150000, status: "verified", createdAt: now, updatedAt: now,
		}
		st.tickets = []stubWebhookTicketRow{
			{id: 901, orderItemID: 101, kodeTiket: "TIX-1", qrToken: "550e8400-e29b-41d4-a716-446655440001", status: "valid", issuedAt: &paidAt},
			{id: 902, orderItemID: 101, kodeTiket: "TIX-2", qrToken: "550e8400-e29b-41d4-a716-446655440002", status: "valid", issuedAt: &paidAt},
			{id: 903, orderItemID: 102, kodeTiket: "TIX-3", qrToken: "550e8400-e29b-41d4-a716-446655440003", status: "valid", issuedAt: &paidAt},
		}
		return st
	}

	t.Run("happy path cancels event, orders, tickets, processes Midtrans refund, leaves offline pending, and is idempotent", func(t *testing.T) {
		state := seedMixedEventState()
		setupStubRefundDB(t, state)

		var midtransCallCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			midtransCallCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status_code":"200","status_message":"Success, refund is created","order_id":"FTX-MID-ORDER-1","refund_chargeback_id":"123456","refund_key":"evt-7-ord-1-cancel","refund_amount":"315000.00","transaction_status":"refund"}`))
		}))
		defer srv.Close()

		loadMidtransConfigFunc = func() (*config.MidtransConfig, error) {
			return &config.MidtransConfig{
				Environment:        config.MidtransEnvironmentSandbox,
				ServerKey:          "SB-Mid-server-SECRETKEY",
				ClientKey:          "SB-Mid-client-KEY",
				SignatureSecretKey: "sig-secret",
				CoreAPIBaseURL:     srv.URL,
				HTTPClient:         srv.Client(),
			}, nil
		}

		app := newRefundApp(101, "organizer")
		req1 := httptest.NewRequest(http.MethodPost, "/api/events/7/cancel", strings.NewReader(`{"reason":"Cuaca ekstrem di lokasi"}`))
		req1.Header.Set("Content-Type", "application/json")
		resp1, _ := app.Test(req1)
		b1, _ := io.ReadAll(resp1.Body)
		if resp1.StatusCode != fiber.StatusOK {
			t.Fatalf("cancel 1 status = %d, body = %s", resp1.StatusCode, string(b1))
		}

		var res1 cancelEventResponse
		if err := json.Unmarshal(b1, &res1); err != nil {
			t.Fatalf("unmarshal cancel response error: %v", err)
		}
		if res1.Data.EventStatus != "cancelled" || res1.Data.PenjualanDibuka {
			t.Errorf("expected event cancelled & closed, got %+v", res1.Data)
		}
		if res1.Data.CancelledOrders != 2 || res1.Data.CancelledTickets != 3 || res1.Data.RefundsCreated != 2 {
			t.Errorf("unexpected cancel counts: %+v", res1.Data)
		}
		if res1.Data.MidtransSucceeded != 1 || res1.Data.MidtransFailed != 0 || res1.Data.OfflinePending != 1 {
			t.Errorf("unexpected channel breakdown: %+v", res1.Data)
		}
		if state.orders[3].status != "cancelled" {
			t.Errorf("pending order 3 must also be cancelled, got %q", state.orders[3].status)
		}
		for _, tk := range state.tickets {
			if tk.status != "cancelled" {
				t.Errorf("ticket %d status = %q, expected cancelled", tk.id, tk.status)
			}
		}
		if len(state.refundItems) != 3 {
			t.Errorf("expected 3 refund_items, got %d", len(state.refundItems))
		}
		var itemSum models.Rupiah
		for _, ri := range state.refundItems {
			itemSum += ri.TotalRefundAmount
		}
		if itemSum != models.Rupiah(315000+150000) {
			t.Errorf("sum of refund_items total_refund_amount = %d, expected 465000", itemSum)
		}

		// Idempotency: second cancel call does not duplicate refunds or hit Midtrans again
		req2 := httptest.NewRequest(http.MethodPost, "/api/events/7/cancel", strings.NewReader(`{"reason":"Ulang"}`))
		req2.Header.Set("Content-Type", "application/json")
		resp2, _ := app.Test(req2)
		if resp2.StatusCode != fiber.StatusOK {
			t.Fatalf("second cancel status = %d, expected 200", resp2.StatusCode)
		}
		var res2 cancelEventResponse
		b2, _ := io.ReadAll(resp2.Body)
		_ = json.Unmarshal(b2, &res2)
		if res2.Data.RefundsCreated != 0 || res2.Data.Summary.TotalRefunds != 2 || midtransCallCount.Load() != 1 {
			t.Errorf("idempotency broken: created=%d total=%d midtransCalls=%d", res2.Data.RefundsCreated, res2.Data.Summary.TotalRefunds, midtransCallCount.Load())
		}

		// Offline refund resolve without manual_reference fails 400, with manual_reference succeeds 200
		var offlineRefundID int64
		for _, rf := range res1.Data.Refunds {
			if rf.RefundChannel == "offline_cash" {
				offlineRefundID = rf.ID
				break
			}
		}
		respNoRef, _ := app.Test(httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/refunds/%d/process", offlineRefundID), nil))
		if respNoRef.StatusCode != fiber.StatusBadRequest {
			t.Errorf("offline resolve without manual_reference = %d, expected 400", respNoRef.StatusCode)
		}
		reqRef := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/refunds/%d/process", offlineRefundID), strings.NewReader(`{"manual_reference":"KWITANSI-CASH-002"}`))
		reqRef.Header.Set("Content-Type", "application/json")
		respRef, _ := app.Test(reqRef)
		if respRef.StatusCode != fiber.StatusOK {
			bRef, _ := io.ReadAll(respRef.Body)
			t.Fatalf("offline manual resolve = %d, body = %s", respRef.StatusCode, string(bRef))
		}
		var resRef processRefundResponse
		bRef, _ := io.ReadAll(respRef.Body)
		_ = json.Unmarshal(bRef, &resRef)
		if resRef.Data == nil || resRef.Data.Status != "succeeded" || resRef.Data.ManualReference == nil || *resRef.Data.ManualReference != "KWITANSI-CASH-002" {
			t.Errorf("unexpected manual resolve response: %+v", resRef.Data)
		}

		// Duplicate manual resolve -> 409 Conflict
		reqDupRef := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/refunds/%d/process", offlineRefundID), strings.NewReader(`{"manual_reference":"KWITANSI-DUPLICATE"}`))
		reqDupRef.Header.Set("Content-Type", "application/json")
		respDupRef, _ := app.Test(reqDupRef)
		if respDupRef.StatusCode != fiber.StatusConflict {
			t.Errorf("duplicate manual resolve = %d, expected 409", respDupRef.StatusCode)
		}

		// GET /api/events/7/refunds?status=succeeded
		respList, _ := app.Test(httptest.NewRequest(http.MethodGet, "/api/events/7/refunds?status=succeeded", nil))
		bList, _ := io.ReadAll(respList.Body)
		var listRes eventRefundListResponse
		_ = json.Unmarshal(bList, &listRes)
		if listRes.Summary.TotalRefunds != 2 || listRes.Summary.SucceededCount != 2 || listRes.Summary.OutstandingAmount != 0 || len(listRes.Data) != 2 {
			t.Errorf("unexpected GET refunds summary/list: summary=%+v len=%d", listRes.Summary, len(listRes.Data))
		}
	})

	t.Run("Midtrans failure records redacted reason and supports timeout reconciliation via GetTransactionStatus plus manual fallback", func(t *testing.T) {
		state := seedMixedEventState()
		setupStubRefundDB(t, state)

		mode := "reject412"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/refund") {
				switch mode {
				case "reject412":
					w.WriteHeader(http.StatusPreconditionFailed)
					_, _ = w.Write([]byte(`{"status_code":"412","status_message":"Merchant cannot modify transaction SB-Mid-server-SECRETKEY"}`))
				case "timeout":
					time.Sleep(150 * time.Millisecond)
				}
				return
			}
			if strings.HasSuffix(r.URL.Path, "/status") {
				_, _ = w.Write([]byte(`{"status_code":"200","order_id":"FTX-MID-ORDER-1","transaction_status":"refund","refund_amount":"315000.00","refunds":[{"refund_chargeback_id":"rf-reconciled-99","refund_key":"evt-7-ord-1-cancel","refund_amount":"315000.00"}]}`))
			}
		}))
		defer srv.Close()

		loadMidtransConfigFunc = func() (*config.MidtransConfig, error) {
			return &config.MidtransConfig{
				Environment:        config.MidtransEnvironmentSandbox,
				ServerKey:          "SB-Mid-server-SECRETKEY",
				ClientKey:          "SB-Mid-client-KEY",
				SignatureSecretKey: "sig-secret",
				CoreAPIBaseURL:     srv.URL,
				HTTPClient:         &http.Client{Timeout: 60 * time.Millisecond},
			}, nil
		}

		app := newRefundApp(101, "organizer")
		reqCancel := httptest.NewRequest(http.MethodPost, "/api/events/7/cancel", strings.NewReader(`{"reason":"Teknis"}`))
		reqCancel.Header.Set("Content-Type", "application/json")
		respCancel, _ := app.Test(reqCancel)
		bCancel, _ := io.ReadAll(respCancel.Body)
		var cancelRes cancelEventResponse
		_ = json.Unmarshal(bCancel, &cancelRes)
		if cancelRes.Data.MidtransFailed != 1 {
			t.Fatalf("expected 1 midtrans failed, got %+v", cancelRes.Data)
		}

		var midRefundID int64
		for _, rf := range cancelRes.Data.Refunds {
			if rf.RefundChannel == "midtrans" {
				midRefundID = rf.ID
				if rf.Status != "failed" || rf.FailureReason == nil || strings.Contains(*rf.FailureReason, "SECRETKEY") {
					t.Errorf("expected failed status with redacted failure_reason, got status=%q reason=%v", rf.Status, rf.FailureReason)
				}
			}
		}

		// Retry during POST /refund timeout -> GetTransactionStatus reconciles to succeeded
		mode = "timeout"
		respReconcile, _ := app.Test(httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/refunds/%d/process", midRefundID), nil))
		bRec, _ := io.ReadAll(respReconcile.Body)
		if respReconcile.StatusCode != fiber.StatusOK {
			t.Fatalf("reconcile status = %d, body = %s", respReconcile.StatusCode, string(bRec))
		}
		var recRes processRefundResponse
		_ = json.Unmarshal(bRec, &recRes)
		if recRes.Data == nil || recRes.Data.Status != "succeeded" || recRes.Data.MidtransRefundID == nil || *recRes.Data.MidtransRefundID != "rf-reconciled-99" {
			t.Errorf("expected timeout reconciliation to succeed with rf-reconciled-99, got %+v", recRes.Data)
		}

		// Also verify manual fallback directly clears failure_reason on a failed Midtrans refund
		rfFail := state.refunds[midRefundID]
		failMsg := "Sandbox channel does not support refund"
		rfFail.status = "failed"
		rfFail.failureReason = &failMsg
		rfFail.midtransRefundID = nil
		rfFail.processedAt = nil
		state.refunds[midRefundID] = rfFail

		reqFallback := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/refunds/%d/process", midRefundID), strings.NewReader(`{"manual_reference":"TRF-BCA-FALLBACK-01"}`))
		reqFallback.Header.Set("Content-Type", "application/json")
		respFallback, _ := app.Test(reqFallback)
		bFallback, _ := io.ReadAll(respFallback.Body)
		var fallbackRes processRefundResponse
		_ = json.Unmarshal(bFallback, &fallbackRes)
		if respFallback.StatusCode != fiber.StatusOK || fallbackRes.Data == nil ||
			fallbackRes.Data.Status != "succeeded" || fallbackRes.Data.FailureReason != nil ||
			fallbackRes.Data.ManualReference == nil || *fallbackRes.Data.ManualReference != "TRF-BCA-FALLBACK-01" {
			t.Errorf("expected manual fallback on failed Midtrans refund to succeed & clear failure_reason, got %+v", fallbackRes.Data)
		}
	})
}
