package controllers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	orderPendingExpiryDuration = 15 * time.Minute
	orderItemTicketNameMaxRune = 100
	defaultOrderPage           = 1
	defaultOrderLimit          = 20
	maxOrderLimit              = 100
)

type createOrderItemRequest struct {
	EventTicketID int64 `json:"event_ticket_id"`
	Quantity      int   `json:"quantity"`
}

type createOrderRequest struct {
	NamaPemesan  string                   `json:"nama_pemesan"`
	EmailPemesan string                   `json:"email_pemesan"`
	NoHP         string                   `json:"no_hp"`
	Items        []createOrderItemRequest `json:"items"`
}

type orderResponse struct {
	Message string        `json:"message"`
	Data    *models.Order `json:"data,omitempty"`
}

type customerOrderEventDTO struct {
	ID             int        `json:"id"`
	NamaKonser     string     `json:"nama_konser"`
	Foto           *string    `json:"foto,omitempty"`
	TanggalMulai   time.Time  `json:"tanggal_mulai"`
	TanggalSelesai *time.Time `json:"tanggal_selesai,omitempty"`
	Status         string     `json:"status,omitempty"`
	NamaVenue      string     `json:"nama_venue,omitempty"`
}

type customerOrderRefundDTO struct {
	ID                int64         `json:"id"`
	RefundType        string        `json:"refund_type"`
	RefundChannel     string        `json:"refund_channel"`
	RefundKey         string        `json:"refund_key"`
	MidtransRefundID  *string       `json:"midtrans_refund_id,omitempty"`
	TicketAmount      models.Rupiah `json:"ticket_amount"`
	AdminFeeAmount    models.Rupiah `json:"admin_fee_amount"`
	TotalRefundAmount models.Rupiah `json:"total_refund_amount"`
	Status            string        `json:"status"`
	Reason            *string       `json:"reason,omitempty"`
	ManualReference   *string       `json:"manual_reference,omitempty"`
	RequestedAt       time.Time     `json:"requested_at"`
	ProcessedAt       *time.Time    `json:"processed_at,omitempty"`
}

type customerOrderVenueDTO struct {
	ID   int64  `json:"id"`
	Nama string `json:"nama"`
	Kota string `json:"kota,omitempty"`
}

type customerOrderPaymentDTO struct {
	Status            string        `json:"status"`
	MetodePembayaran  string        `json:"metode_pembayaran"`
	JumlahBayar       models.Rupiah `json:"jumlah_bayar"`
	PaymentType       *string       `json:"payment_type,omitempty"`
	TransactionStatus *string       `json:"transaction_status,omitempty"`
	SettlementTime    *time.Time    `json:"settlement_time,omitempty"`
	VerifiedAt        *time.Time    `json:"verified_at,omitempty"`
}

type customerOrderItemDTO struct {
	ID            int64         `json:"id"`
	EventTicketID int64         `json:"event_ticket_id"`
	NamaTiket     string        `json:"nama_tiket"`
	Harga         models.Rupiah `json:"harga"`
	Quantity      int           `json:"quantity"`
	Subtotal      models.Rupiah `json:"subtotal"`
}

type customerOrderTicketDTO struct {
	ID          int64      `json:"id"`
	OrderItemID int64      `json:"order_item_id"`
	KodeTiket   string     `json:"kode_tiket"`
	QRToken     string     `json:"qr_token"`
	Status      string     `json:"status"`
	IssuedAt    *time.Time `json:"issued_at,omitempty"`
	UsedAt      *time.Time `json:"used_at,omitempty"`
	NamaTiket   string     `json:"nama_tiket"`
	VenueSeatID *int64     `json:"venue_seat_id,omitempty"`
	NomorKursi  *string    `json:"nomor_kursi,omitempty"`
	BarisKursi  *string    `json:"baris_kursi,omitempty"`
	TipeArea    string     `json:"tipe_area,omitempty"`
}

type customerOrderSummaryDTO struct {
	ID            int64                    `json:"id"`
	KodeOrder     string                   `json:"kode_order"`
	NamaPemesan   string                   `json:"nama_pemesan"`
	EmailPemesan  string                   `json:"email_pemesan"`
	NoHP          string                   `json:"no_hp"`
	Subtotal      models.Rupiah            `json:"subtotal"`
	AdminFee      models.Rupiah            `json:"admin_fee"`
	TotalHarga    models.Rupiah            `json:"total_harga"`
	Status        string                   `json:"status"`
	SalesChannel  string                   `json:"sales_channel"`
	PaymentStatus string                   `json:"payment_status"`
	ExpiredAt     *time.Time               `json:"expired_at"`
	PaidAt        *time.Time               `json:"paid_at,omitempty"`
	CreatedAt     time.Time                `json:"created_at"`
	UpdatedAt     time.Time                `json:"updated_at"`
	Event         *customerOrderEventDTO   `json:"event,omitempty"`
	Venue         *customerOrderVenueDTO   `json:"venue,omitempty"`
	Payment       *customerOrderPaymentDTO `json:"payment,omitempty"`
	Refund        *customerOrderRefundDTO  `json:"refund,omitempty"`
	OrderItems    []customerOrderItemDTO   `json:"order_items"`
}

type customerOrderDetailDTO struct {
	customerOrderSummaryDTO
	Tickets []customerOrderTicketDTO `json:"tickets"`
}

type customerOrderListResponse struct {
	Message    string                    `json:"message"`
	Data       []customerOrderSummaryDTO `json:"data"`
	Pagination paginationMeta            `json:"pagination"`
}

type customerOrderDetailResponse struct {
	Message string                  `json:"message"`
	Data    *customerOrderDetailDTO `json:"data,omitempty"`
}

var (
	errOrderTicketNotFound    = errors.New("tiket event tidak ditemukan")
	errOrderEventNotFound     = errors.New("konser tidak ditemukan")
	errOrderDifferentEvents   = errors.New("semua tiket dalam satu pesanan harus berasal dari event yang sama")
	errOrderEventNotActive    = errors.New("konser belum atau sudah tidak menerima pemesanan")
	errOrderSalesClosed       = errors.New("penjualan tiket konser belum dibuka")
	errOrderInsufficientQuota = errors.New("kuota tiket tidak mencukupi")
	errOrderAmountOverflow    = errors.New("perhitungan total harga melebihi batas maksimum")
)

func safeMulInt64(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, errOrderAmountOverflow
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	if a > math.MaxInt64/b {
		return 0, errOrderAmountOverflow
	}
	return a * b, nil
}

func safeAddInt64(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, errOrderAmountOverflow
	}
	if a > math.MaxInt64-b {
		return 0, errOrderAmountOverflow
	}
	return a + b, nil
}

// calculateOrderAdminFee menghitung admin fee 5% dari subtotal dalam bilangan bulat Rupiah
// dengan pembulatan setengah ke atas (half-up) tanpa menggunakan float64.
func calculateOrderAdminFee(subtotal int64) int64 {
	if subtotal <= 0 {
		return 0
	}
	fee := subtotal / 20
	if subtotal%20 >= 10 {
		fee++
	}
	return fee
}

func generateOrderCode(now time.Time) (string, error) {
	randBytes := make([]byte, 4)
	if _, err := rand.Read(randBytes); err != nil {
		return "", err
	}
	return fmt.Sprintf("FTX-%s-%s", now.UTC().Format("20060102"), strings.ToUpper(hex.EncodeToString(randBytes))), nil
}

func truncateUTF8Runes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func buildOrderItemTicketName(categoryName, areaName string) string {
	cat := strings.TrimSpace(categoryName)
	area := strings.TrimSpace(areaName)
	combined := cat
	if area != "" && cat != "" {
		combined = cat + " - " + area
	} else if combined == "" {
		combined = area
	}
	if combined == "" {
		combined = "Tiket Event"
	}
	return truncateUTF8Runes(combined, orderItemTicketNameMaxRune)
}

// CreateOrder - POST /api/orders (Protected, customer only)
func CreateOrder(c *fiber.Ctx) error {
	userID, userRole := getAuthUser(c)
	if userID <= 0 || userRole == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}
	if userRole != "customer" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya pengguna dengan role customer yang dapat membuat pesanan",
		})
	}

	req := new(createOrderRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	var currentUser *models.User
	if cu, ok := c.Locals("currentUser").(*models.User); ok && cu != nil {
		currentUser = cu
	}

	namaPemesan := strings.TrimSpace(req.NamaPemesan)
	if namaPemesan == "" && currentUser != nil {
		namaPemesan = strings.TrimSpace(currentUser.Nama)
	}
	if namaPemesan == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nama_pemesan wajib diisi",
		})
	}
	if utf8.RuneCountInString(namaPemesan) > 150 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nama_pemesan maksimal 150 karakter",
		})
	}

	emailPemesan := strings.ToLower(strings.TrimSpace(req.EmailPemesan))
	if emailPemesan == "" && currentUser != nil {
		emailPemesan = strings.ToLower(strings.TrimSpace(currentUser.Email))
	}
	if emailPemesan == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "email_pemesan wajib diisi",
		})
	}
	if !isValidEmail(emailPemesan) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format email_pemesan tidak valid",
		})
	}
	if utf8.RuneCountInString(emailPemesan) > 150 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "email_pemesan maksimal 150 karakter",
		})
	}

	noHP := strings.TrimSpace(req.NoHP)
	if noHP == "" && currentUser != nil && currentUser.NoHP != nil {
		noHP = strings.TrimSpace(*currentUser.NoHP)
	}
	if noHP == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "no_hp wajib diisi",
		})
	}
	if !isValidPhone(noHP) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format no_hp tidak valid (minimal 10-15 digit angka)",
		})
	}
	if utf8.RuneCountInString(noHP) > 20 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "no_hp maksimal 20 karakter",
		})
	}

	if len(req.Items) == 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "items wajib diisi minimal satu tiket",
		})
	}

	seenTickets := make(map[int64]bool, len(req.Items))
	sortedItems := make([]createOrderItemRequest, len(req.Items))
	copy(sortedItems, req.Items)

	for _, item := range sortedItems {
		if item.EventTicketID <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "event_ticket_id harus lebih dari 0",
			})
		}
		if item.Quantity <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "quantity harus lebih dari 0",
			})
		}
		if seenTickets[item.EventTicketID] {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "event_ticket_id tidak boleh duplikat dalam satu pesanan",
			})
		}
		seenTickets[item.EventTicketID] = true
	}

	sort.Slice(sortedItems, func(i, j int) bool {
		return sortedItems[i].EventTicketID < sortedItems[j].EventTicketID
	})

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var createdOrder models.Order
	var createdItems []models.OrderItem

	err := config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		type preparedItem struct {
			ticket   models.EventTicket
			quantity int
			subtotal int64
		}

		prepared := make([]preparedItem, 0, len(sortedItems))
		var targetEventID int
		var orderSubtotal int64

		for _, reqItem := range sortedItems {
			var ticket models.EventTicket
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ?", reqItem.EventTicketID).
				First(&ticket).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errOrderTicketNotFound
				}
				return err
			}

			if targetEventID == 0 {
				targetEventID = ticket.EventID
			} else if ticket.EventID != targetEventID {
				return errOrderDifferentEvents
			}

			available := int64(ticket.Kuota) - int64(ticket.Terjual)
			if available < int64(reqItem.Quantity) {
				return errOrderInsufficientQuota
			}

			itemSubtotal, err := safeMulInt64(ticket.Harga, int64(reqItem.Quantity))
			if err != nil {
				return err
			}
			orderSubtotal, err = safeAddInt64(orderSubtotal, itemSubtotal)
			if err != nil {
				return err
			}

			prepared = append(prepared, preparedItem{
				ticket:   ticket,
				quantity: reqItem.Quantity,
				subtotal: itemSubtotal,
			})
		}

		var event models.Event
		if err := tx.First(&event, targetEventID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errOrderEventNotFound
			}
			return err
		}

		statusLower := strings.ToLower(strings.TrimSpace(event.Status))
		if statusLower != "upcoming" && statusLower != "ongoing" {
			return errOrderEventNotActive
		}
		if !event.PenjualanDibuka {
			return errOrderSalesClosed
		}

		createdItems = make([]models.OrderItem, 0, len(prepared))
		for _, p := range prepared {
			var category models.TicketCategory
			if err := tx.First(&category, p.ticket.KategoriID).Error; err != nil {
				return err
			}

			var venueArea models.VenueArea
			if err := tx.First(&venueArea, p.ticket.VenueAreaID).Error; err != nil {
				return err
			}

			res := tx.Model(&models.EventTicket{}).
				Where("id = ? AND terjual + ? <= kuota", p.ticket.ID, p.quantity).
				Update("terjual", gorm.Expr("terjual + ?", p.quantity))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errOrderInsufficientQuota
			}

			createdItems = append(createdItems, models.OrderItem{
				EventTicketID: int64(p.ticket.ID),
				NamaTiket:     buildOrderItemTicketName(category.NamaKategori, venueArea.NamaArea),
				Harga:         models.Rupiah(p.ticket.Harga),
				Quantity:      p.quantity,
				Subtotal:      models.Rupiah(p.subtotal),
			})
		}

		adminFee := calculateOrderAdminFee(orderSubtotal)
		totalHarga, err := safeAddInt64(orderSubtotal, adminFee)
		if err != nil {
			return err
		}

		nowUTC := time.Now().UTC()
		expiredAt := nowUTC.Add(orderPendingExpiryDuration)
		kodeOrder, err := generateOrderCode(nowUTC)
		if err != nil {
			return err
		}

		uid := int64(userID)
		createdOrder = models.Order{
			KodeOrder:    kodeOrder,
			UserID:       &uid,
			NamaPemesan:  namaPemesan,
			EmailPemesan: emailPemesan,
			NoHP:         noHP,
			Subtotal:     models.Rupiah(orderSubtotal),
			AdminFee:     models.Rupiah(adminFee),
			TotalHarga:   models.Rupiah(totalHarga),
			Status:       "pending",
			ExpiredAt:    &expiredAt,
		}

		if err := tx.Create(&createdOrder).Error; err != nil {
			return err
		}

		for i := range createdItems {
			createdItems[i].OrderID = createdOrder.ID
		}
		if err := tx.Create(&createdItems).Error; err != nil {
			return err
		}

		createdOrder.OrderItems = createdItems
		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, errOrderTicketNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		case errors.Is(err, errOrderEventNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		case errors.Is(err, errOrderDifferentEvents):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Semua tiket dalam satu pesanan harus berasal dari event yang sama",
			})
		case errors.Is(err, errOrderAmountOverflow):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Jumlah atau total harga pesanan melebihi batas maksimum",
			})
		case errors.Is(err, errOrderEventNotActive):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Konser belum atau sudah tidak menerima pemesanan",
			})
		case errors.Is(err, errOrderSalesClosed):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Penjualan tiket konser belum dibuka",
			})
		case errors.Is(err, errOrderInsufficientQuota):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Kuota tiket tidak mencukupi",
			})
		case isUniqueConstraintError(err):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Terjadi konflik kode pesanan, silakan coba lagi",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal membuat pesanan",
			})
		}
	}

	return c.Status(fiber.StatusCreated).JSON(orderResponse{
		Message: "Order berhasil dibuat",
		Data:    &createdOrder,
	})
}

func requireCustomerOrderAuth(c *fiber.Ctx) (int64, int, string) {
	userID, userRole := getAuthUser(c)
	if userID <= 0 || userRole == "" {
		return 0, fiber.StatusUnauthorized, "Unauthorized: Sesi autentikasi tidak ditemukan"
	}
	if userRole != "customer" {
		return 0, fiber.StatusForbidden, "Forbidden: Hanya pengguna dengan role customer yang dapat mengakses pesanan"
	}
	return int64(userID), 0, ""
}

func parseOrderIDParam(c *fiber.Ctx) (int64, error) {
	id, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("ID order tidak valid")
	}
	return id, nil
}

func parseOrderPagination(c *fiber.Ctx) (int, int, int, error) {
	page := defaultOrderPage
	if rawPage := strings.TrimSpace(c.Query("page")); rawPage != "" {
		parsedPage, err := strconv.Atoi(rawPage)
		if err != nil || parsedPage <= 0 {
			return 0, 0, 0, errors.New("Parameter page harus berupa bilangan bulat positif")
		}
		page = parsedPage
	}

	limit := defaultOrderLimit
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsedLimit, err := strconv.Atoi(rawLimit)
		if err != nil || parsedLimit <= 0 {
			return 0, 0, 0, errors.New("Parameter limit harus berupa bilangan bulat positif")
		}
		if parsedLimit > maxOrderLimit {
			parsedLimit = maxOrderLimit
		}
		limit = parsedLimit
	}

	if page-1 > math.MaxInt/limit {
		return 0, 0, 0, errors.New("Parameter page terlalu besar")
	}

	offset := (page - 1) * limit
	return page, limit, offset, nil
}

func preloadCustomerOrderRelations(db *gorm.DB) *gorm.DB {
	return db.
		Preload("OrderItems", func(tx *gorm.DB) *gorm.DB {
			return tx.Order("id ASC")
		}).
		Preload("OrderItems.EventTicket", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, event_id, kategori_id, venue_area_id, harga")
		}).
		Preload("OrderItems.EventTicket.VenueArea", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama_area, tipe")
		}).
		Preload("OrderItems.EventTicket.Event", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama_konser, foto, tanggal_mulai, tanggal_selesai, status, venue_id")
		}).
		Preload("OrderItems.EventTicket.Event.Venue", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama, kota")
		})
}

func isNewerOrderPayment(candidate, current *models.Payment) bool {
	if candidate == nil {
		return false
	}
	if current == nil {
		return true
	}
	candTime := candidate.CreatedAt.UTC()
	currTime := current.CreatedAt.UTC()
	if candTime.After(currTime) {
		return true
	}
	if candTime.Before(currTime) {
		return false
	}
	return candidate.ID > current.ID
}

// attachLatestPaymentsToOrders memuat paling banyak satu payment terbaru per order berdasarkan
// created_at paling baru dan id terbesar sebagai penentu, agar tidak bergantung pada perilaku overwrite has-one GORM Preload.
func attachLatestPaymentsToOrders(db *gorm.DB, orders []models.Order) error {
	if len(orders) == 0 {
		return nil
	}

	orderIDSet := make(map[int64]bool, len(orders))
	orderIDs := make([]int64, 0, len(orders))
	for i := range orders {
		orders[i].Payment = nil
		if orders[i].ID > 0 && !orderIDSet[orders[i].ID] {
			orderIDSet[orders[i].ID] = true
			orderIDs = append(orderIDs, orders[i].ID)
		}
	}
	if len(orderIDs) == 0 {
		return nil
	}

	var payments []models.Payment
	if err := db.
		Select("id, order_id, metode_pembayaran, jumlah_bayar, status, payment_type, transaction_status, settlement_time, verified_at, created_at").
		Where("order_id IN ?", orderIDs).
		Order("created_at DESC, id DESC").
		Find(&payments).Error; err != nil {
		return err
	}

	latestByOrderID := make(map[int64]*models.Payment, len(orderIDs))
	for i := range payments {
		candidate := &payments[i]
		if isNewerOrderPayment(candidate, latestByOrderID[candidate.OrderID]) {
			latestByOrderID[candidate.OrderID] = candidate
		}
	}

	for i := range orders {
		if latest, ok := latestByOrderID[orders[i].ID]; ok {
			orders[i].Payment = latest
		}
	}
	return nil
}

func isNewerOrderRefund(candidate, current *models.Refund) bool {
	if candidate == nil {
		return false
	}
	if current == nil {
		return true
	}
	candTime := candidate.CreatedAt.UTC()
	currTime := current.CreatedAt.UTC()
	if candTime.After(currTime) {
		return true
	}
	if candTime.Before(currTime) {
		return false
	}
	return candidate.ID > current.ID
}

func buildCustomerOrderRefundDTO(r *models.Refund) *customerOrderRefundDTO {
	if r == nil {
		return nil
	}
	return &customerOrderRefundDTO{
		ID:                r.ID,
		RefundType:        r.RefundType,
		RefundChannel:     r.RefundChannel,
		RefundKey:         r.RefundKey,
		MidtransRefundID:  r.MidtransRefundID,
		TicketAmount:      r.TicketAmount,
		AdminFeeAmount:    r.AdminFeeAmount,
		TotalRefundAmount: r.TotalRefundAmount,
		Status:            r.Status,
		Reason:            r.Reason,
		ManualReference:   r.ManualReference,
		RequestedAt:       r.RequestedAt,
		ProcessedAt:       r.ProcessedAt,
	}
}

func attachLatestRefundsToOrders(db *gorm.DB, orders []models.Order) (map[int64]*customerOrderRefundDTO, error) {
	result := make(map[int64]*customerOrderRefundDTO)
	if len(orders) == 0 {
		return result, nil
	}

	orderIDSet := make(map[int64]bool, len(orders))
	orderIDs := make([]int64, 0, len(orders))
	for i := range orders {
		if orders[i].ID > 0 && !orderIDSet[orders[i].ID] {
			orderIDSet[orders[i].ID] = true
			orderIDs = append(orderIDs, orders[i].ID)
		}
	}
	if len(orderIDs) == 0 {
		return result, nil
	}

	var refunds []models.Refund
	if err := db.
		Select("id, order_id, refund_type, refund_channel, refund_key, midtrans_refund_id, ticket_amount, admin_fee_amount, total_refund_amount, status, reason, manual_reference, requested_at, processed_at, created_at").
		Where("order_id IN ?", orderIDs).
		Order("created_at DESC, id DESC").
		Find(&refunds).Error; err != nil {
		return nil, err
	}

	latestByOrderID := make(map[int64]*models.Refund, len(orderIDs))
	for i := range refunds {
		candidate := &refunds[i]
		if isNewerOrderRefund(candidate, latestByOrderID[candidate.OrderID]) {
			latestByOrderID[candidate.OrderID] = candidate
		}
	}

	for oid, latest := range latestByOrderID {
		result[oid] = buildCustomerOrderRefundDTO(latest)
	}
	return result, nil
}

func extractEventAndVenueFromOrderItems(items []models.OrderItem) (*customerOrderEventDTO, *customerOrderVenueDTO) {
	for _, item := range items {
		if item.EventTicket == nil || item.EventTicket.Event == nil {
			continue
		}
		ev := item.EventTicket.Event
		eventDTO := &customerOrderEventDTO{
			ID:             ev.ID,
			NamaKonser:     ev.NamaKonser,
			Foto:           ev.Foto,
			TanggalMulai:   ev.TanggalMulai,
			TanggalSelesai: ev.TanggalSelesai,
			Status:         ev.Status,
		}
		var venueDTO *customerOrderVenueDTO
		if ev.Venue != nil {
			eventDTO.NamaVenue = ev.Venue.Nama
			venueDTO = &customerOrderVenueDTO{
				ID:   ev.Venue.ID,
				Nama: ev.Venue.Nama,
				Kota: ev.Venue.Kota,
			}
		}
		return eventDTO, venueDTO
	}
	return nil, nil
}

func buildCustomerOrderSummaryDTO(order models.Order) customerOrderSummaryDTO {
	salesChannel := strings.TrimSpace(order.SalesChannel)
	if salesChannel == "" {
		salesChannel = "online"
	}

	paymentStatus := strings.ToLower(strings.TrimSpace(order.Status))
	if order.Payment != nil && strings.TrimSpace(order.Payment.Status) != "" {
		paymentStatus = strings.ToLower(strings.TrimSpace(order.Payment.Status))
	} else if paymentStatus == "paid" {
		paymentStatus = "verified"
	} else if paymentStatus == "" {
		paymentStatus = "pending"
	}

	var paymentDTO *customerOrderPaymentDTO
	if order.Payment != nil {
		paymentDTO = &customerOrderPaymentDTO{
			Status:            order.Payment.Status,
			MetodePembayaran:  order.Payment.MetodePembayaran,
			JumlahBayar:       order.Payment.JumlahBayar,
			PaymentType:       order.Payment.PaymentType,
			TransactionStatus: order.Payment.TransactionStatus,
			SettlementTime:    order.Payment.SettlementTime,
			VerifiedAt:        order.Payment.VerifiedAt,
		}
	}

	itemDTOs := make([]customerOrderItemDTO, 0, len(order.OrderItems))
	for _, item := range order.OrderItems {
		itemDTOs = append(itemDTOs, customerOrderItemDTO{
			ID:            item.ID,
			EventTicketID: item.EventTicketID,
			NamaTiket:     item.NamaTiket,
			Harga:         item.Harga,
			Quantity:      item.Quantity,
			Subtotal:      item.Subtotal,
		})
	}

	eventDTO, venueDTO := extractEventAndVenueFromOrderItems(order.OrderItems)

	return customerOrderSummaryDTO{
		ID:            order.ID,
		KodeOrder:     order.KodeOrder,
		NamaPemesan:   order.NamaPemesan,
		EmailPemesan:  order.EmailPemesan,
		NoHP:          order.NoHP,
		Subtotal:      order.Subtotal,
		AdminFee:      order.AdminFee,
		TotalHarga:    order.TotalHarga,
		Status:        order.Status,
		SalesChannel:  salesChannel,
		PaymentStatus: paymentStatus,
		ExpiredAt:     order.ExpiredAt,
		PaidAt:        order.PaidAt,
		CreatedAt:     order.CreatedAt,
		UpdatedAt:     order.UpdatedAt,
		Event:         eventDTO,
		Venue:         venueDTO,
		Payment:       paymentDTO,
		OrderItems:    itemDTOs,
	}
}

// GetMyOrders - GET /api/orders (Protected, customer only)
func GetMyOrders(c *fiber.Ctx) error {
	customerID, statusCode, errMsg := requireCustomerOrderAuth(c)
	if statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	page, limit, offset, err := parseOrderPagination(c)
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

	db := config.DB.WithContext(c.UserContext())

	var total int64
	if err := db.Model(&models.Order{}).
		Where("user_id = ?", customerID).
		Count(&total).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghitung total data order",
		})
	}

	var totalPages int64
	if total > 0 {
		totalPages = (total + int64(limit) - 1) / int64(limit)
	}

	if total == 0 {
		return c.JSON(customerOrderListResponse{
			Message: "Data order berhasil diambil",
			Data:    []customerOrderSummaryDTO{},
			Pagination: paginationMeta{
				Page:       page,
				Limit:      limit,
				Total:      0,
				TotalPages: 0,
			},
		})
	}

	var orders []models.Order
	if err := preloadCustomerOrderRelations(db).
		Where("user_id = ?", customerID).
		Order("created_at DESC, id DESC").
		Limit(limit).
		Offset(offset).
		Find(&orders).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data order",
		})
	}

	if err := attachLatestPaymentsToOrders(db, orders); err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data pembayaran order",
		})
	}

	refundsByOrderID, err := attachLatestRefundsToOrders(db, orders)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund order",
		})
	}

	result := make([]customerOrderSummaryDTO, 0, len(orders))
	for _, ord := range orders {
		summary := buildCustomerOrderSummaryDTO(ord)
		summary.Refund = refundsByOrderID[ord.ID]
		result = append(result, summary)
	}

	return c.JSON(customerOrderListResponse{
		Message: "Data order berhasil diambil",
		Data:    result,
		Pagination: paginationMeta{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

// GetMyOrderByID - GET /api/orders/:id (Protected, customer only)
func GetMyOrderByID(c *fiber.Ctx) error {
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

	db := config.DB.WithContext(c.UserContext())

	var order models.Order
	if err := preloadCustomerOrderRelations(db).
		Where("id = ? AND user_id = ?", orderID, customerID).
		First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Order tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail order",
		})
	}

	singleOrder := []models.Order{order}
	if err := attachLatestPaymentsToOrders(db, singleOrder); err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data pembayaran order",
		})
	}
	order = singleOrder[0]

	refundsByOrderID, err := attachLatestRefundsToOrders(db, singleOrder)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund order",
		})
	}
	orderRefund := refundsByOrderID[order.ID]

	ticketDTOs, err := buildOrderDetailTicketsDTO(db, order, orderRefund)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data tiket order",
		})
	}

	summary := buildCustomerOrderSummaryDTO(order)
	summary.Refund = orderRefund
	detail := customerOrderDetailDTO{
		customerOrderSummaryDTO: summary,
		Tickets:                 ticketDTOs,
	}

	return c.JSON(customerOrderDetailResponse{
		Message: "Detail order berhasil diambil",
		Data:    &detail,
	})
}

func buildOrderDetailTicketsDTO(db *gorm.DB, order models.Order, orderRefund *customerOrderRefundDTO) ([]customerOrderTicketDTO, error) {
	ticketDTOs := []customerOrderTicketDTO{}
	isPaidOrder := strings.EqualFold(strings.TrimSpace(order.Status), "paid")
	isCancelledPaidOrder := strings.EqualFold(strings.TrimSpace(order.Status), "cancelled") && (order.PaidAt != nil || orderRefund != nil)
	if (!isPaidOrder && !isCancelledPaidOrder) || len(order.OrderItems) == 0 {
		return ticketDTOs, nil
	}

	itemNamesByID := make(map[int64]string, len(order.OrderItems))
	itemAreaTypesByID := make(map[int64]string, len(order.OrderItems))
	itemIDs := make([]int64, 0, len(order.OrderItems))
	for _, item := range order.OrderItems {
		itemIDs = append(itemIDs, item.ID)
		itemNamesByID[item.ID] = item.NamaTiket
		if item.EventTicket != nil && item.EventTicket.VenueArea != nil {
			itemAreaTypesByID[item.ID] = item.EventTicket.VenueArea.Tipe
		}
	}

	var tickets []models.Ticket
	if err := db.Where("order_item_id IN ?", itemIDs).
		Preload("VenueSeat", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, venue_area_id, nomor_kursi, baris")
		}).
		Order("id ASC").
		Find(&tickets).Error; err != nil {
		return nil, err
	}

	ticketDTOs = make([]customerOrderTicketDTO, 0, len(tickets))
	for _, tk := range tickets {
		var nomorKursi *string
		var barisKursi *string
		if tk.VenueSeat != nil {
			nomorKursi = &tk.VenueSeat.NomorKursi
			barisKursi = tk.VenueSeat.Baris
		}
		qrToken := tk.QRToken
		if strings.EqualFold(strings.TrimSpace(tk.Status), "cancelled") || strings.EqualFold(strings.TrimSpace(order.Status), "cancelled") {
			qrToken = ""
		}
		ticketDTOs = append(ticketDTOs, customerOrderTicketDTO{
			ID:          tk.ID,
			OrderItemID: tk.OrderItemID,
			KodeTiket:   tk.KodeTiket,
			QRToken:     qrToken,
			Status:      tk.Status,
			IssuedAt:    tk.IssuedAt,
			UsedAt:      tk.UsedAt,
			NamaTiket:   itemNamesByID[tk.OrderItemID],
			VenueSeatID: tk.VenueSeatID,
			NomorKursi:  nomorKursi,
			BarisKursi:  barisKursi,
			TipeArea:    itemAreaTypesByID[tk.OrderItemID],
		})
	}
	return ticketDTOs, nil
}
