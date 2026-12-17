package controllers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	errWebhookPaymentNotFound  = errors.New("data pembayaran tidak ditemukan")
	errWebhookOrderNotFound    = errors.New("order terkait tidak ditemukan")
	errWebhookNotOnlineOrder   = errors.New("webhook hanya berlaku untuk order online")
	errWebhookAmountMismatch   = errors.New("nominal notifikasi tidak sesuai dengan data pembayaran")
	errWebhookPaymentConflict  = errors.New("status pembayaran berubah bersamaan saat verifikasi")
	errWebhookOrderStateChange = errors.New("status order berubah bersamaan saat verifikasi")
)

type midtransNotificationRequest struct {
	OrderID           string `json:"order_id"`
	StatusCode        string `json:"status_code"`
	GrossAmount       string `json:"gross_amount"`
	SignatureKey      string `json:"signature_key"`
	TransactionStatus string `json:"transaction_status"`
	FraudStatus       string `json:"fraud_status"`
	TransactionID     string `json:"transaction_id"`
	PaymentType       string `json:"payment_type"`
	SettlementTime    string `json:"settlement_time"`
	TransactionTime   string `json:"transaction_time"`
}

type midtransWebhookData struct {
	MidtransOrderID   string `json:"midtrans_order_id"`
	OrderID           int64  `json:"order_id"`
	OrderStatus       string `json:"order_status"`
	PaymentID         int64  `json:"payment_id"`
	PaymentStatus     string `json:"payment_status"`
	TransactionStatus string `json:"transaction_status"`
	TotalTiket        int    `json:"total_tiket"`
}

type midtransWebhookResponse struct {
	Message string               `json:"message"`
	Data    *midtransWebhookData `json:"data,omitempty"`
}

type midtransNotificationOutcome int

const (
	midtransOutcomeIgnoreUnknown midtransNotificationOutcome = iota
	midtransOutcomeSuccess
	midtransOutcomePending
	midtransOutcomeFailed
	midtransOutcomeRefund
)

func classifyMidtransNotification(trxStatus, fraudStatus string) midtransNotificationOutcome {
	switch trxStatus {
	case "settlement":
		return midtransOutcomeSuccess
	case "capture":
		// Pembayaran capture (kartu kredit) hanya dianggap berhasil jika fraud_status == "accept".
		if fraudStatus == "accept" {
			return midtransOutcomeSuccess
		}
		if fraudStatus == "challenge" {
			return midtransOutcomePending
		}
		if fraudStatus == "deny" {
			return midtransOutcomeFailed
		}
		return midtransOutcomeIgnoreUnknown
	case "pending":
		return midtransOutcomePending
	case "deny", "cancel", "expire", "failure":
		return midtransOutcomeFailed
	case "refund", "partial_refund":
		return midtransOutcomeRefund
	default:
		return midtransOutcomeIgnoreUnknown
	}
}

func parseMidtransTimestamp(raw string, fallbackUTC time.Time) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallbackUTC.UTC()
	}

	layoutsWithZone := []string{
		"2006-01-02 15:04:05 -0700",
		time.RFC3339,
		time.RFC3339Nano,
	}
	for _, layout := range layoutsWithZone {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed.UTC()
		}
	}

	if parsedLocal, err := time.ParseInLocation("2006-01-02 15:04:05", trimmed, midtransWIBLocation); err == nil {
		return parsedLocal.UTC()
	}

	return fallbackUTC.UTC()
}

func parseMidtransNotificationGrossAmount(raw string) (models.Rupiah, error) {
	var parsed models.Rupiah
	if err := parsed.Scan(raw); err != nil {
		return 0, err
	}
	if int64(parsed) <= 0 {
		return 0, errors.New("gross_amount harus lebih dari 0")
	}
	return parsed, nil
}

type midtransStatusInput struct {
	MidtransOrderID   string
	GrossAmountRaw    string
	HasGrossAmount    bool
	TransactionStatus string
	FraudStatus       string
	TransactionID     string
	PaymentType       string
	SettlementTime    string
	TransactionTime   string
}

func applyMidtransMetadataUpdates(updates map[string]interface{}, input midtransStatusInput, trxStatus string, nowUTC time.Time) {
	updates["transaction_status"] = trxStatus
	updates["updated_at"] = nowUTC
	if trxID := strings.TrimSpace(input.TransactionID); trxID != "" {
		updates["midtrans_transaction_id"] = trxID
	}
	if payType := strings.TrimSpace(input.PaymentType); payType != "" {
		updates["payment_type"] = payType
	}
}

func recordLateSettlementAnomalyInTx(
	tx *gorm.DB,
	lockedPayment *models.Payment,
	paymentStatus string,
	input midtransStatusInput,
	trxStatus string,
	nowUTC time.Time,
	anomalyNote string,
	respData *midtransWebhookData,
) error {
	settledAt := parseMidtransTimestamp(input.SettlementTime, parseMidtransTimestamp(input.TransactionTime, nowUTC))
	updates := map[string]interface{}{
		"settlement_time": settledAt,
		"notes":           anomalyNote,
	}
	if paymentStatus == "pending" {
		updates["status"] = "rejected"
		respData.PaymentStatus = "rejected"
	}
	applyMidtransMetadataUpdates(updates, input, trxStatus, nowUTC)
	return tx.Model(&models.Payment{}).Where("id = ?", lockedPayment.ID).Updates(updates).Error
}

func respondMidtransWebhookError(c *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, errWebhookPaymentNotFound), errors.Is(err, errWebhookOrderNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Data pembayaran tidak ditemukan",
		})
	case errors.Is(err, errOrderTicketNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Tiket event pada order tidak ditemukan",
		})
	case errors.Is(err, errOrderEventNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Konser tidak ditemukan",
		})
	case errors.Is(err, errWebhookAmountMismatch):
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nominal notifikasi pembayaran tidak sesuai",
		})
	case errors.Is(err, errWebhookNotOnlineOrder):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Notifikasi tidak berlaku untuk jenis order ini",
		})
	case errors.Is(err, errConfirmOrderItemsEmpty):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Order tidak memiliki item tiket",
		})
	case errors.Is(err, errConfirmOrderItemInvalidQty):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Quantity setiap item tiket tidak valid",
		})
	case errors.Is(err, errOrderDifferentEvents):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Seluruh item order harus berasal dari event yang sama",
		})
	default:
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses notifikasi pembayaran",
		})
	}
}

// HandleMidtransNotification - POST /api/payments/midtrans/notification (Public webhook)
func HandleMidtransNotification(c *fiber.Ctx) error {
	req := new(midtransNotificationRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format payload notifikasi Midtrans tidak valid",
		})
	}

	if strings.TrimSpace(req.OrderID) == "" ||
		strings.TrimSpace(req.StatusCode) == "" ||
		strings.TrimSpace(req.GrossAmount) == "" ||
		strings.TrimSpace(req.SignatureKey) == "" ||
		strings.TrimSpace(req.TransactionStatus) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Payload notifikasi Midtrans tidak lengkap",
		})
	}

	midtransCfg, err := loadMidtransConfigFunc()
	if err != nil {
		log.Printf("[MIDTRANS WEBHOOK ERROR] konfigurasi Midtrans tidak valid: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Konfigurasi layanan pembayaran belum tersedia",
		})
	}

	validSig, sigErr := midtransCfg.VerifyNotificationSignature(req.OrderID, req.StatusCode, req.GrossAmount, req.SignatureKey)
	if sigErr != nil || !validSig {
		log.Printf("[MIDTRANS WEBHOOK WARN] signature tidak valid untuk order_id=%s status_code=%s", strings.TrimSpace(req.OrderID), strings.TrimSpace(req.StatusCode))
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Signature notifikasi Midtrans tidak valid",
		})
	}

	notifGrossAmount, err := parseMidtransNotificationGrossAmount(req.GrossAmount)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format gross_amount notifikasi tidak valid",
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

	respMessage, respData, err := processMidtransStatusUpdate(db, midtransStatusInput{
		MidtransOrderID:   req.OrderID,
		GrossAmountRaw:    req.GrossAmount,
		HasGrossAmount:    true,
		TransactionStatus: req.TransactionStatus,
		FraudStatus:       req.FraudStatus,
		TransactionID:     req.TransactionID,
		PaymentType:       req.PaymentType,
		SettlementTime:    req.SettlementTime,
		TransactionTime:   req.TransactionTime,
	}, &notifGrossAmount)
	if err != nil {
		return respondMidtransWebhookError(c, err)
	}

	return c.Status(fiber.StatusOK).JSON(midtransWebhookResponse{
		Message: respMessage,
		Data:    respData,
	})
}

func processMidtransStatusUpdate(
	db *gorm.DB,
	input midtransStatusInput,
	preParsedGrossAmount *models.Rupiah,
) (string, *midtransWebhookData, error) {
	var parsedGrossAmount models.Rupiah
	hasCheckedAmount := false
	if preParsedGrossAmount != nil {
		parsedGrossAmount = *preParsedGrossAmount
		hasCheckedAmount = true
	} else if input.HasGrossAmount && strings.TrimSpace(input.GrossAmountRaw) != "" {
		parsed, err := parseMidtransNotificationGrossAmount(input.GrossAmountRaw)
		if err != nil {
			return "", nil, errWebhookAmountMismatch
		}
		parsedGrossAmount = parsed
		hasCheckedAmount = true
	}

	var lookupPayment models.Payment
	if err := db.Where("midtrans_order_id = ?", input.MidtransOrderID).First(&lookupPayment).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("[MIDTRANS WEBHOOK WARN] payment tidak ditemukan untuk midtrans_order_id=%s", strings.TrimSpace(input.MidtransOrderID))
			return "", nil, errWebhookPaymentNotFound
		}
		return "", nil, err
	}

	trxStatus := strings.ToLower(strings.TrimSpace(input.TransactionStatus))
	fraudStatus := strings.ToLower(strings.TrimSpace(input.FraudStatus))
	outcome := classifyMidtransNotification(trxStatus, fraudStatus)

	var respData midtransWebhookData
	respMessage := "Notifikasi Midtrans berhasil diproses"

	err := db.Transaction(func(tx *gorm.DB) error {
		// Kunci order terlebih dahulu lalu payment (urutan sama dengan alur transaksi lain agar bebas deadlock).
		var lockedOrder models.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", lookupPayment.OrderID).
			First(&lockedOrder).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errWebhookOrderNotFound
			}
			return err
		}

		var lockedPayment models.Payment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND order_id = ?", lookupPayment.ID, lockedOrder.ID).
			First(&lockedPayment).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errWebhookPaymentNotFound
			}
			return err
		}

		if lockedPayment.MidtransOrderID == nil || *lockedPayment.MidtransOrderID != input.MidtransOrderID {
			return errWebhookPaymentNotFound
		}

		salesChannel := strings.ToLower(strings.TrimSpace(lockedOrder.SalesChannel))
		if salesChannel == "" {
			salesChannel = "online"
		}
		if salesChannel != "online" {
			return errWebhookNotOnlineOrder
		}

		if hasCheckedAmount && (parsedGrossAmount != lockedPayment.JumlahBayar || parsedGrossAmount != lockedOrder.TotalHarga) {
			log.Printf("[MIDTRANS WEBHOOK WARN] nominal tidak cocok midtrans_order_id=%s order_id=%d notif=%d payment=%d order=%d",
				input.MidtransOrderID, lockedOrder.ID, int64(parsedGrossAmount), int64(lockedPayment.JumlahBayar), int64(lockedOrder.TotalHarga))
			return errWebhookAmountMismatch
		}

		paymentStatus := strings.ToLower(strings.TrimSpace(lockedPayment.Status))
		orderStatus := strings.ToLower(strings.TrimSpace(lockedOrder.Status))
		nowUTC := paymentNowFunc().UTC()

		respData = midtransWebhookData{
			MidtransOrderID:   input.MidtransOrderID,
			OrderID:           lockedOrder.ID,
			OrderStatus:       orderStatus,
			PaymentID:         lockedPayment.ID,
			PaymentStatus:     paymentStatus,
			TransactionStatus: trxStatus,
		}

		if outcome == midtransOutcomeIgnoreUnknown {
			log.Printf("[MIDTRANS WEBHOOK INFO] status notifikasi belum dikenal order_id=%d payment_id=%d trx_status=%s fraud_status=%s",
				lockedOrder.ID, lockedPayment.ID, trxStatus, fraudStatus)
			respMessage = "Status notifikasi tidak memerlukan perubahan transaksi"
			return nil
		}

		if outcome == midtransOutcomeRefund {
			payUpdates := map[string]interface{}{}
			applyMidtransMetadataUpdates(payUpdates, input, trxStatus, nowUTC)
			if err := tx.Model(&models.Payment{}).Where("id = ?", lockedPayment.ID).Updates(payUpdates).Error; err != nil {
				return err
			}

			var lockedRefunds []models.Refund
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("order_id = ? AND refund_channel = ?", lockedOrder.ID, "midtrans").
				Order("id ASC").
				Find(&lockedRefunds).Error; err != nil {
				return err
			}

			if len(lockedRefunds) > 0 {
				var refundIDsToMark []int64
				for _, rf := range lockedRefunds {
					if !strings.EqualFold(strings.TrimSpace(rf.Status), "succeeded") {
						refundIDsToMark = append(refundIDsToMark, rf.ID)
					}
				}
				if len(refundIDsToMark) > 0 {
					if err := tx.Model(&models.Refund{}).
						Where("id IN ?", refundIDsToMark).
						Updates(map[string]interface{}{
							"status":         "succeeded",
							"failure_reason": nil,
							"processed_at":   nowUTC,
							"updated_at":     nowUTC,
						}).Error; err != nil {
						return err
					}
				}
			} else if orderStatus == "paid" || orderStatus == "cancelled" {
				var orderItems []models.OrderItem
				if err := tx.Where("order_id = ?", lockedOrder.ID).Order("id ASC").Find(&orderItems).Error; err != nil {
					return err
				}
				orderEvent, evErr := resolveOrderEvent(tx, orderItems)
				if evErr == nil && orderEvent != nil {
					refundKey := fmt.Sprintf("webhook-refund-%d-%d", lockedOrder.ID, lockedPayment.ID)
					reasonText := "Refund diterima dari notifikasi Midtrans"
					refundRow := models.Refund{
						OrderID:              lockedOrder.ID,
						PaymentID:            lockedPayment.ID,
						EventID:              orderEvent.ID,
						RefundType:           "organizer_cancellation",
						RefundChannel:        "midtrans",
						RefundKey:            refundKey,
						TicketAmount:         lockedOrder.Subtotal,
						AdminFeeAmount:       lockedOrder.AdminFee,
						LateSettlementAmount: 0,
						TotalRefundAmount:    lockedOrder.TotalHarga,
						Status:               "succeeded",
						Reason:               &reasonText,
						RequestedAt:          nowUTC,
						ProcessedAt:          &nowUTC,
						CreatedAt:            nowUTC,
						UpdatedAt:            nowUTC,
					}
					if err := tx.Create(&refundRow).Error; err != nil {
						return err
					}
				}
			}

			if orderStatus == "paid" || orderStatus == "cancelled" {
				if err := markOrderAndTicketsCancelledInTx(tx, lockedOrder.ID, nowUTC); err != nil {
					return err
				}
				respData.OrderStatus = "cancelled"
			}

			respMessage = "Notifikasi refund Midtrans berhasil diproses"
			return nil
		}

		if paymentStatus == "verified" {
			respMessage = "Pembayaran sudah terverifikasi sebelumnya"
			return nil
		}

		switch outcome {
		case midtransOutcomeSuccess:
			if orderStatus == "paid" {
				// Order sudah dibayar melalui percobaan/notifikasi sebelumnya; jangan menerbitkan tiket ulang.
				if paymentStatus == "pending" {
					anomalyNote := "Notifikasi pembayaran sukses diterima saat order sudah paid; ditandai rejected tanpa menerbitkan tiket ulang"
					updates := map[string]interface{}{
						"status": "rejected",
						"notes":  anomalyNote,
					}
					applyMidtransMetadataUpdates(updates, input, trxStatus, nowUTC)
					if err := tx.Model(&models.Payment{}).Where("id = ? AND status = ?", lockedPayment.ID, "pending").Updates(updates).Error; err != nil {
						return err
					}
					respData.PaymentStatus = "rejected"
				}
				log.Printf("[MIDTRANS WEBHOOK WARN] order sudah paid saat menerima settlement order_id=%d payment_id=%d", lockedOrder.ID, lockedPayment.ID)
				respMessage = "Order sudah berstatus paid sebelumnya"
				return nil
			}

			if orderStatus == "expired" || orderStatus == "cancelled" {
				anomalyNote := fmt.Sprintf("Pembayaran sukses terlambat (%s) diterima saat order berstatus %s; perlu tindak lanjut refund manual", trxStatus, orderStatus)
				if err := recordLateSettlementAnomalyInTx(tx, &lockedPayment, paymentStatus, input, trxStatus, nowUTC, anomalyNote, &respData); err != nil {
					return err
				}
				log.Printf("[MIDTRANS WEBHOOK ANOMALY] pembayaran berhasil terlambat order_id=%d payment_id=%d order_status=%s midtrans_order_id=%s trx_status=%s",
					lockedOrder.ID, lockedPayment.ID, orderStatus, input.MidtransOrderID, trxStatus)
				respMessage = "Notifikasi diterima: order sudah kedaluwarsa atau dibatalkan, tiket tidak diterbitkan"
				return nil
			}

			if orderStatus != "pending" {
				log.Printf("[MIDTRANS WEBHOOK WARN] status order tidak valid untuk verifikasi order_id=%d order_status=%s", lockedOrder.ID, orderStatus)
				return nil
			}

			var orderItems []models.OrderItem
			if err := tx.Where("order_id = ?", lockedOrder.ID).Order("id ASC").Find(&orderItems).Error; err != nil {
				return err
			}

			orderEvent, err := resolveOrderEvent(tx, orderItems)
			if err != nil {
				return err
			}
			if eventStatus, eventErr := validateEventStatusForPaymentCompletion(orderEvent); eventErr != nil {
				anomalyNote := fmt.Sprintf("Pembayaran sukses terlambat (%s) diterima saat event berstatus %s; perlu tindak lanjut refund manual", trxStatus, eventStatus)
				if err := recordLateSettlementAnomalyInTx(tx, &lockedPayment, paymentStatus, input, trxStatus, nowUTC, anomalyNote, &respData); err != nil {
					return err
				}
				log.Printf("[MIDTRANS WEBHOOK ANOMALY] pembayaran berhasil terlambat saat event=%s order_id=%d payment_id=%d midtrans_order_id=%s trx_status=%s",
					eventStatus, lockedOrder.ID, lockedPayment.ID, input.MidtransOrderID, trxStatus)
				respMessage = "Notifikasi diterima: event dibatalkan atau masih draft, tiket tidak diterbitkan"
				return nil
			}

			if paymentStatus != "pending" {
				settledAt := parseMidtransTimestamp(input.SettlementTime, parseMidtransTimestamp(input.TransactionTime, nowUTC))
				anomalyNote := fmt.Sprintf("Notifikasi sukses (%s) diterima untuk payment berstatus %s; tidak dapat diverifikasi ulang", trxStatus, paymentStatus)
				updates := map[string]interface{}{
					"settlement_time": settledAt,
					"notes":           anomalyNote,
				}
				applyMidtransMetadataUpdates(updates, input, trxStatus, nowUTC)
				if err := tx.Model(&models.Payment{}).Where("id = ?", lockedPayment.ID).Updates(updates).Error; err != nil {
					return err
				}
				log.Printf("[MIDTRANS WEBHOOK ANOMALY] notifikasi sukses diterima pada payment status=%s order_id=%d payment_id=%d", paymentStatus, lockedOrder.ID, lockedPayment.ID)
				respMessage = "Notifikasi diterima: status pembayaran sudah ditolak sebelumnya"
				return nil
			}

			paidAt := parseMidtransTimestamp(input.SettlementTime, parseMidtransTimestamp(input.TransactionTime, nowUTC))

			payUpdates := map[string]interface{}{
				"status":          "verified",
				"verified_at":     nowUTC,
				"settlement_time": paidAt,
			}
			applyMidtransMetadataUpdates(payUpdates, input, trxStatus, nowUTC)

			payRes := tx.Model(&models.Payment{}).
				Where("id = ? AND status = ?", lockedPayment.ID, "pending").
				Updates(payUpdates)
			if payRes.Error != nil {
				return payRes.Error
			}
			if payRes.RowsAffected != 1 {
				return errWebhookPaymentConflict
			}

			orderRes := tx.Model(&models.Order{}).
				Where("id = ? AND status = ? AND sales_channel = ?", lockedOrder.ID, "pending", "online").
				Updates(map[string]interface{}{
					"status":     "paid",
					"paid_at":    paidAt,
					"updated_at": nowUTC,
				})
			if orderRes.Error != nil {
				return orderRes.Error
			}
			if orderRes.RowsAffected != 1 {
				return errWebhookOrderStateChange
			}

			issuedCount, err := issueOrderTicketsIdempotentInTx(tx, orderItems, nowUTC)
			if err != nil {
				return err
			}

			respData.OrderStatus = "paid"
			respData.PaymentStatus = "verified"
			respData.TotalTiket = issuedCount
			respMessage = "Pembayaran berhasil diverifikasi dan tiket berhasil diterbitkan"
			return nil

		case midtransOutcomePending:
			if orderStatus == "paid" || paymentStatus == "rejected" {
				return nil
			}
			updates := map[string]interface{}{}
			applyMidtransMetadataUpdates(updates, input, trxStatus, nowUTC)
			if err := tx.Model(&models.Payment{}).Where("id = ? AND status = ?", lockedPayment.ID, "pending").Updates(updates).Error; err != nil {
				return err
			}
			respMessage = "Pembayaran masih menunggu penyelesaian"
			return nil

		case midtransOutcomeFailed:
			if paymentStatus == "pending" {
				updates := map[string]interface{}{
					"status": "rejected",
				}
				applyMidtransMetadataUpdates(updates, input, trxStatus, nowUTC)
				if err := tx.Model(&models.Payment{}).Where("id = ? AND status = ?", lockedPayment.ID, "pending").Updates(updates).Error; err != nil {
					return err
				}
				respData.PaymentStatus = "rejected"
			}
			// Order tetap pending selama masa berlaku belum habis agar customer masih bisa mencoba bayar ulang.
			respMessage = "Pembayaran gagal dicatat tanpa membatalkan order"
			return nil
		}

		return nil
	})

	if err != nil {
		return "", nil, err
	}
	return respMessage, &respData, nil
}
