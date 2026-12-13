package controllers

import (
	"errors"
	"sort"
	"strings"
	"time"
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

var (
	errOfflineTicketEventMismatch    = errors.New("tiket event tidak termasuk dalam event yang dipilih")
	errOfflineOrderFreeNotSupported  = errors.New("tiket gratis belum didukung untuk offline order")
	errOfflineTicketCategoryNotFound = errors.New("kategori tiket tidak ditemukan")
	errOfflineVenueAreaNotFound      = errors.New("area venue tidak ditemukan")
)

var validOfflinePaymentMethods = map[string]bool{
	"cash":     true,
	"transfer": true,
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
