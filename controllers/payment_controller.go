package controllers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

const (
	midtransPaymentMethod  = "midtrans"
	maxMidtransOrderIDRune = 50
	maxMidtransItemNameLen = 50
)

var (
	errPayOrderNotFound          = errors.New("order tidak ditemukan")
	errPayOrderNotOnline         = errors.New("hanya order online yang dapat dibayar melalui endpoint ini")
	errPayOrderAlreadyPaid       = errors.New("order sudah dibayar")
	errPayOrderExpired           = errors.New("batas waktu pembayaran order telah berakhir")
	errPayOrderRemainingTooShort = errors.New("sisa waktu pembayaran order terlalu singkat")
	errPayOrderNotPending        = errors.New("status order tidak memungkinkan untuk membuat pembayaran")
	errPayOrderInvalidAmount     = errors.New("total pembayaran order harus lebih dari 0")
	errPaymentEventCancelled     = errors.New("event sudah dibatalkan")
	errPaymentEventDraft         = errors.New("event masih berstatus draft")

	midtransWIBLocation = time.FixedZone("WIB", 7*60*60)

	paymentNowFunc = func() time.Time {
		return time.Now().UTC()
	}
	loadMidtransConfigFunc = config.LoadMidtransConfig
)

var terminalMidtransTransactionStatuses = map[string]bool{
	"expire":     true,
	"expired":    true,
	"cancel":     true,
	"cancelled":  true,
	"deny":       true,
	"failure":    true,
	"refund":     true,
	"chargeback": true,
	"settlement": true,
	"capture":    true,
}

type orderPayLockEntry struct {
	mu   sync.Mutex
	refs int
}

var orderPayLocks = struct {
	mu      sync.Mutex
	entries map[int64]*orderPayLockEntry
}{
	entries: make(map[int64]*orderPayLockEntry),
}

// acquireOrderPayLock menyelaraskan request pembayaran bersamaan untuk order_id yang sama
// tanpa menahan database transaction atau row lock selama panggilan HTTP ke Midtrans.
func acquireOrderPayLock(orderID int64) func() {
	orderPayLocks.mu.Lock()
	entry, ok := orderPayLocks.entries[orderID]
	if !ok {
		entry = &orderPayLockEntry{}
		orderPayLocks.entries[orderID] = entry
	}
	entry.refs++
	orderPayLocks.mu.Unlock()

	entry.mu.Lock()

	return func() {
		entry.mu.Unlock()

		orderPayLocks.mu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(orderPayLocks.entries, orderID)
		}
		orderPayLocks.mu.Unlock()
	}
}

type payOrderData struct {
	OrderID         int64  `json:"order_id"`
	KodeOrder       string `json:"kode_order"`
	PaymentID       int64  `json:"payment_id"`
	PaymentStatus   string `json:"payment_status"`
	MidtransOrderID string `json:"midtrans_order_id,omitempty"`
	SnapToken       string `json:"snap_token"`
	RedirectURL     string `json:"redirect_url"`
}

type payOrderResponse struct {
	Message string        `json:"message"`
	Data    *payOrderData `json:"data,omitempty"`
}

func validateOrderForSnapPay(order *models.Order, nowUTC time.Time) error {
	if order == nil {
		return errPayOrderNotFound
	}

	salesChannel := strings.ToLower(strings.TrimSpace(order.SalesChannel))
	if salesChannel == "" {
		salesChannel = "online"
	}
	if salesChannel != "online" {
		return errPayOrderNotOnline
	}

	status := strings.ToLower(strings.TrimSpace(order.Status))
	switch status {
	case "pending":
	case "paid":
		return errPayOrderAlreadyPaid
	case "expired":
		return errPayOrderExpired
	default:
		return errPayOrderNotPending
	}

	if order.ExpiredAt == nil || !order.ExpiredAt.UTC().After(nowUTC.UTC()) {
		return errPayOrderExpired
	}

	if int64(order.TotalHarga) <= 0 {
		return errPayOrderInvalidAmount
	}

	return nil
}

func validateEventStatusForPaymentCompletion(event *models.Event) (string, error) {
	if event == nil {
		return "", errOrderEventNotFound
	}
	status := strings.ToLower(strings.TrimSpace(event.Status))
	switch status {
	case "cancelled":
		return status, errPaymentEventCancelled
	case "draft":
		return status, errPaymentEventDraft
	default:
		return status, nil
	}
}

// buildSnapExpiry menyusun objek expiry Midtrans Snap menggunakan unit "minute"
// dengan pembulatan ke bawah agar waktu berakhirnya Snap tidak pernah melewati orders.expired_at.
// Jika sisa waktu kurang dari 1 menit, pembayaran ditolak karena Snap API tidak mendukung unit "second".
func buildSnapExpiry(nowUTC, expiredAt time.Time) (*config.SnapExpiry, time.Time, error) {
	startUTC := nowUTC.UTC()
	remaining := expiredAt.UTC().Sub(startUTC)
	if remaining <= 0 {
		return nil, time.Time{}, errPayOrderExpired
	}

	durationMinutes := int(remaining / time.Minute)
	if durationMinutes < 1 {
		return nil, time.Time{}, errPayOrderRemainingTooShort
	}

	snapExpiresAt := startUTC.Add(time.Duration(durationMinutes) * time.Minute)
	return &config.SnapExpiry{
		StartTime: startUTC.In(midtransWIBLocation).Format("2006-01-02 15:04:05 -0700"),
		Unit:      "minute",
		Duration:  durationMinutes,
	}, snapExpiresAt, nil
}

func isReusableMidtransPayment(payment *models.Payment, orderTotal models.Rupiah) bool {
	if payment == nil {
		return false
	}
	if strings.ToLower(strings.TrimSpace(payment.Status)) != "pending" {
		return false
	}
	if strings.ToLower(strings.TrimSpace(payment.MetodePembayaran)) != midtransPaymentMethod {
		return false
	}
	if payment.JumlahBayar != orderTotal {
		return false
	}
	if payment.SnapToken == nil || strings.TrimSpace(*payment.SnapToken) == "" {
		return false
	}
	if payment.SnapRedirectURL == nil || strings.TrimSpace(*payment.SnapRedirectURL) == "" {
		return false
	}
	if payment.TransactionStatus != nil {
		trxStatus := strings.ToLower(strings.TrimSpace(*payment.TransactionStatus))
		if terminalMidtransTransactionStatuses[trxStatus] {
			return false
		}
	}
	return true
}

func findReusableMidtransPayment(payments []models.Payment, orderTotal models.Rupiah) *models.Payment {
	for i := range payments {
		if isReusableMidtransPayment(&payments[i], orderTotal) {
			return &payments[i]
		}
	}
	return nil
}

func generateUniqueMidtransOrderID(kodeOrder string, existingPayments []models.Payment) (string, error) {
	used := make(map[string]bool, len(existingPayments))
	for _, p := range existingPayments {
		if p.MidtransOrderID != nil {
			if trimmed := strings.TrimSpace(*p.MidtransOrderID); trimmed != "" {
				used[trimmed] = true
			}
		}
	}

	base := strings.TrimSpace(kodeOrder)
	if base == "" {
		base = "FTX"
	}
	const suffixHexBytes = 4 // 8 karakter hex uppercase
	const suffixLen = suffixHexBytes * 2
	maxBaseLen := maxMidtransOrderIDRune - 1 - suffixLen
	if utf8.RuneCountInString(base) > maxBaseLen {
		base = truncateUTF8Runes(base, maxBaseLen)
	}

	for attempt := 0; attempt < 10; attempt++ {
		randBytes := make([]byte, suffixHexBytes)
		if _, err := rand.Read(randBytes); err != nil {
			return "", err
		}
		candidate := fmt.Sprintf("%s-%s", base, strings.ToUpper(hex.EncodeToString(randBytes)))
		if !used[candidate] {
			return candidate, nil
		}
	}

	return "", errors.New("gagal menghasilkan midtrans_order_id unik")
}

func buildSnapItemDetails(orderItems []models.OrderItem, adminFee, totalHarga int64) []config.SnapItemDetail {
	if len(orderItems) == 0 || totalHarga <= 0 || adminFee < 0 {
		return nil
	}

	items := make([]config.SnapItemDetail, 0, len(orderItems)+1)
	var sum int64

	for _, item := range orderItems {
		harga := int64(item.Harga)
		if harga <= 0 || item.Quantity <= 0 {
			return nil
		}
		lineTotal, err := safeMulInt64(harga, int64(item.Quantity))
		if err != nil {
			return nil
		}
		sum, err = safeAddInt64(sum, lineTotal)
		if err != nil {
			return nil
		}

		name := strings.TrimSpace(item.NamaTiket)
		if name == "" {
			name = "Tiket Event"
		}
		name = truncateUTF8Runes(name, maxMidtransItemNameLen)

		items = append(items, config.SnapItemDetail{
			ID:       strconv.FormatInt(item.EventTicketID, 10),
			Price:    harga,
			Quantity: item.Quantity,
			Name:     name,
		})
	}

	if adminFee > 0 {
		var err error
		sum, err = safeAddInt64(sum, adminFee)
		if err != nil {
			return nil
		}
		items = append(items, config.SnapItemDetail{
			ID:       "ADMIN_FEE",
			Price:    adminFee,
			Quantity: 1,
			Name:     "Biaya Admin FastTix (5%)",
		})
	}

	if sum != totalHarga {
		return nil
	}
	return items
}

func buildPayOrderSuccessResponse(order *models.Order, payment *models.Payment, message string) payOrderResponse {
	var snapToken, redirectURL, midtransOrderID string
	if payment.SnapToken != nil {
		snapToken = *payment.SnapToken
	}
	if payment.SnapRedirectURL != nil {
		redirectURL = *payment.SnapRedirectURL
	}
	if payment.MidtransOrderID != nil {
		midtransOrderID = *payment.MidtransOrderID
	}

	return payOrderResponse{
		Message: message,
		Data: &payOrderData{
			OrderID:         order.ID,
			KodeOrder:       order.KodeOrder,
			PaymentID:       payment.ID,
			PaymentStatus:   payment.Status,
			MidtransOrderID: midtransOrderID,
			SnapToken:       snapToken,
			RedirectURL:     redirectURL,
		},
	}
}

func respondPayOrderError(c *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, errPayOrderNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Order tidak ditemukan",
		})
	case errors.Is(err, errPayOrderNotOnline):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Hanya order online yang dapat dibayar melalui endpoint ini",
		})
	case errors.Is(err, errPayOrderAlreadyPaid):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Order sudah dibayar",
		})
	case errors.Is(err, errPayOrderExpired):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Batas waktu pembayaran order telah berakhir",
		})
	case errors.Is(err, errPayOrderRemainingTooShort):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Sisa waktu pembayaran order kurang dari 1 menit dan tidak dapat diproses",
		})
	case errors.Is(err, errPayOrderNotPending):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Status order tidak memungkinkan untuk membuat pembayaran",
		})
	case errors.Is(err, errPayOrderInvalidAmount):
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Total pembayaran order harus lebih dari 0",
		})
	case errors.Is(err, errPaymentEventCancelled):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Pembayaran tidak dapat dibuat karena event sudah dibatalkan",
		})
	case errors.Is(err, errPaymentEventDraft):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Pembayaran tidak dapat dibuat karena event masih berstatus draft",
		})
	case errors.Is(err, errConfirmOrderItemsEmpty):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Order tidak memiliki item tiket",
		})
	case errors.Is(err, errConfirmOrderItemInvalidQty):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Quantity setiap item tiket harus lebih dari nol",
		})
	case errors.Is(err, errOrderDifferentEvents):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Seluruh item order harus berasal dari event yang sama",
		})
	case errors.Is(err, errOrderTicketNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Tiket event pada order tidak ditemukan",
		})
	case errors.Is(err, errOrderEventNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Konser tidak ditemukan",
		})
	case isUniqueConstraintError(err):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Terjadi konflik kode transaksi pembayaran, silakan coba lagi",
		})
	default:
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses pembayaran order",
		})
	}
}

// CreateOrderPayment - POST /api/orders/:id/pay (Protected, customer only)
func CreateOrderPayment(c *fiber.Ctx) error {
	customerID, statusCode, errMsg := requireCustomerOrderAuth(c)
	if statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	orderID, err := parseOrderIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	unlockOrder := acquireOrderPayLock(orderID)
	defer unlockOrder()

	ctx := c.UserContext()
	if ctx == nil {
		ctx = context.Background()
	}
	db := config.DB.WithContext(ctx)

	var order models.Order
	if err := db.
		Preload("OrderItems", func(tx *gorm.DB) *gorm.DB {
			return tx.Order("id ASC")
		}).
		Where("id = ? AND user_id = ?", orderID, customerID).
		First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return respondPayOrderError(c, errPayOrderNotFound)
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data order",
		})
	}

	nowUTC := paymentNowFunc().UTC()
	if err := validateOrderForSnapPay(&order, nowUTC); err != nil {
		return respondPayOrderError(c, err)
	}

	orderEvent, err := resolveOrderEvent(db, order.OrderItems)
	if err != nil {
		return respondPayOrderError(c, err)
	}
	if _, err := validateEventStatusForPaymentCompletion(orderEvent); err != nil {
		return respondPayOrderError(c, err)
	}

	var existingPayments []models.Payment
	if err := db.Where("order_id = ?", order.ID).
		Order("id DESC").
		Find(&existingPayments).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa riwayat pembayaran order",
		})
	}

	if reusable := findReusableMidtransPayment(existingPayments, order.TotalHarga); reusable != nil {
		return c.Status(fiber.StatusOK).JSON(buildPayOrderSuccessResponse(
			&order,
			reusable,
			"Transaksi pembayaran Snap berhasil diambil",
		))
	}

	snapExpiry, snapExpiresAt, err := buildSnapExpiry(nowUTC, *order.ExpiredAt)
	if err != nil {
		return respondPayOrderError(c, err)
	}

	midtransCfg, err := loadMidtransConfigFunc()
	if err != nil {
		log.Printf("[PAYMENT ERROR] konfigurasi Midtrans tidak valid: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan pembayaran belum dikonfigurasi dengan benar",
		})
	}

	midtransOrderID, err := generateUniqueMidtransOrderID(order.KodeOrder, existingPayments)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyiapkan kode transaksi pembayaran",
		})
	}

	snapReq := config.SnapTransactionRequest{
		TransactionDetails: config.SnapTransactionDetails{
			OrderID:     midtransOrderID,
			GrossAmount: int64(order.TotalHarga),
		},
		ItemDetails: buildSnapItemDetails(order.OrderItems, int64(order.AdminFee), int64(order.TotalHarga)),
		CustomerDetails: &config.SnapCustomerDetails{
			FirstName: strings.TrimSpace(order.NamaPemesan),
			Email:     strings.TrimSpace(order.EmailPemesan),
			Phone:     strings.TrimSpace(order.NoHP),
		},
		Expiry: snapExpiry,
	}

	// Panggil API Midtrans di luar database transaction agar tidak menahan koneksi/row lock DB.
	snapResp, err := midtransCfg.CreateSnapTransaction(ctx, snapReq)
	if err != nil {
		log.Printf("[PAYMENT ERROR] gagal membuat transaksi Snap order_id=%d: %v", order.ID, err)
		return c.Status(fiber.StatusBadGateway).JSON(models.ErrorResponse{
			Message: "Gagal membuat transaksi pembayaran ke Midtrans",
		})
	}

	var savedPayment models.Payment
	reusedExisting := false

	err = db.Transaction(func(tx *gorm.DB) error {
		var lockedOrder models.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", order.ID, customerID).
			First(&lockedOrder).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errPayOrderNotFound
			}
			return err
		}

		// Periksa ulang kondisi order setelah panggilan HTTP Midtrans selesai.
		saveNowUTC := paymentNowFunc().UTC()
		if err := validateOrderForSnapPay(&lockedOrder, saveNowUTC); err != nil {
			return err
		}
		if !snapExpiresAt.After(saveNowUTC) || snapExpiresAt.After(lockedOrder.ExpiredAt.UTC()) {
			return errPayOrderExpired
		}

		var txOrderItems []models.OrderItem
		if err := tx.Where("order_id = ?", lockedOrder.ID).Order("id ASC").Find(&txOrderItems).Error; err != nil {
			return err
		}
		txEvent, err := resolveOrderEvent(tx, txOrderItems)
		if err != nil {
			return err
		}
		if _, err := validateEventStatusForPaymentCompletion(txEvent); err != nil {
			return err
		}

		var txPayments []models.Payment
		if err := tx.Where("order_id = ? AND status = ? AND metode_pembayaran = ?", lockedOrder.ID, "pending", midtransPaymentMethod).
			Order("id DESC").
			Find(&txPayments).Error; err != nil {
			return err
		}
		if reusable := findReusableMidtransPayment(txPayments, lockedOrder.TotalHarga); reusable != nil {
			savedPayment = *reusable
			reusedExisting = true
			return nil
		}

		tokenCopy := snapResp.Token
		redirectCopy := snapResp.RedirectURL
		midtransIDCopy := midtransOrderID

		savedPayment = models.Payment{
			OrderID:          lockedOrder.ID,
			MetodePembayaran: midtransPaymentMethod,
			JumlahBayar:      lockedOrder.TotalHarga,
			Status:           "pending",
			MidtransOrderID:  &midtransIDCopy,
			SnapToken:        &tokenCopy,
			SnapRedirectURL:  &redirectCopy,
		}

		if err := tx.Create(&savedPayment).Error; err != nil {
			return err
		}
		return nil
	})

	if err != nil {
		return respondPayOrderError(c, err)
	}

	if reusedExisting {
		return c.Status(fiber.StatusOK).JSON(buildPayOrderSuccessResponse(
			&order,
			&savedPayment,
			"Transaksi pembayaran Snap berhasil diambil",
		))
	}

	return c.Status(fiber.StatusCreated).JSON(buildPayOrderSuccessResponse(
		&order,
		&savedPayment,
		"Transaksi pembayaran Snap berhasil dibuat",
	))
}

func selectMidtransPaymentForSync(payments []models.Payment) *models.Payment {
	var fallback *models.Payment
	for i := range payments {
		p := &payments[i]
		if strings.ToLower(strings.TrimSpace(p.MetodePembayaran)) != midtransPaymentMethod {
			continue
		}
		if p.MidtransOrderID == nil || strings.TrimSpace(*p.MidtransOrderID) == "" {
			continue
		}
		if strings.ToLower(strings.TrimSpace(p.Status)) == "pending" {
			return p
		}
		if fallback == nil {
			fallback = p
		}
	}
	return fallback
}

// SyncOrderPayment - POST /api/orders/:id/sync-payment (Protected, customer pemilik order)
// Memeriksa status transaksi langsung ke Midtrans Core API dan memproses verifikasi + penerbitan tiket
// apabila pembayaran sudah selesai di Midtrans (berguna saat webhook belum tiba atau di localhost).
func SyncOrderPayment(c *fiber.Ctx) error {
	customerID, statusCode, errMsg := requireCustomerOrderAuth(c)
	if statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	orderID, err := parseOrderIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	unlockOrder := acquireOrderPayLock(orderID)
	defer unlockOrder()

	ctx := c.UserContext()
	if ctx == nil {
		ctx = context.Background()
	}
	db := config.DB.WithContext(ctx)

	var order models.Order
	if err := db.
		Where("id = ? AND user_id = ?", orderID, customerID).
		First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return respondPayOrderError(c, errPayOrderNotFound)
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data order",
		})
	}

	salesChannel := strings.ToLower(strings.TrimSpace(order.SalesChannel))
	if salesChannel == "" {
		salesChannel = "online"
	}
	if salesChannel != "online" {
		return respondPayOrderError(c, errPayOrderNotOnline)
	}

	var payments []models.Payment
	if err := db.Where("order_id = ?", order.ID).
		Order("id DESC").
		Find(&payments).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa riwayat pembayaran order",
		})
	}

	targetPayment := selectMidtransPaymentForSync(payments)
	orderStatus := strings.ToLower(strings.TrimSpace(order.Status))

	if orderStatus == "paid" {
		var issuedCount int64
		_ = db.Table("tickets").
			Joins("JOIN order_items ON order_items.id = tickets.order_item_id").
			Where("order_items.order_id = ?", order.ID).
			Count(&issuedCount).Error

		midID := ""
		trxStatus := "settlement"
		payStatus := "verified"
		if targetPayment != nil {
			if targetPayment.MidtransOrderID != nil {
				midID = strings.TrimSpace(*targetPayment.MidtransOrderID)
			}
			if targetPayment.TransactionStatus != nil && strings.TrimSpace(*targetPayment.TransactionStatus) != "" {
				trxStatus = strings.TrimSpace(*targetPayment.TransactionStatus)
			}
			if strings.TrimSpace(targetPayment.Status) != "" {
				payStatus = strings.TrimSpace(targetPayment.Status)
			}
		}

		return c.Status(fiber.StatusOK).JSON(midtransWebhookResponse{
			Message: "Order sudah berstatus paid",
			Data: &midtransWebhookData{
				MidtransOrderID: midID,
				OrderID:         order.ID,
				OrderStatus:     "paid",
				PaymentID: func() int64 {
					if targetPayment != nil {
						return targetPayment.ID
					}
					return 0
				}(),
				PaymentStatus:     payStatus,
				TransactionStatus: trxStatus,
				TotalTiket:        int(issuedCount),
			},
		})
	}

	if targetPayment == nil || targetPayment.MidtransOrderID == nil || strings.TrimSpace(*targetPayment.MidtransOrderID) == "" {
		return c.Status(fiber.StatusOK).JSON(midtransWebhookResponse{
			Message: "Belum ada transaksi pembayaran Midtrans untuk order ini",
			Data: &midtransWebhookData{
				OrderID:           order.ID,
				OrderStatus:       orderStatus,
				PaymentStatus:     orderStatus,
				TransactionStatus: "pending",
			},
		})
	}

	targetMidtransOrderID := strings.TrimSpace(*targetPayment.MidtransOrderID)

	midtransCfg, err := loadMidtransConfigFunc()
	if err != nil {
		log.Printf("[PAYMENT SYNC ERROR] konfigurasi Midtrans tidak valid: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan pembayaran belum dikonfigurasi dengan benar",
		})
	}

	statusResp, err := midtransCfg.GetTransactionStatus(ctx, targetMidtransOrderID)
	if err != nil {
		if errors.Is(err, config.ErrMidtransTransactionNotFound) {
			return c.Status(fiber.StatusOK).JSON(midtransWebhookResponse{
				Message: "Menunggu pilihan metode pembayaran di Midtrans",
				Data: &midtransWebhookData{
					MidtransOrderID:   targetMidtransOrderID,
					OrderID:           order.ID,
					OrderStatus:       orderStatus,
					PaymentID:         targetPayment.ID,
					PaymentStatus:     strings.ToLower(strings.TrimSpace(targetPayment.Status)),
					TransactionStatus: "pending",
				},
			})
		}
		log.Printf("[PAYMENT SYNC ERROR] gagal memeriksa status Midtrans order_id=%d: %v", order.ID, err)
		return c.Status(fiber.StatusBadGateway).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa status pembayaran ke Midtrans",
		})
	}

	respMessage, respData, err := processMidtransStatusUpdate(db, midtransStatusInput{
		MidtransOrderID:   targetMidtransOrderID,
		GrossAmountRaw:    statusResp.GrossAmount,
		HasGrossAmount:    strings.TrimSpace(statusResp.GrossAmount) != "",
		TransactionStatus: statusResp.TransactionStatus,
		FraudStatus:       statusResp.FraudStatus,
		TransactionID:     statusResp.TransactionID,
		PaymentType:       statusResp.PaymentType,
		SettlementTime:    statusResp.SettlementTime,
		TransactionTime:   statusResp.TransactionTime,
	}, nil)
	if err != nil {
		return respondMidtransWebhookError(c, err)
	}

	return c.Status(fiber.StatusOK).JSON(midtransWebhookResponse{
		Message: respMessage,
		Data:    respData,
	})
}
