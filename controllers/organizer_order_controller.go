package controllers

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type createOfflineOrderRequest struct {
	EventID          int                      `json:"event_id"`
	NamaPemesan      string                   `json:"nama_pemesan"`
	EmailPemesan     string                   `json:"email_pemesan"`
	NoHP             string                   `json:"no_hp"`
	MetodePembayaran string                   `json:"metode_pembayaran"`
	Items            []createOrderItemRequest `json:"items"`
}

type offlineOrderResponse struct {
	Message string          `json:"message"`
	Data    *models.Order   `json:"data,omitempty"`
	Payment *models.Payment `json:"payment,omitempty"`
}

type confirmOfflinePaymentRequest struct {
	Notes *string `json:"notes" form:"notes"`
}

type confirmOfflinePaymentData struct {
	OrderID       int64  `json:"order_id"`
	Status        string `json:"status"`
	PaymentStatus string `json:"payment_status"`
	TotalTiket    int    `json:"total_tiket"`
}

type confirmOfflinePaymentResponse struct {
	Message string                     `json:"message"`
	Data    *confirmOfflinePaymentData `json:"data,omitempty"`
}

var (
	errOfflineTicketEventMismatch    = errors.New("tiket event tidak termasuk dalam event yang dipilih")
	errOfflineOrderFreeNotSupported  = errors.New("tiket gratis belum didukung untuk offline order")
	errOfflineTicketCategoryNotFound = errors.New("kategori tiket tidak ditemukan")
	errOfflineVenueAreaNotFound      = errors.New("area venue tidak ditemukan")

	errConfirmOrderNotFound        = errors.New("order tidak ditemukan")
	errConfirmOrderNotOffline      = errors.New("hanya order offline yang dapat dikonfirmasi melalui endpoint ini")
	errConfirmOrderNotPending      = errors.New("status order sudah tidak pending")
	errConfirmPaymentNotFound      = errors.New("data pembayaran order tidak ditemukan")
	errConfirmPaymentNotPending    = errors.New("status pembayaran sudah tidak pending")
	errConfirmPaymentMethodInvalid = errors.New("metode pembayaran tidak valid untuk konfirmasi offline")
	errConfirmOrderItemsEmpty      = errors.New("order tidak memiliki item tiket")
	errConfirmOrderItemInvalidQty  = errors.New("quantity item tiket harus lebih dari nol")
	errConfirmTicketsAlreadyIssued = errors.New("tiket untuk pesanan ini sudah pernah diterbitkan")
	errConfirmDuplicateTicketCode  = errors.New("terjadi konflik kode atau token tiket, silakan coba lagi")
)

var validOfflinePaymentMethods = map[string]bool{
	"cash":     true,
	"transfer": true,
}

var validOfflineOrderStatusFilters = map[string]bool{
	"pending":   true,
	"paid":      true,
	"cancelled": true,
	"expired":   true,
}

var offlineOrderAllowedOrgRoles = []string{"owner", "admin", "event_manager", "ticketing"}

// GetOrganizerOfflineOrders - GET /api/organizer/orders (Protected + AdminOrOrganizer)
func GetOrganizerOfflineOrders(c *fiber.Ctx) error {
	actorID, actorRole := getAuthUser(c)
	if actorID <= 0 || actorRole == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}
	if !middleware.IsGlobalAdmin(actorRole) && actorRole != "organizer" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Anda tidak memiliki izin untuk melihat daftar order offline",
		})
	}

	page, limit, offset, err := parseOrderPagination(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	statusParam := strings.ToLower(strings.TrimSpace(c.Query("status")))
	if statusParam != "" && !validOfflineOrderStatusFilters[statusParam] {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Parameter status tidak valid (pilih: pending, paid, cancelled, atau expired)",
		})
	}

	var eventIDFilter int
	if rawEventID := strings.TrimSpace(c.Query("event_id")); rawEventID != "" {
		parsedEventID, err := strconv.Atoi(rawEventID)
		if err != nil || parsedEventID <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Parameter event_id harus berupa bilangan bulat positif",
			})
		}
		eventIDFilter = parsedEventID
	}

	searchParam := strings.ToLower(strings.TrimSpace(c.Query("q")))

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	db := config.DB.WithContext(c.UserContext())

	var scopedOrganizerIDs []int
	if eventIDFilter > 0 {
		var filterEvent models.Event
		if err := db.First(&filterEvent, eventIDFilter).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
					Message: "Konser tidak ditemukan",
				})
			}
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memeriksa data konser",
			})
		}
		if statusCode, errMsg := authorizeEventTicketWrite(c, &filterEvent, offlineOrderAllowedOrgRoles...); statusCode != 0 {
			return c.Status(statusCode).JSON(models.ErrorResponse{
				Message: errMsg,
			})
		}
	} else if !middleware.IsGlobalAdmin(actorRole) {
		if err := db.Table("organizer_members").
			Joins("JOIN organizers ON organizers.id = organizer_members.organizer_id").
			Where(
				"organizer_members.user_id = ? AND LOWER(TRIM(organizer_members.status)) = ? AND LOWER(TRIM(organizers.status)) = ? AND LOWER(TRIM(organizer_members.role)) IN ?",
				actorID,
				"active",
				"active",
				offlineOrderAllowedOrgRoles,
			).
			Pluck("organizer_members.organizer_id", &scopedOrganizerIDs).Error; err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memeriksa data keanggotaan organizer",
			})
		}

		if len(scopedOrganizerIDs) == 0 {
			return c.JSON(customerOrderListResponse{
				Message: "Data order offline berhasil diambil",
				Data:    []customerOrderSummaryDTO{},
				Pagination: paginationMeta{
					Page:       page,
					Limit:      limit,
					Total:      0,
					TotalPages: 0,
				},
			})
		}
	}

	applyFilters := func(tx *gorm.DB) *gorm.DB {
		q := tx.Where("LOWER(TRIM(orders.sales_channel)) = ?", "offline")
		if statusParam != "" {
			q = q.Where("LOWER(TRIM(orders.status)) = ?", statusParam)
		}
		if eventIDFilter > 0 {
			q = q.Where(
				"EXISTS (SELECT 1 FROM order_items oi JOIN event_tickets et ON et.id = oi.event_ticket_id WHERE oi.order_id = orders.id AND et.event_id = ?)",
				eventIDFilter,
			)
		} else if !middleware.IsGlobalAdmin(actorRole) {
			q = q.Where(
				"EXISTS (SELECT 1 FROM order_items oi JOIN event_tickets et ON et.id = oi.event_ticket_id JOIN events ev ON ev.id = et.event_id WHERE oi.order_id = orders.id AND ev.organizer_id IN ?)",
				scopedOrganizerIDs,
			)
		}
		if searchParam != "" {
			pattern := "%" + searchParam + "%"
			q = q.Where(
				"(LOWER(orders.kode_order) LIKE ? OR LOWER(orders.nama_pemesan) LIKE ? OR LOWER(orders.email_pemesan) LIKE ? OR LOWER(orders.no_hp) LIKE ?)",
				pattern, pattern, pattern, pattern,
			)
		}
		return q
	}

	var total int64
	if err := applyFilters(db.Model(&models.Order{})).Count(&total).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghitung total data order offline",
		})
	}

	var totalPages int64
	if total > 0 {
		totalPages = (total + int64(limit) - 1) / int64(limit)
	}

	if total == 0 {
		return c.JSON(customerOrderListResponse{
			Message: "Data order offline berhasil diambil",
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
	if err := applyFilters(preloadCustomerOrderRelations(db)).
		Order("orders.created_at DESC, orders.id DESC").
		Limit(limit).
		Offset(offset).
		Find(&orders).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data order offline",
		})
	}

	if err := attachLatestPaymentsToOrders(db, orders); err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data pembayaran order offline",
		})
	}

	refundsByOrderID, err := attachLatestRefundsToOrders(db, orders)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund order offline",
		})
	}

	result := make([]customerOrderSummaryDTO, 0, len(orders))
	for _, ord := range orders {
		summary := buildCustomerOrderSummaryDTO(ord)
		summary.Refund = refundsByOrderID[ord.ID]
		result = append(result, summary)
	}

	return c.JSON(customerOrderListResponse{
		Message: "Data order offline berhasil diambil",
		Data:    result,
		Pagination: paginationMeta{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

// GetOrganizerOfflineOrderByID - GET /api/organizer/orders/:id (Protected + AdminOrOrganizer)
func GetOrganizerOfflineOrderByID(c *fiber.Ctx) error {
	actorID, actorRole := getAuthUser(c)
	if actorID <= 0 || actorRole == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}
	if !middleware.IsGlobalAdmin(actorRole) && actorRole != "organizer" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Anda tidak memiliki izin untuk melihat detail order offline",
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
		Where("id = ? AND LOWER(TRIM(sales_channel)) = ?", orderID, "offline").
		First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Order offline tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail order offline",
		})
	}

	event, err := resolveOrderEvent(db, order.OrderItems)
	if err != nil {
		switch {
		case errors.Is(err, errConfirmOrderItemsEmpty):
			if !middleware.IsGlobalAdmin(actorRole) {
				return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
					Message: "Forbidden: Event pemilik pesanan tidak dapat diverifikasi",
				})
			}
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Order tidak memiliki item tiket",
			})
		case errors.Is(err, errOrderTicketNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event pada order tidak ditemukan",
			})
		case errors.Is(err, errOrderEventNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memverifikasi event pemilik order",
			})
		}
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, event, offlineOrderAllowedOrgRoles...); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	singleOrder := []models.Order{order}
	if err := attachLatestPaymentsToOrders(db, singleOrder); err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data pembayaran order offline",
		})
	}
	order = singleOrder[0]

	refundsByOrderID, err := attachLatestRefundsToOrders(db, singleOrder)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund order offline",
		})
	}
	orderRefund := refundsByOrderID[order.ID]

	ticketDTOs, err := buildOrderDetailTicketsDTO(db, order, orderRefund)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data tiket order offline",
		})
	}

	summary := buildCustomerOrderSummaryDTO(order)
	summary.Refund = orderRefund
	detail := customerOrderDetailDTO{
		customerOrderSummaryDTO: summary,
		Tickets:                 ticketDTOs,
	}

	return c.JSON(customerOrderDetailResponse{
		Message: "Detail order offline berhasil diambil",
		Data:    &detail,
	})
}

// CreateOfflineOrder - POST /api/organizer/orders (Protected + AdminOrOrganizer)
func CreateOfflineOrder(c *fiber.Ctx) error {
	actorID, actorRole := getAuthUser(c)
	if actorID <= 0 || actorRole == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}
	if !middleware.IsGlobalAdmin(actorRole) && actorRole != "organizer" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Anda tidak memiliki izin untuk membuat order offline",
		})
	}

	req := new(createOfflineOrderRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.EventID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "event_id wajib diisi dan harus lebih dari 0",
		})
	}

	namaPemesan := strings.TrimSpace(req.NamaPemesan)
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

	metodePembayaran := strings.ToLower(strings.TrimSpace(req.MetodePembayaran))
	if !validOfflinePaymentMethods[metodePembayaran] {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "metode_pembayaran wajib diisi dengan pilihan: cash atau transfer",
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

	var event models.Event
	if err := config.DB.WithContext(c.UserContext()).First(&event, req.EventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data konser",
		})
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, &event, "owner", "admin", "event_manager", "ticketing"); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	var createdOrder models.Order
	var createdPayment models.Payment

	err := config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		var txEvent models.Event
		if err := tx.First(&txEvent, req.EventID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errOrderEventNotFound
			}
			return err
		}

		statusLower := strings.ToLower(strings.TrimSpace(txEvent.Status))
		if statusLower != "upcoming" && statusLower != "ongoing" {
			return errOrderEventNotActive
		}
		if !txEvent.PenjualanDibuka {
			return errOrderSalesClosed
		}

		type preparedItem struct {
			ticket   models.EventTicket
			quantity int
			subtotal int64
		}

		prepared := make([]preparedItem, 0, len(sortedItems))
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

			if ticket.EventID != req.EventID {
				return errOfflineTicketEventMismatch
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

		adminFee := calculateOrderAdminFee(orderSubtotal)
		totalHarga, err := safeAddInt64(orderSubtotal, adminFee)
		if err != nil {
			return err
		}

		// Constraint DB payments mengharuskan jumlah_bayar > 0 sehingga tiket gratis belum didukung.
		if totalHarga <= 0 {
			return errOfflineOrderFreeNotSupported
		}

		createdItems := make([]models.OrderItem, 0, len(prepared))
		for _, p := range prepared {
			var category models.TicketCategory
			if err := tx.First(&category, p.ticket.KategoriID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errOfflineTicketCategoryNotFound
				}
				return err
			}

			var venueArea models.VenueArea
			if err := tx.First(&venueArea, p.ticket.VenueAreaID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errOfflineVenueAreaNotFound
				}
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

		nowUTC := time.Now().UTC()
		kodeOrder, err := generateOrderCode(nowUTC)
		if err != nil {
			return err
		}

		createdByID := int64(actorID)
		createdOrder = models.Order{
			KodeOrder:    kodeOrder,
			UserID:       nil,
			NamaPemesan:  namaPemesan,
			EmailPemesan: emailPemesan,
			NoHP:         noHP,
			Subtotal:     models.Rupiah(orderSubtotal),
			AdminFee:     models.Rupiah(adminFee),
			TotalHarga:   models.Rupiah(totalHarga),
			Status:       "pending",
			SalesChannel: "offline",
			CreatedBy:    &createdByID,
			ExpiredAt:    nil,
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

		createdPayment = models.Payment{
			OrderID:          createdOrder.ID,
			MetodePembayaran: metodePembayaran,
			JumlahBayar:      models.Rupiah(totalHarga),
			Status:           "pending",
		}
		if err := tx.Create(&createdPayment).Error; err != nil {
			return err
		}

		createdOrder.OrderItems = createdItems
		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, errOrderEventNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		case errors.Is(err, errOrderTicketNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		case errors.Is(err, errOfflineTicketEventMismatch):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Tiket event tidak termasuk dalam event yang dipilih",
			})
		case errors.Is(err, errOfflineTicketCategoryNotFound):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kategori tiket tidak ditemukan",
			})
		case errors.Is(err, errOfflineVenueAreaNotFound):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		case errors.Is(err, errOfflineOrderFreeNotSupported):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Tiket gratis belum didukung untuk offline order",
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
				Message: "Gagal membuat pesanan offline",
			})
		}
	}

	return c.Status(fiber.StatusCreated).JSON(offlineOrderResponse{
		Message: "Order offline berhasil dibuat",
		Data:    &createdOrder,
		Payment: &createdPayment,
	})
}

func generateTicketCode(now time.Time) (string, error) {
	randBytes := make([]byte, 8)
	if _, err := rand.Read(randBytes); err != nil {
		return "", err
	}
	return fmt.Sprintf("TIX-%s-%s", now.UTC().Format("20060102"), strings.ToUpper(hex.EncodeToString(randBytes))), nil
}

func generateUUIDv4() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func parseConfirmOfflinePaymentNotes(c *fiber.Ctx) (*string, error) {
	if len(bytes.TrimSpace(c.Body())) == 0 {
		return nil, nil
	}

	req := new(confirmOfflinePaymentRequest)
	if err := c.BodyParser(req); err != nil {
		return nil, errors.New("Format request tidak valid")
	}
	if req.Notes == nil {
		return nil, nil
	}

	trimmed := strings.TrimSpace(*req.Notes)
	if trimmed == "" {
		return nil, nil
	}
	return &trimmed, nil
}

func resolveOrderEvent(db *gorm.DB, orderItems []models.OrderItem) (*models.Event, error) {
	if len(orderItems) == 0 {
		return nil, errConfirmOrderItemsEmpty
	}

	ticketIDSet := make(map[int64]bool, len(orderItems))
	ticketIDs := make([]int64, 0, len(orderItems))
	for _, item := range orderItems {
		if item.Quantity <= 0 {
			return nil, errConfirmOrderItemInvalidQty
		}
		if item.EventTicketID <= 0 {
			return nil, errOrderTicketNotFound
		}
		if !ticketIDSet[item.EventTicketID] {
			ticketIDSet[item.EventTicketID] = true
			ticketIDs = append(ticketIDs, item.EventTicketID)
		}
	}

	var eventTickets []models.EventTicket
	if err := db.Where("id IN ?", ticketIDs).Find(&eventTickets).Error; err != nil {
		return nil, err
	}

	ticketsByID := make(map[int64]models.EventTicket, len(eventTickets))
	for _, et := range eventTickets {
		ticketsByID[int64(et.ID)] = et
	}

	targetEventID := 0
	for _, item := range orderItems {
		et, ok := ticketsByID[item.EventTicketID]
		if !ok {
			return nil, errOrderTicketNotFound
		}
		if targetEventID == 0 {
			targetEventID = et.EventID
		} else if et.EventID != targetEventID {
			return nil, errOrderDifferentEvents
		}
	}

	var event models.Event
	if err := db.First(&event, targetEventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errOrderEventNotFound
		}
		return nil, err
	}

	return &event, nil
}

func buildTicketsForOrderItems(orderItems []models.OrderItem, issuedAt time.Time) ([]models.Ticket, error) {
	return buildTicketsForOrderItemsWithSeats(orderItems, issuedAt, nil)
}

func buildTicketsForOrderItemsWithSeats(orderItems []models.OrderItem, issuedAt time.Time, seatQueues map[int64][]int64) ([]models.Ticket, error) {
	var totalCountInt64 int64
	for _, item := range orderItems {
		if item.Quantity <= 0 {
			return nil, errConfirmOrderItemInvalidQty
		}
		var err error
		totalCountInt64, err = safeAddInt64(totalCountInt64, int64(item.Quantity))
		if err != nil {
			return nil, err
		}
	}
	if totalCountInt64 > int64(^uint(0)>>1) {
		return nil, errOrderAmountOverflow
	}
	totalCount := int(totalCountInt64)

	tickets := make([]models.Ticket, 0, totalCount)
	usedCodes := make(map[string]bool, totalCount)
	usedTokens := make(map[string]bool, totalCount)

	for _, item := range orderItems {
		for i := 0; i < item.Quantity; i++ {
			var kode string
			for attempt := 0; attempt < 5; attempt++ {
				candidate, err := generateTicketCode(issuedAt)
				if err != nil {
					return nil, err
				}
				if !usedCodes[candidate] {
					kode = candidate
					usedCodes[candidate] = true
					break
				}
			}
			if kode == "" {
				return nil, errConfirmDuplicateTicketCode
			}

			var qrToken string
			for attempt := 0; attempt < 5; attempt++ {
				candidate, err := generateUUIDv4()
				if err != nil {
					return nil, err
				}
				if !usedTokens[candidate] {
					qrToken = candidate
					usedTokens[candidate] = true
					break
				}
			}
			if qrToken == "" {
				return nil, errConfirmDuplicateTicketCode
			}

			var seatIDPtr *int64
			if seatQueues != nil {
				if queue := seatQueues[item.EventTicketID]; len(queue) > 0 {
					sid := queue[0]
					seatQueues[item.EventTicketID] = queue[1:]
					seatIDPtr = &sid
				}
			}

			issuedAtCopy := issuedAt
			tickets = append(tickets, models.Ticket{
				OrderItemID: item.ID,
				VenueSeatID: seatIDPtr,
				KodeTiket:   kode,
				QRToken:     qrToken,
				Status:      "valid",
				IssuedAt:    &issuedAtCopy,
			})
		}
	}

	return tickets, nil
}

func splitNaturalChunks(s string) []string {
	if s == "" {
		return nil
	}
	var chunks []string
	var cur strings.Builder
	curIsDigit := unicode.IsDigit(rune(s[0]))
	for _, r := range s {
		isDigit := unicode.IsDigit(r)
		if isDigit != curIsDigit {
			chunks = append(chunks, cur.String())
			cur.Reset()
			curIsDigit = isDigit
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

func compareNaturalStrings(a, b string) int {
	ac := splitNaturalChunks(strings.ToLower(strings.TrimSpace(a)))
	bc := splitNaturalChunks(strings.ToLower(strings.TrimSpace(b)))
	n := len(ac)
	if len(bc) < n {
		n = len(bc)
	}
	for i := 0; i < n; i++ {
		if ac[i] == bc[i] {
			continue
		}
		an, aErr := strconv.Atoi(ac[i])
		bn, bErr := strconv.Atoi(bc[i])
		if aErr == nil && bErr == nil {
			if an < bn {
				return -1
			}
			if an > bn {
				return 1
			}
		}
		if ac[i] < bc[i] {
			return -1
		}
		return 1
	}
	if len(ac) < len(bc) {
		return -1
	}
	if len(ac) > len(bc) {
		return 1
	}
	return 0
}

func compareVenueSeatsNatural(a, b models.VenueSeat) bool {
	barisA := ""
	if a.Baris != nil {
		barisA = strings.TrimSpace(*a.Baris)
	}
	barisB := ""
	if b.Baris != nil {
		barisB = strings.TrimSpace(*b.Baris)
	}
	if (barisA == "") != (barisB == "") {
		return barisA != ""
	}
	if cmp := compareNaturalStrings(barisA, barisB); cmp != 0 {
		return cmp < 0
	}
	if cmp := compareNaturalStrings(a.NomorKursi, b.NomorKursi); cmp != 0 {
		return cmp < 0
	}
	return a.ID < b.ID
}

// allocateAutoSeatsInTx mengunci event_tickets terkait dan memilih kursi tersedia secara berurutan
// dari venue_seats untuk area bertipe seating. Jika venue_seats belum terisi/habis atau area standing,
// tiket tetap diterbitkan tanpa seat_id agar transaksi lunas tidak gagal.
func allocateAutoSeatsInTx(tx *gorm.DB, orderItems []models.OrderItem) (map[int64][]int64, error) {
	if tx == nil || len(orderItems) == 0 {
		return nil, nil
	}

	neededByEventTicket := make(map[int64]int)
	eventTicketIDSet := make(map[int64]bool)
	eventTicketIDs := make([]int64, 0, len(orderItems))
	for _, item := range orderItems {
		if item.EventTicketID <= 0 || item.Quantity <= 0 {
			continue
		}
		neededByEventTicket[item.EventTicketID] += item.Quantity
		if !eventTicketIDSet[item.EventTicketID] {
			eventTicketIDSet[item.EventTicketID] = true
			eventTicketIDs = append(eventTicketIDs, item.EventTicketID)
		}
	}
	if len(eventTicketIDs) == 0 {
		return nil, nil
	}
	sort.Slice(eventTicketIDs, func(i, j int) bool { return eventTicketIDs[i] < eventTicketIDs[j] })

	var eventTickets []models.EventTicket
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id IN ?", eventTicketIDs).
		Order("id ASC").
		Find(&eventTickets).Error; err != nil {
		return nil, err
	}
	if len(eventTickets) == 0 {
		return nil, nil
	}

	areaIDSet := make(map[int64]bool, len(eventTickets))
	areaIDs := make([]int64, 0, len(eventTickets))
	for _, et := range eventTickets {
		if et.VenueAreaID > 0 && !areaIDSet[et.VenueAreaID] {
			areaIDSet[et.VenueAreaID] = true
			areaIDs = append(areaIDs, et.VenueAreaID)
		}
	}
	if len(areaIDs) == 0 {
		return nil, nil
	}

	var venueAreas []models.VenueArea
	if err := tx.Where("id IN ?", areaIDs).Find(&venueAreas).Error; err != nil {
		return nil, err
	}
	areasByID := make(map[int64]models.VenueArea, len(venueAreas))
	for _, area := range venueAreas {
		areasByID[area.ID] = area
	}

	seatQueues := make(map[int64][]int64)
	for _, et := range eventTickets {
		area, ok := areasByID[et.VenueAreaID]
		if !ok || strings.ToLower(strings.TrimSpace(area.Tipe)) != "seating" {
			continue
		}
		needed := neededByEventTicket[int64(et.ID)]
		if needed <= 0 {
			continue
		}

		var areaSeats []models.VenueSeat
		if err := tx.Where("venue_area_id = ?", et.VenueAreaID).
			Order("id ASC").
			Find(&areaSeats).Error; err != nil {
			return nil, err
		}
		if len(areaSeats) == 0 {
			continue
		}

		var occupiedSeatIDs []int64
		if err := tx.Model(&models.Ticket{}).
			Joins("JOIN order_items ON order_items.id = tickets.order_item_id").
			Where("order_items.event_ticket_id = ? AND tickets.venue_seat_id IS NOT NULL AND tickets.status <> ?", int64(et.ID), "cancelled").
			Pluck("tickets.venue_seat_id", &occupiedSeatIDs).Error; err != nil {
			return nil, err
		}
		occupied := make(map[int64]bool, len(occupiedSeatIDs))
		for _, sid := range occupiedSeatIDs {
			occupied[sid] = true
		}

		available := make([]models.VenueSeat, 0, len(areaSeats))
		for _, s := range areaSeats {
			if !occupied[s.ID] {
				available = append(available, s)
			}
		}
		if len(available) == 0 {
			continue
		}

		sort.Slice(available, func(i, j int) bool {
			return compareVenueSeatsNatural(available[i], available[j])
		})

		take := needed
		if len(available) < take {
			take = len(available)
		}
		assignedIDs := make([]int64, take)
		for i := 0; i < take; i++ {
			assignedIDs[i] = available[i].ID
		}
		seatQueues[int64(et.ID)] = assignedIDs
	}

	return seatQueues, nil
}

func hasExistingOrderTicketsInTx(tx *gorm.DB, orderItems []models.OrderItem) (bool, error) {
	if len(orderItems) == 0 {
		return false, errConfirmOrderItemsEmpty
	}

	orderItemIDs := make([]int64, len(orderItems))
	for i, item := range orderItems {
		orderItemIDs[i] = item.ID
	}

	var existingTicketCount int64
	if err := tx.Model(&models.Ticket{}).
		Where("order_item_id IN ?", orderItemIDs).
		Count(&existingTicketCount).Error; err != nil {
		return false, err
	}
	return existingTicketCount > 0, nil
}

func createOrderTicketsInTx(tx *gorm.DB, orderItems []models.OrderItem, issuedAt time.Time) (int, error) {
	seatQueues, err := allocateAutoSeatsInTx(tx, orderItems)
	if err != nil {
		return 0, err
	}
	ticketsToCreate, err := buildTicketsForOrderItemsWithSeats(orderItems, issuedAt, seatQueues)
	if err != nil {
		return 0, err
	}
	if err := tx.CreateInBatches(&ticketsToCreate, 500).Error; err != nil {
		return 0, err
	}
	return len(ticketsToCreate), nil
}

// issueOrderTicketsIdempotentInTx menerbitkan tiket sejumlah quantity orderItems
// hanya jika belum ada tiket yang pernah diterbitkan untuk orderItems tersebut.
func issueOrderTicketsIdempotentInTx(tx *gorm.DB, orderItems []models.OrderItem, issuedAt time.Time) (int, error) {
	exists, err := hasExistingOrderTicketsInTx(tx, orderItems)
	if err != nil {
		return 0, err
	}
	if exists {
		return 0, nil
	}
	return createOrderTicketsInTx(tx, orderItems, issuedAt)
}

// ConfirmOfflineOrderPayment - POST /api/organizer/orders/:id/confirm-payment (Protected + AdminOrOrganizer)
func ConfirmOfflineOrderPayment(c *fiber.Ctx) error {
	actorID, actorRole := getAuthUser(c)
	if actorID <= 0 || actorRole == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}
	if !middleware.IsGlobalAdmin(actorRole) && actorRole != "organizer" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Anda tidak memiliki izin untuk mengonfirmasi pembayaran offline",
		})
	}

	orderID, err := parseOrderIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	notes, err := parseConfirmOfflinePaymentNotes(c)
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

	ctxDB := config.DB.WithContext(c.UserContext())

	var order models.Order
	if err := ctxDB.First(&order, orderID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Order tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data order",
		})
	}

	var preOrderItems []models.OrderItem
	if err := ctxDB.Where("order_id = ?", order.ID).Order("id ASC").Find(&preOrderItems).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil item order",
		})
	}

	event, err := resolveOrderEvent(ctxDB, preOrderItems)
	if err != nil {
		switch {
		case errors.Is(err, errConfirmOrderItemsEmpty):
			if !middleware.IsGlobalAdmin(actorRole) {
				return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
					Message: "Forbidden: Event pemilik pesanan tidak dapat diverifikasi",
				})
			}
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
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memverifikasi event pemilik order",
			})
		}
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, event, "owner", "admin", "event_manager", "ticketing"); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	if _, err := validateEventStatusForPaymentCompletion(event); err != nil {
		return respondConfirmOfflinePaymentError(c, err)
	}

	totalTiket := 0

	err = ctxDB.Transaction(func(tx *gorm.DB) error {
		// 1. Lock row order
		var lockedOrder models.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&lockedOrder, orderID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errConfirmOrderNotFound
			}
			return err
		}

		// 2. Validasi ulang sales_channel dan status order
		if strings.ToLower(strings.TrimSpace(lockedOrder.SalesChannel)) != "offline" {
			return errConfirmOrderNotOffline
		}
		if strings.ToLower(strings.TrimSpace(lockedOrder.Status)) != "pending" {
			return errConfirmOrderNotPending
		}

		// 3. Lock row payment
		var lockedPayment models.Payment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_id = ?", lockedOrder.ID).
			Order("id ASC").
			First(&lockedPayment).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errConfirmPaymentNotFound
			}
			return err
		}

		// 4. Validasi ulang status payment dan metode pembayaran
		if strings.ToLower(strings.TrimSpace(lockedPayment.Status)) != "pending" {
			return errConfirmPaymentNotPending
		}
		metode := strings.ToLower(strings.TrimSpace(lockedPayment.MetodePembayaran))
		if !validOfflinePaymentMethods[metode] {
			return errConfirmPaymentMethodInvalid
		}

		// 5. Ambil seluruh order items dan validasi ulang kesamaan event
		var orderItems []models.OrderItem
		if err := tx.Where("order_id = ?", lockedOrder.ID).Order("id ASC").Find(&orderItems).Error; err != nil {
			return err
		}
		txEvent, err := resolveOrderEvent(tx, orderItems)
		if err != nil {
			return err
		}
		if txEvent.ID != event.ID {
			return errOrderDifferentEvents
		}
		if _, err := validateEventStatusForPaymentCompletion(txEvent); err != nil {
			return err
		}

		// 6. Pastikan tiket belum pernah diterbitkan
		ticketsExists, err := hasExistingOrderTicketsInTx(tx, orderItems)
		if err != nil {
			return err
		}
		if ticketsExists {
			return errConfirmTicketsAlreadyIssued
		}

		nowUTC := time.Now().UTC()
		verifierID := int64(actorID)

		// 7. Update payment menjadi verified & 8. Simpan notes ke kolom payments.notes jika tersedia
		paymentUpdates := map[string]interface{}{
			"status":      "verified",
			"verified_by": verifierID,
			"verified_at": nowUTC,
			"updated_at":  nowUTC,
		}
		if notes != nil {
			paymentUpdates["notes"] = *notes
		}

		payRes := tx.Model(&models.Payment{}).
			Where("id = ? AND status = ?", lockedPayment.ID, "pending").
			Updates(paymentUpdates)
		if payRes.Error != nil {
			return payRes.Error
		}
		if payRes.RowsAffected != 1 {
			return errConfirmPaymentNotPending
		}

		// 8. Update order menjadi paid
		orderRes := tx.Model(&models.Order{}).
			Where("id = ? AND status = ? AND sales_channel = ?", lockedOrder.ID, "pending", "offline").
			Updates(map[string]interface{}{
				"status":     "paid",
				"paid_at":    nowUTC,
				"updated_at": nowUTC,
			})
		if orderRes.Error != nil {
			return orderRes.Error
		}
		if orderRes.RowsAffected != 1 {
			return errConfirmOrderNotPending
		}

		// 9. Terbitkan tiket sebanyak quantity tiap order_item
		issuedCount, err := createOrderTicketsInTx(tx, orderItems, nowUTC)
		if err != nil {
			return err
		}

		totalTiket = issuedCount
		return nil
	})

	if err != nil {
		return respondConfirmOfflinePaymentError(c, err)
	}

	return c.Status(fiber.StatusOK).JSON(confirmOfflinePaymentResponse{
		Message: "Pembayaran berhasil dikonfirmasi dan tiket berhasil diterbitkan",
		Data: &confirmOfflinePaymentData{
			OrderID:       orderID,
			Status:        "paid",
			PaymentStatus: "verified",
			TotalTiket:    totalTiket,
		},
	})
}

func respondConfirmOfflinePaymentError(c *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, errConfirmOrderNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Order tidak ditemukan",
		})
	case errors.Is(err, errConfirmPaymentNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Data pembayaran order tidak ditemukan",
		})
	case errors.Is(err, errOrderTicketNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Tiket event pada order tidak ditemukan",
		})
	case errors.Is(err, errOrderEventNotFound):
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Konser tidak ditemukan",
		})
	case errors.Is(err, errConfirmOrderNotOffline):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Hanya order offline yang dapat dikonfirmasi melalui endpoint ini",
		})
	case errors.Is(err, errConfirmOrderNotPending):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Order tidak berstatus pending dan tidak dapat dikonfirmasi",
		})
	case errors.Is(err, errConfirmPaymentNotPending):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Pembayaran tidak berstatus pending",
		})
	case errors.Is(err, errConfirmPaymentMethodInvalid):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Metode pembayaran hanya boleh cash atau transfer untuk konfirmasi offline",
		})
	case errors.Is(err, errPaymentEventCancelled):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Pembayaran tidak dapat dikonfirmasi karena event sudah dibatalkan",
		})
	case errors.Is(err, errPaymentEventDraft):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Pembayaran tidak dapat dikonfirmasi karena event masih berstatus draft",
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
	case errors.Is(err, errConfirmTicketsAlreadyIssued):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Tiket untuk pesanan ini sudah pernah diterbitkan",
		})
	case errors.Is(err, errConfirmDuplicateTicketCode), isUniqueConstraintError(err):
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Terjadi konflik kode atau token tiket, silakan coba lagi",
		})
	default:
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengonfirmasi pembayaran dan menerbitkan tiket",
		})
	}
}
