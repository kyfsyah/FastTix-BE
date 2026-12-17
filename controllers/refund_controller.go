package controllers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	refundNowFunc        = func() time.Time { return time.Now().UTC() }
	refundTimeoutContext = func(parent context.Context) (context.Context, context.CancelFunc) {
		if parent == nil {
			parent = context.Background()
		}
		return context.WithTimeout(parent, 15*time.Second)
	}
	refundProcessLockMap sync.Map // map[int64]*sync.Mutex

	errCancelEventNotFound       = errors.New("event tidak ditemukan")
	errCancelEventAlreadyEnded   = errors.New("event yang sudah completed tidak dapat dibatalkan")
	errCancelPaidOrderNoPayment  = errors.New("order berstatus paid tidak memiliki data pembayaran yang valid")
	errRefundNotFound            = errors.New("data refund tidak ditemukan")
	errRefundInvalidState        = errors.New("status refund tidak valid untuk diproses")
	errRefundManualRefRequired   = errors.New("manual_reference wajib diisi untuk refund channel offline")
	errRefundAlreadySucceeded    = errors.New("refund sudah berstatus succeeded")
	errRefundMissingMidtransID   = errors.New("data pembayaran tidak memiliki midtrans_order_id")
	errRefundAlreadyProcessing   = errors.New("refund sedang diproses bersamaan")
)

func acquireRefundProcessLock(refundID int64) func() {
	lockIface, _ := refundProcessLockMap.LoadOrStore(refundID, &sync.Mutex{})
	mu := lockIface.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

type cancelEventRequest struct {
	Reason             string `json:"reason"`
	AutoProcessMidtrans *bool  `json:"auto_process_midtrans,omitempty"`
}

type processRefundRequest struct {
	ManualReference string `json:"manual_reference"`
}

type eventRefundSummaryDTO struct {
	TotalRefunds      int64         `json:"total_refunds"`
	PendingCount      int64         `json:"pending_count"`
	ProcessingCount   int64         `json:"processing_count"`
	SucceededCount    int64         `json:"succeeded_count"`
	FailedCount       int64         `json:"failed_count"`
	TotalRefundAmount models.Rupiah `json:"total_refund_amount"`
	SucceededAmount   models.Rupiah `json:"succeeded_amount"`
	OutstandingAmount models.Rupiah `json:"outstanding_amount"`
}

type eventRefundItemDTO struct {
	ID                   int64         `json:"id"`
	OrderID              int64         `json:"order_id"`
	KodeOrder            string        `json:"kode_order,omitempty"`
	NamaPemesan          string        `json:"nama_pemesan,omitempty"`
	EmailPemesan         string        `json:"email_pemesan,omitempty"`
	NoHP                 string        `json:"no_hp,omitempty"`
	PaymentID            int64         `json:"payment_id"`
	EventID              int           `json:"event_id"`
	RefundType           string        `json:"refund_type"`
	RefundChannel        string        `json:"refund_channel"`
	RefundKey            string        `json:"refund_key"`
	MidtransRefundID     *string       `json:"midtrans_refund_id,omitempty"`
	TicketAmount         models.Rupiah `json:"ticket_amount"`
	AdminFeeAmount       models.Rupiah `json:"admin_fee_amount"`
	LateSettlementAmount models.Rupiah `json:"late_settlement_amount"`
	TotalRefundAmount    models.Rupiah `json:"total_refund_amount"`
	Status               string        `json:"status"`
	Reason               *string       `json:"reason,omitempty"`
	ManualReference      *string       `json:"manual_reference,omitempty"`
	FailureReason        *string       `json:"failure_reason,omitempty"`
	RequestedBy          *int          `json:"requested_by,omitempty"`
	ProcessedBy          *int          `json:"processed_by,omitempty"`
	RequestedAt          time.Time     `json:"requested_at"`
	ProcessedAt          *time.Time    `json:"processed_at,omitempty"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

type cancelEventData struct {
	EventID           int                   `json:"event_id"`
	EventStatus       string                `json:"event_status"`
	PenjualanDibuka   bool                  `json:"penjualan_dibuka"`
	CancelledOrders   int                   `json:"cancelled_orders"`
	CancelledTickets  int                   `json:"cancelled_tickets"`
	RefundsCreated    int                   `json:"refunds_created"`
	MidtransSucceeded int                   `json:"midtrans_succeeded"`
	MidtransFailed    int                   `json:"midtrans_failed"`
	OfflinePending    int                   `json:"offline_pending"`
	Summary           eventRefundSummaryDTO `json:"summary"`
	Refunds           []eventRefundItemDTO  `json:"refunds"`
}

type cancelEventResponse struct {
	Message string          `json:"message"`
	Data    cancelEventData `json:"data"`
}

type eventRefundListResponse struct {
	Message string                `json:"message"`
	Summary eventRefundSummaryDTO `json:"summary"`
	Data    []eventRefundItemDTO  `json:"data"`
}

type processRefundResponse struct {
	Message string              `json:"message"`
	Data    *eventRefundItemDTO `json:"data,omitempty"`
}

func parsePositiveRefundIDParam(c *fiber.Ctx, name string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(c.Params(name)), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("Parameter %s tidak valid", name)
	}
	return id, nil
}

func truncateRefundText(raw string, maxRunes int) string {
	cleaned := strings.TrimSpace(raw)
	if maxRunes <= 0 || utf8.RuneCountInString(cleaned) <= maxRunes {
		return cleaned
	}
	runes := []rune(cleaned)
	return string(runes[:maxRunes])
}

func determineRefundChannel(order *models.Order, payment *models.Payment) string {
	salesChannel := strings.ToLower(strings.TrimSpace(order.SalesChannel))
	if salesChannel == "" {
		salesChannel = "online"
	}
	method := ""
	if payment != nil {
		method = strings.ToLower(strings.TrimSpace(payment.MetodePembayaran))
	}
	if salesChannel == "online" || method == "midtrans" {
		return "midtrans"
	}
	if method == "transfer" {
		return "offline_transfer"
	}
	return "offline_cash"
}

func selectOrderPaymentForRefund(payments []models.Payment) *models.Payment {
	for i := range payments {
		if strings.EqualFold(strings.TrimSpace(payments[i].Status), "verified") {
			return &payments[i]
		}
	}
	if len(payments) > 0 {
		return &payments[0]
	}
	return nil
}

func summarizeEventRefunds(refunds []models.Refund) eventRefundSummaryDTO {
	var summary eventRefundSummaryDTO
	for _, r := range refunds {
		summary.TotalRefunds++
		summary.TotalRefundAmount += r.TotalRefundAmount
		switch strings.ToLower(strings.TrimSpace(r.Status)) {
		case "pending":
			summary.PendingCount++
			summary.OutstandingAmount += r.TotalRefundAmount
		case "processing":
			summary.ProcessingCount++
			summary.OutstandingAmount += r.TotalRefundAmount
		case "succeeded":
			summary.SucceededCount++
			summary.SucceededAmount += r.TotalRefundAmount
		case "failed":
			summary.FailedCount++
			summary.OutstandingAmount += r.TotalRefundAmount
		default:
			summary.OutstandingAmount += r.TotalRefundAmount
		}
	}
	return summary
}

func buildEventRefundItemDTOs(db *gorm.DB, refunds []models.Refund) ([]eventRefundItemDTO, error) {
	result := make([]eventRefundItemDTO, 0, len(refunds))
	if len(refunds) == 0 {
		return result, nil
	}

	orderIDSet := make(map[int64]bool, len(refunds))
	orderIDs := make([]int64, 0, len(refunds))
	for _, r := range refunds {
		if r.OrderID > 0 && !orderIDSet[r.OrderID] {
			orderIDSet[r.OrderID] = true
			orderIDs = append(orderIDs, r.OrderID)
		}
	}

	ordersByID := make(map[int64]models.Order, len(orderIDs))
	if len(orderIDs) > 0 {
		var orders []models.Order
		if err := db.Select("id, kode_order, nama_pemesan, email_pemesan, no_hp").
			Where("id IN ?", orderIDs).
			Find(&orders).Error; err != nil {
			return nil, err
		}
		for _, ord := range orders {
			ordersByID[ord.ID] = ord
		}
	}

	for _, r := range refunds {
		dto := eventRefundItemDTO{
			ID:                   r.ID,
			OrderID:              r.OrderID,
			PaymentID:            r.PaymentID,
			EventID:              r.EventID,
			RefundType:           r.RefundType,
			RefundChannel:        r.RefundChannel,
			RefundKey:            r.RefundKey,
			MidtransRefundID:     r.MidtransRefundID,
			TicketAmount:         r.TicketAmount,
			AdminFeeAmount:       r.AdminFeeAmount,
			LateSettlementAmount: r.LateSettlementAmount,
			TotalRefundAmount:    r.TotalRefundAmount,
			Status:               r.Status,
			Reason:               r.Reason,
			ManualReference:      r.ManualReference,
			FailureReason:        r.FailureReason,
			RequestedBy:          r.RequestedBy,
			ProcessedBy:          r.ProcessedBy,
			RequestedAt:          r.RequestedAt,
			ProcessedAt:          r.ProcessedAt,
			UpdatedAt:            r.UpdatedAt,
		}
		if ord, ok := ordersByID[r.OrderID]; ok {
			dto.KodeOrder = ord.KodeOrder
			dto.NamaPemesan = ord.NamaPemesan
			dto.EmailPemesan = ord.EmailPemesan
			dto.NoHP = ord.NoHP
		}
		result = append(result, dto)
	}

	return result, nil
}

func findRefundInMidtransStatus(statusResp *config.MidtransTransactionStatusResponse, refundKey string) (bool, string) {
	if statusResp == nil {
		return false, ""
	}
	targetKey := strings.TrimSpace(refundKey)
	for _, item := range statusResp.Refunds {
		if targetKey != "" && strings.EqualFold(strings.TrimSpace(item.RefundKey), targetKey) {
			id := strings.TrimSpace(string(item.RefundChargebackID))
			if id == "" {
				id = strings.TrimSpace(string(item.RefundIDRaw))
			}
			return true, id
		}
	}
	trxStatus := strings.ToLower(strings.TrimSpace(statusResp.TransactionStatus))
	if (trxStatus == "refund" || trxStatus == "partial_refund") && len(statusResp.Refunds) == 0 {
		return true, ""
	}
	return false, ""
}

func markOrderAndTicketsCancelledInTx(tx *gorm.DB, orderID int64, nowUTC time.Time) error {
	if err := tx.Model(&models.Order{}).
		Where("id = ? AND LOWER(TRIM(status)) <> ?", orderID, "cancelled").
		Updates(map[string]interface{}{
			"status":     "cancelled",
			"updated_at": nowUTC,
		}).Error; err != nil {
		return err
	}

	var orderItems []models.OrderItem
	if err := tx.Select("id").
		Where("order_id = ?", orderID).
		Find(&orderItems).Error; err != nil {
		return err
	}
	if len(orderItems) > 0 {
		itemIDs := make([]int64, 0, len(orderItems))
		for _, it := range orderItems {
			itemIDs = append(itemIDs, it.ID)
		}
		if err := tx.Model(&models.Ticket{}).
			Where("order_item_id IN ? AND LOWER(TRIM(status)) <> ?", itemIDs, "cancelled").
			Updates(map[string]interface{}{
				"status":     "cancelled",
				"updated_at": nowUTC,
			}).Error; err != nil {
			return err
		}
	}
	return nil
}

func executeMidtransRefundForRecord(ctx context.Context, db *gorm.DB, refundID int64, actorID int) (*models.Refund, error) {
	unlock := acquireRefundProcessLock(refundID)
	defer unlock()

	var targetRefund models.Refund
	var midtransOrderID string
	var wasProcessing bool
	var alreadySucceeded bool

	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", refundID).
			First(&targetRefund).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errRefundNotFound
			}
			return err
		}

		statusLower := strings.ToLower(strings.TrimSpace(targetRefund.Status))
		if statusLower == "succeeded" {
			alreadySucceeded = true
			return nil
		}

		if strings.ToLower(strings.TrimSpace(targetRefund.RefundChannel)) != "midtrans" {
			return errRefundManualRefRequired
		}

		var payment models.Payment
		if err := tx.Where("id = ?", targetRefund.PaymentID).First(&payment).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errRefundMissingMidtransID
			}
			return err
		}
		if payment.MidtransOrderID == nil || strings.TrimSpace(*payment.MidtransOrderID) == "" {
			return errRefundMissingMidtransID
		}
		midtransOrderID = strings.TrimSpace(*payment.MidtransOrderID)

		if statusLower == "processing" {
			wasProcessing = true
			return nil
		}
		if statusLower != "pending" && statusLower != "failed" {
			return errRefundInvalidState
		}

		nowUTC := refundNowFunc()
		if err := tx.Model(&models.Refund{}).
			Where("id = ?", targetRefund.ID).
			Updates(map[string]interface{}{
				"status":         "processing",
				"failure_reason": nil,
				"processed_by":   actorID,
				"updated_at":     nowUTC,
			}).Error; err != nil {
			return err
		}
		targetRefund.Status = "processing"
		targetRefund.FailureReason = nil
		targetRefund.ProcessedBy = &actorID
		targetRefund.UpdatedAt = nowUTC
		return nil
	})
	if err != nil {
		return nil, err
	}
	if alreadySucceeded {
		return &targetRefund, nil
	}

	midtransCfg, cfgErr := loadMidtransConfigFunc()
	if cfgErr != nil {
		failReason := truncateRefundText(cfgErr.Error(), 500)
		nowUTC := refundNowFunc()
		if updateErr := persistRefundOutcome(db, targetRefund.ID, targetRefund.OrderID, actorID, false, "", &failReason, nowUTC, &targetRefund); updateErr != nil {
			return nil, updateErr
		}
		return &targetRefund, nil
	}

	// Apabila status sebelumnya processing (mis. retry setelah timeout), rekonsiliasi status ke Midtrans terlebih dahulu.
	if wasProcessing {
		statusCtx, cancelStatus := refundTimeoutContext(ctx)
		statusResp, statusErr := midtransCfg.GetTransactionStatus(statusCtx, midtransOrderID)
		cancelStatus()
		if statusErr == nil {
			if found, reconciledID := findRefundInMidtransStatus(statusResp, targetRefund.RefundKey); found {
				nowUTC := refundNowFunc()
				if updateErr := persistRefundOutcome(db, targetRefund.ID, targetRefund.OrderID, actorID, true, reconciledID, nil, nowUTC, &targetRefund); updateErr != nil {
					return nil, updateErr
				}
				return &targetRefund, nil
			}
		}
	}

	reasonStr := "Event dibatalkan oleh organizer"
	if targetRefund.Reason != nil && strings.TrimSpace(*targetRefund.Reason) != "" {
		reasonStr = truncateRefundText(*targetRefund.Reason, 200)
	}

	reqCtx, cancelReq := refundTimeoutContext(ctx)
	refundResp, refundErr := midtransCfg.RefundTransaction(reqCtx, midtransOrderID, config.MidtransRefundRequest{
		RefundKey: targetRefund.RefundKey,
		Amount:    int64(targetRefund.TotalRefundAmount),
		Reason:    reasonStr,
	})
	cancelReq()

	if refundErr == nil && refundResp != nil {
		nowUTC := refundNowFunc()
		if updateErr := persistRefundOutcome(db, targetRefund.ID, targetRefund.OrderID, actorID, true, refundResp.RefundID, nil, nowUTC, &targetRefund); updateErr != nil {
			return nil, updateErr
		}
		return &targetRefund, nil
	}

	// Jika timeout terjadi saat menghubungi Midtrans Core API refund, rekonsiliasi melalui GET /status sebelum menandai failed.
	if errors.Is(refundErr, config.ErrMidtransRequestTimeout) {
		reconcileCtx, cancelReconcile := refundTimeoutContext(ctx)
		statusResp, statusErr := midtransCfg.GetTransactionStatus(reconcileCtx, midtransOrderID)
		cancelReconcile()
		if statusErr == nil {
			if found, reconciledID := findRefundInMidtransStatus(statusResp, targetRefund.RefundKey); found {
				nowUTC := refundNowFunc()
				if updateErr := persistRefundOutcome(db, targetRefund.ID, targetRefund.OrderID, actorID, true, reconciledID, nil, nowUTC, &targetRefund); updateErr != nil {
					return nil, updateErr
				}
				return &targetRefund, nil
			}
		}
	}

	failMsg := "Gagal memproses refund melalui Midtrans Core API"
	if refundErr != nil {
		failMsg = truncateRefundText(refundErr.Error(), 500)
	}
	nowUTC := refundNowFunc()
	if updateErr := persistRefundOutcome(db, targetRefund.ID, targetRefund.OrderID, actorID, false, "", &failMsg, nowUTC, &targetRefund); updateErr != nil {
		return nil, updateErr
	}
	return &targetRefund, nil
}

func persistRefundOutcome(
	db *gorm.DB,
	refundID int64,
	orderID int64,
	actorID int,
	succeeded bool,
	midtransRefundID string,
	failureReason *string,
	nowUTC time.Time,
	out *models.Refund,
) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var locked models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", refundID).
			First(&locked).Error; err != nil {
			return err
		}

		if strings.EqualFold(strings.TrimSpace(locked.Status), "succeeded") {
			*out = locked
			return nil
		}

		updates := map[string]interface{}{
			"processed_by": actorID,
			"updated_at":   nowUTC,
		}
		if succeeded {
			updates["status"] = "succeeded"
			updates["failure_reason"] = nil
			updates["processed_at"] = nowUTC
			cleanMidID := strings.TrimSpace(midtransRefundID)
			if cleanMidID != "" {
				updates["midtrans_refund_id"] = cleanMidID
				locked.MidtransRefundID = &cleanMidID
			}
			locked.Status = "succeeded"
			locked.FailureReason = nil
			locked.ProcessedAt = &nowUTC
		} else {
			updates["status"] = "failed"
			if failureReason != nil {
				updates["failure_reason"] = *failureReason
				locked.FailureReason = failureReason
			}
			locked.Status = "failed"
		}

		if err := tx.Model(&models.Refund{}).Where("id = ?", refundID).Updates(updates).Error; err != nil {
			return err
		}
		if succeeded {
			if err := markOrderAndTicketsCancelledInTx(tx, orderID, nowUTC); err != nil {
				return err
			}
		}

		locked.ProcessedBy = &actorID
		locked.UpdatedAt = nowUTC
		*out = locked
		return nil
	})
}

func resolveRefundManualInTx(db *gorm.DB, refundID int64, actorID int, manualRef string) (*models.Refund, error) {
	var updated models.Refund
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", refundID).
			First(&updated).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errRefundNotFound
			}
			return err
		}

		if strings.EqualFold(strings.TrimSpace(updated.Status), "succeeded") {
			return errRefundAlreadySucceeded
		}

		nowUTC := refundNowFunc()
		updates := map[string]interface{}{
			"status":           "succeeded",
			"manual_reference": manualRef,
			"failure_reason":   nil,
			"processed_by":     actorID,
			"processed_at":     nowUTC,
			"updated_at":       nowUTC,
		}
		if err := tx.Model(&models.Refund{}).Where("id = ?", updated.ID).Updates(updates).Error; err != nil {
			return err
		}

		if err := markOrderAndTicketsCancelledInTx(tx, updated.OrderID, nowUTC); err != nil {
			return err
		}

		updated.Status = "succeeded"
		updated.ManualReference = &manualRef
		updated.FailureReason = nil
		updated.ProcessedBy = &actorID
		updated.ProcessedAt = &nowUTC
		updated.UpdatedAt = nowUTC
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// CancelEventAndRefund - POST /api/events/:id/cancel (Protected + AdminOrOrganizer)
// Membatalkan event secara atomik, menutup penjualan tiket, membatalkan order & tiket aktif,
// membuat record refund idempoten untuk seluruh order berstatus paid, dan memproses refund Midtrans di luar DB lock.
func CancelEventAndRefund(c *fiber.Ctx) error {
	eventID64, err := parsePositiveRefundIDParam(c, "id")
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID event tidak valid",
		})
	}
	eventID := int(eventID64)

	var req cancelEventRequest
	if len(c.Body()) > 0 {
		if err := c.BodyParser(&req); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Format payload pembatalan event tidak valid",
			})
		}
	}

	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "Event dibatalkan oleh organizer"
	}
	if utf8.RuneCountInString(reason) > 500 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Alasan pembatalan event maksimal 500 karakter",
		})
	}

	autoProcessMidtrans := true
	if req.AutoProcessMidtrans != nil {
		autoProcessMidtrans = *req.AutoProcessMidtrans
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	ctx := c.UserContext()
	if ctx == nil {
		ctx = context.Background()
	}
	db := config.DB.WithContext(ctx)

	var preEvent models.Event
	if err := db.First(&preEvent, eventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Event tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa data event",
		})
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, &preEvent, "owner", "admin", "event_manager"); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	actorID, _ := getAuthUser(c)

	var cancelledOrderIDs []int64
	var cancelledTicketCount int
	var createdRefundIDs []int64
	var newlyCreatedMidtransRefundIDs []int64
	var offlinePendingCount int

	err = db.Transaction(func(tx *gorm.DB) error {
		var lockedEvent models.Event
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", eventID).
			First(&lockedEvent).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errCancelEventNotFound
			}
			return err
		}

		if strings.EqualFold(strings.TrimSpace(lockedEvent.Status), "completed") {
			return errCancelEventAlreadyEnded
		}

		nowUTC := refundNowFunc()
		if !strings.EqualFold(strings.TrimSpace(lockedEvent.Status), "cancelled") || lockedEvent.PenjualanDibuka {
			if err := tx.Model(&models.Event{}).
				Where("id = ?", lockedEvent.ID).
				Updates(map[string]interface{}{
					"status":           "cancelled",
					"penjualan_dibuka": false,
					"updated_at":       nowUTC,
				}).Error; err != nil {
				return err
			}
		}

		// Ambil seluruh order_id yang terkait dengan event ini melalui order_items -> event_tickets.
		var rawOrderIDs []int64
		if err := tx.Table("order_items").
			Joins("JOIN event_tickets ON event_tickets.id = order_items.event_ticket_id").
			Where("event_tickets.event_id = ?", lockedEvent.ID).
			Distinct("order_items.order_id").
			Pluck("order_items.order_id", &rawOrderIDs).Error; err != nil {
			return err
		}

		if len(rawOrderIDs) == 0 {
			return nil
		}

		var lockedOrders []models.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id IN ?", rawOrderIDs).
			Order("id ASC").
			Find(&lockedOrders).Error; err != nil {
			return err
		}

		var paidOrderIDs []int64
		var pendingOrderIDs []int64
		paidOrdersByID := make(map[int64]models.Order)

		for _, ord := range lockedOrders {
			ordStatus := strings.ToLower(strings.TrimSpace(ord.Status))
			switch ordStatus {
			case "paid":
				paidOrderIDs = append(paidOrderIDs, ord.ID)
				paidOrdersByID[ord.ID] = ord
			case "pending":
				pendingOrderIDs = append(pendingOrderIDs, ord.ID)
			}
		}

		// Batalkan seluruh order pending (belum dibayar) tanpa membuat refund.
		if len(pendingOrderIDs) > 0 {
			if err := tx.Model(&models.Order{}).
				Where("id IN ? AND LOWER(TRIM(status)) = ?", pendingOrderIDs, "pending").
				Updates(map[string]interface{}{
					"status":     "cancelled",
					"updated_at": nowUTC,
				}).Error; err != nil {
				return err
			}
		}

		if len(paidOrderIDs) == 0 {
			return nil
		}

		// Muat seluruh order_items, tickets, payments, dan refunds existing untuk paid orders.
		var orderItems []models.OrderItem
		if err := tx.Where("order_id IN ?", paidOrderIDs).Order("id ASC").Find(&orderItems).Error; err != nil {
			return err
		}

		itemsByOrderID := make(map[int64][]models.OrderItem)
		orderIDByItemID := make(map[int64]int64)
		itemIDs := make([]int64, 0, len(orderItems))
		for _, item := range orderItems {
			itemsByOrderID[item.OrderID] = append(itemsByOrderID[item.OrderID], item)
			orderIDByItemID[item.ID] = item.OrderID
			itemIDs = append(itemIDs, item.ID)
		}

		var tickets []models.Ticket
		if len(itemIDs) > 0 {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("order_item_id IN ?", itemIDs).
				Order("id ASC").
				Find(&tickets).Error; err != nil {
				return err
			}
		}
		ticketsByOrderID := make(map[int64][]models.Ticket)
		for _, tk := range tickets {
			ordID := orderIDByItemID[tk.OrderItemID]
			ticketsByOrderID[ordID] = append(ticketsByOrderID[ordID], tk)
		}

		var payments []models.Payment
		if err := tx.Where("order_id IN ?", paidOrderIDs).
			Order("created_at DESC, id DESC").
			Find(&payments).Error; err != nil {
			return err
		}
		paymentsByOrderID := make(map[int64][]models.Payment)
		for _, p := range payments {
			paymentsByOrderID[p.OrderID] = append(paymentsByOrderID[p.OrderID], p)
		}

		refundKeys := make([]string, 0, len(paidOrderIDs))
		for _, oid := range paidOrderIDs {
			refundKeys = append(refundKeys, fmt.Sprintf("evt-%d-ord-%d-cancel", lockedEvent.ID, oid))
		}
		var existingRefunds []models.Refund
		if err := tx.Where("refund_key IN ?", refundKeys).Find(&existingRefunds).Error; err != nil {
			return err
		}
		existingRefundByKey := make(map[string]models.Refund, len(existingRefunds))
		for _, rf := range existingRefunds {
			existingRefundByKey[rf.RefundKey] = rf
		}

		for _, oid := range paidOrderIDs {
			ord := paidOrdersByID[oid]
			ordItems := itemsByOrderID[oid]
			ordTickets := ticketsByOrderID[oid]
			itemPriceByID := make(map[int64]models.Rupiah, len(ordItems))
			var computedSubtotal models.Rupiah
			for _, it := range ordItems {
				itemPriceByID[it.ID] = it.Harga
				computedSubtotal += it.Subtotal
			}

			// Batalkan order paid dan seluruh tiket yang terbit.
			if err := tx.Model(&models.Order{}).
				Where("id = ? AND LOWER(TRIM(status)) = ?", ord.ID, "paid").
				Updates(map[string]interface{}{
					"status":     "cancelled",
					"updated_at": nowUTC,
				}).Error; err != nil {
				return err
			}
			cancelledOrderIDs = append(cancelledOrderIDs, ord.ID)

			if len(ordTickets) > 0 {
				var tkIDsToCancel []int64
				for _, tk := range ordTickets {
					if !strings.EqualFold(strings.TrimSpace(tk.Status), "cancelled") {
						tkIDsToCancel = append(tkIDsToCancel, tk.ID)
					}
				}
				if len(tkIDsToCancel) > 0 {
					if err := tx.Model(&models.Ticket{}).
						Where("id IN ?", tkIDsToCancel).
						Updates(map[string]interface{}{
							"status":     "cancelled",
							"updated_at": nowUTC,
						}).Error; err != nil {
						return err
					}
					cancelledTicketCount += len(tkIDsToCancel)
				}
			}

			totalRefundAmount := ord.TotalHarga
			ticketAmount := ord.Subtotal
			if ticketAmount <= 0 {
				ticketAmount = computedSubtotal
			}
			adminFeeAmount := ord.AdminFee
			if totalRefundAmount <= 0 {
				// Order gratis tidak memerlukan refund dana.
				continue
			}

			refundKey := fmt.Sprintf("evt-%d-ord-%d-cancel", lockedEvent.ID, ord.ID)
			if _, exists := existingRefundByKey[refundKey]; exists {
				continue
			}

			selectedPayment := selectOrderPaymentForRefund(paymentsByOrderID[ord.ID])
			if selectedPayment == nil || selectedPayment.ID <= 0 {
				return errCancelPaidOrderNoPayment
			}

			channel := determineRefundChannel(&ord, selectedPayment)
			reasonCopy := reason
			requestedByCopy := actorID
			refundRow := models.Refund{
				OrderID:              ord.ID,
				PaymentID:            selectedPayment.ID,
				EventID:              lockedEvent.ID,
				RequestedBy:          &requestedByCopy,
				RefundType:           "organizer_cancellation",
				RefundChannel:        channel,
				RefundKey:            refundKey,
				TicketAmount:         ticketAmount,
				AdminFeeAmount:       adminFeeAmount,
				LateSettlementAmount: 0,
				TotalRefundAmount:    totalRefundAmount,
				Status:               "pending",
				Reason:               &reasonCopy,
				RequestedAt:          nowUTC,
				CreatedAt:            nowUTC,
				UpdatedAt:            nowUTC,
			}

			if err := tx.Create(&refundRow).Error; err != nil {
				return err
			}

			if len(ordTickets) > 0 {
				ticketCount := int64(len(ordTickets))
				baseAdmin := int64(adminFeeAmount) / ticketCount
				remAdmin := int64(adminFeeAmount) % ticketCount

				refundItems := make([]models.RefundItem, 0, len(ordTickets))
				for idx, tk := range ordTickets {
					tkPrice := itemPriceByID[tk.OrderItemID]
					itemAdmin := baseAdmin
					if int64(idx) < remAdmin {
						itemAdmin++
					}
					refundItems = append(refundItems, models.RefundItem{
						RefundID:          refundRow.ID,
						TicketID:          tk.ID,
						TicketAmount:      tkPrice,
						AdminFeeAmount:    models.Rupiah(itemAdmin),
						TotalRefundAmount: tkPrice + models.Rupiah(itemAdmin),
						Status:            "active",
						CreatedAt:         nowUTC,
						UpdatedAt:         nowUTC,
					})
				}
				if err := tx.Create(&refundItems).Error; err != nil {
					return err
				}
			}

			createdRefundIDs = append(createdRefundIDs, refundRow.ID)
			if channel == "midtrans" {
				newlyCreatedMidtransRefundIDs = append(newlyCreatedMidtransRefundIDs, refundRow.ID)
			} else {
				offlinePendingCount++
			}
		}

		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, errCancelEventNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Event tidak ditemukan",
			})
		case errors.Is(err, errCancelEventAlreadyEnded):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Event yang sudah completed tidak dapat dibatalkan",
			})
		case errors.Is(err, errCancelPaidOrderNoPayment):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Terdapat order paid tanpa data pembayaran yang valid untuk pembuatan refund",
			})
		default:
			log.Printf("[REFUND CANCEL ERROR] event_id=%d err=%v", eventID, err)
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal membatalkan event dan menyiapkan data refund",
			})
		}
	}

	var midtransSucceededCount, midtransFailedCount int
	if autoProcessMidtrans && len(newlyCreatedMidtransRefundIDs) > 0 {
		for _, refundID := range newlyCreatedMidtransRefundIDs {
			processed, procErr := executeMidtransRefundForRecord(ctx, db, refundID, actorID)
			if procErr != nil {
				log.Printf("[REFUND MIDTRANS PROCESS ERROR] refund_id=%d err=%v", refundID, procErr)
				midtransFailedCount++
				continue
			}
			if processed != nil && strings.EqualFold(strings.TrimSpace(processed.Status), "succeeded") {
				midtransSucceededCount++
			} else {
				midtransFailedCount++
			}
		}
	}

	var allEventRefunds []models.Refund
	if err := db.Where("event_id = ?", eventID).Order("id DESC").Find(&allEventRefunds).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Event dibatalkan tetapi gagal memuat daftar refund",
		})
	}

	refundDTOs, err := buildEventRefundItemDTOs(db, allEventRefunds)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyusun detail refund event",
		})
	}

	return c.JSON(cancelEventResponse{
		Message: "Event berhasil dibatalkan dan data refund telah disiapkan",
		Data: cancelEventData{
			EventID:           eventID,
			EventStatus:       "cancelled",
			PenjualanDibuka:   false,
			CancelledOrders:   len(cancelledOrderIDs),
			CancelledTickets:  cancelledTicketCount,
			RefundsCreated:    len(createdRefundIDs),
			MidtransSucceeded: midtransSucceededCount,
			MidtransFailed:    midtransFailedCount,
			OfflinePending:    offlinePendingCount,
			Summary:           summarizeEventRefunds(allEventRefunds),
			Refunds:           refundDTOs,
		},
	})
}

// GetEventRefunds - GET /api/events/:id/refunds (Protected + AdminOrOrganizer)
func GetEventRefunds(c *fiber.Ctx) error {
	eventID64, err := parsePositiveRefundIDParam(c, "id")
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID event tidak valid",
		})
	}
	eventID := int(eventID64)

	statusFilter := strings.ToLower(strings.TrimSpace(c.Query("status")))
	if statusFilter != "" && statusFilter != "pending" && statusFilter != "processing" && statusFilter != "succeeded" && statusFilter != "failed" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Filter status refund tidak valid (pending, processing, succeeded, failed)",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	ctx := c.UserContext()
	if ctx == nil {
		ctx = context.Background()
	}
	db := config.DB.WithContext(ctx)

	var event models.Event
	if err := db.First(&event, eventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Event tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa data event",
		})
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, &event, "owner", "admin", "event_manager"); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	var allRefunds []models.Refund
	if err := db.Where("event_id = ?", eventID).Order("id DESC").Find(&allRefunds).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund event",
		})
	}

	filtered := allRefunds
	if statusFilter != "" {
		filtered = make([]models.Refund, 0, len(allRefunds))
		for _, r := range allRefunds {
			if strings.EqualFold(strings.TrimSpace(r.Status), statusFilter) {
				filtered = append(filtered, r)
			}
		}
	}

	dtos, err := buildEventRefundItemDTOs(db, filtered)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyusun daftar refund event",
		})
	}

	return c.JSON(eventRefundListResponse{
		Message: "Daftar refund event berhasil diambil",
		Summary: summarizeEventRefunds(allRefunds),
		Data:    dtos,
	})
}

// ProcessRefund - POST /api/refunds/:id/process (Protected + AdminOrOrganizer)
// Memproses atau melakukan rekonsiliasi refund Midtrans melalui Core API, atau menyelesaikan refund
// secara manual dengan menyertakan manual_reference (untuk order offline maupun fallback Midtrans gagal).
func ProcessRefund(c *fiber.Ctx) error {
	refundID, err := parsePositiveRefundIDParam(c, "id")
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID refund tidak valid",
		})
	}

	var req processRefundRequest
	if len(c.Body()) > 0 {
		if err := c.BodyParser(&req); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Format payload proses refund tidak valid",
			})
		}
	}

	manualRef := strings.TrimSpace(req.ManualReference)
	if utf8.RuneCountInString(manualRef) > 150 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "manual_reference maksimal 150 karakter",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	ctx := c.UserContext()
	if ctx == nil {
		ctx = context.Background()
	}
	db := config.DB.WithContext(ctx)

	var preRefund models.Refund
	if err := db.First(&preRefund, refundID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Data refund tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund",
		})
	}

	var event models.Event
	if err := db.First(&event, preRefund.EventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Event terkait refund tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa event terkait refund",
		})
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, &event, "owner", "admin", "event_manager"); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	actorID, _ := getAuthUser(c)

	var updatedRefund *models.Refund
	if manualRef != "" {
		unlock := acquireRefundProcessLock(refundID)
		updatedRefund, err = resolveRefundManualInTx(db, refundID, actorID, manualRef)
		unlock()
	} else {
		updatedRefund, err = executeMidtransRefundForRecord(ctx, db, refundID, actorID)
	}

	if err != nil {
		switch {
		case errors.Is(err, errRefundNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Data refund tidak ditemukan",
			})
		case errors.Is(err, errRefundAlreadySucceeded):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Refund sudah diselesaikan sebelumnya",
			})
		case errors.Is(err, errRefundManualRefRequired):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Refund offline memerlukan manual_reference untuk diselesaikan",
			})
		case errors.Is(err, errRefundMissingMidtransID):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Data pembayaran tidak memiliki midtrans_order_id",
			})
		case errors.Is(err, errRefundInvalidState):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Status refund tidak dapat diproses",
			})
		default:
			log.Printf("[REFUND PROCESS ERROR] refund_id=%d err=%v", refundID, err)
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memproses refund",
			})
		}
	}

	dtos, dtoErr := buildEventRefundItemDTOs(db, []models.Refund{*updatedRefund})
	if dtoErr != nil || len(dtos) == 0 {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Refund diperbarui tetapi gagal memuat detail refund",
		})
	}

	msg := "Refund berhasil diproses"
	if !strings.EqualFold(strings.TrimSpace(dtos[0].Status), "succeeded") {
		msg = "Proses refund Midtrans belum berhasil; periksa failure_reason atau gunakan penyelesaian manual"
	}

	return c.JSON(processRefundResponse{
		Message: msg,
		Data:    &dtos[0],
	})
}
