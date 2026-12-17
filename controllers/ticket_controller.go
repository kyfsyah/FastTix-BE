package controllers

import (
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
)

type customerTicketItemDTO struct {
	ID             int64      `json:"id"`
	OrderID        int64      `json:"order_id"`
	OrderItemID    int64      `json:"order_item_id"`
	VenueSeatID    *int64     `json:"venue_seat_id,omitempty"`
	NomorKursi     *string    `json:"nomor_kursi,omitempty"`
	BarisKursi     *string    `json:"baris_kursi,omitempty"`
	TipeArea       string     `json:"tipe_area,omitempty"`
	KodeOrder      string     `json:"kode_order,omitempty"`
	KodeTiket      string     `json:"kode_tiket"`
	QRToken        string     `json:"qr_token"`
	Status         string     `json:"status"`
	IssuedAt       *time.Time `json:"issued_at,omitempty"`
	UsedAt         *time.Time `json:"used_at,omitempty"`
	NamaTiket      string                  `json:"nama_tiket"`
	NamaKonser     string                  `json:"nama_konser,omitempty"`
	EventStatus    string                  `json:"event_status,omitempty"`
	FotoKonser     *string                 `json:"foto_konser,omitempty"`
	TanggalMulai   *time.Time              `json:"tanggal_mulai,omitempty"`
	TanggalSelesai *time.Time              `json:"tanggal_selesai,omitempty"`
	NamaVenue      string                  `json:"nama_venue,omitempty"`
	KotaVenue      string                  `json:"kota_venue,omitempty"`
	Refund         *customerOrderRefundDTO `json:"refund,omitempty"`
}

type customerTicketListResponse struct {
	Message string                  `json:"message"`
	Data    []customerTicketItemDTO `json:"data"`
}

type customerTicketDetailResponse struct {
	Message string                 `json:"message"`
	Data    *customerTicketItemDTO `json:"data,omitempty"`
}

func isValidTicketCodeChar(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		r == '-' || r == '_'
}

func parseTicketIdentifier(raw string) (*int64, *string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 100 {
		return nil, nil, errors.New("Identifier tiket tidak valid")
	}

	if parsedID, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if parsedID <= 0 {
			return nil, nil, errors.New("Identifier tiket tidak valid")
		}
		return &parsedID, nil, nil
	} else if errors.Is(err, strconv.ErrRange) {
		return nil, nil, errors.New("Identifier tiket tidak valid")
	}

	if len(trimmed) < 2 {
		return nil, nil, errors.New("Identifier tiket tidak valid")
	}
	for _, r := range trimmed {
		if !isValidTicketCodeChar(r) {
			return nil, nil, errors.New("Identifier tiket tidak valid")
		}
	}

	return nil, &trimmed, nil
}

func buildCustomerTicketDTO(
	ticket models.Ticket,
	orderID int64,
	kodeOrder, orderStatus, namaTiket, tipeArea string,
	ev *customerOrderEventDTO,
	venue *customerOrderVenueDTO,
	refund *customerOrderRefundDTO,
) customerTicketItemDTO {
	qrToken := ticket.QRToken
	if strings.EqualFold(strings.TrimSpace(ticket.Status), "cancelled") ||
		strings.EqualFold(strings.TrimSpace(orderStatus), "cancelled") ||
		(ev != nil && strings.EqualFold(strings.TrimSpace(ev.Status), "cancelled")) {
		qrToken = ""
	}
	dto := customerTicketItemDTO{
		ID:          ticket.ID,
		OrderID:     orderID,
		OrderItemID: ticket.OrderItemID,
		VenueSeatID: ticket.VenueSeatID,
		TipeArea:    tipeArea,
		KodeOrder:   kodeOrder,
		KodeTiket:   ticket.KodeTiket,
		QRToken:     qrToken,
		Status:      ticket.Status,
		IssuedAt:    ticket.IssuedAt,
		UsedAt:      ticket.UsedAt,
		NamaTiket:   namaTiket,
		Refund:      refund,
	}
	if ticket.VenueSeat != nil {
		nomor := ticket.VenueSeat.NomorKursi
		dto.NomorKursi = &nomor
		dto.BarisKursi = ticket.VenueSeat.Baris
	}
	if ev != nil {
		dto.NamaKonser = ev.NamaKonser
		dto.EventStatus = ev.Status
		dto.FotoKonser = ev.Foto
		mulai := ev.TanggalMulai
		dto.TanggalMulai = &mulai
		dto.TanggalSelesai = ev.TanggalSelesai
		dto.NamaVenue = ev.NamaVenue
	}
	if venue != nil {
		dto.NamaVenue = venue.Nama
		dto.KotaVenue = venue.Kota
	}
	return dto
}

// GetMyOrderTickets - GET /api/orders/:id/tickets (Protected, customer only)
func GetMyOrderTickets(c *fiber.Ctx) error {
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
	if err := db.
		Preload("OrderItems", func(tx *gorm.DB) *gorm.DB {
			return tx.Order("id ASC")
		}).
		Preload("OrderItems.EventTicket", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, event_id, venue_area_id")
		}).
		Preload("OrderItems.EventTicket.VenueArea", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama_area, tipe")
		}).
		Preload("OrderItems.EventTicket.Event", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama_konser, foto, tanggal_mulai, tanggal_selesai, status, venue_id")
		}).
		Preload("OrderItems.EventTicket.Event.Venue", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama, kota")
		}).
		Where("id = ? AND user_id = ?", orderID, customerID).
		First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Order tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data order",
		})
	}

	refundsByOrderID, err := attachLatestRefundsToOrders(db, []models.Order{order})
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund order",
		})
	}
	orderRefund := refundsByOrderID[order.ID]

	isPaidOrder := strings.EqualFold(strings.TrimSpace(order.Status), "paid")
	isCancelledPaidOrder := strings.EqualFold(strings.TrimSpace(order.Status), "cancelled") && (order.PaidAt != nil || orderRefund != nil)
	if (!isPaidOrder && !isCancelledPaidOrder) || len(order.OrderItems) == 0 {
		return c.JSON(customerTicketListResponse{
			Message: "Daftar tiket order berhasil diambil",
			Data:    []customerTicketItemDTO{},
		})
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
	if err := db.
		Preload("VenueSeat", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, venue_area_id, nomor_kursi, baris")
		}).
		Where("order_item_id IN ?", itemIDs).
		Order("id ASC").
		Find(&tickets).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil daftar tiket order",
		})
	}

	evDTO, venueDTO := extractEventAndVenueFromOrderItems(order.OrderItems)
	result := make([]customerTicketItemDTO, 0, len(tickets))
	for _, tk := range tickets {
		result = append(result, buildCustomerTicketDTO(tk, order.ID, order.KodeOrder, order.Status, itemNamesByID[tk.OrderItemID], itemAreaTypesByID[tk.OrderItemID], evDTO, venueDTO, orderRefund))
	}

	return c.JSON(customerTicketListResponse{
		Message: "Daftar tiket order berhasil diambil",
		Data:    result,
	})
}

// GetMyTicketDetail - GET /api/tickets/:identifier (Protected, customer only)
func GetMyTicketDetail(c *fiber.Ctx) error {
	customerID, statusCode, errMsg := requireCustomerOrderAuth(c)
	if statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	ticketID, kodeTiket, err := parseTicketIdentifier(c.Params("identifier"))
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

	q := db.Model(&models.Ticket{}).
		Joins("JOIN order_items ON order_items.id = tickets.order_item_id").
		Joins("JOIN orders ON orders.id = order_items.order_id").
		Where("orders.user_id = ? AND (orders.status = 'paid' OR (orders.status = 'cancelled' AND orders.paid_at IS NOT NULL))", customerID).
		Preload("VenueSeat", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, venue_area_id, nomor_kursi, baris")
		}).
		Preload("OrderItem", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, order_id, event_ticket_id, nama_tiket")
		}).
		Preload("OrderItem.Order", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, kode_order, status, paid_at")
		}).
		Preload("OrderItem.EventTicket", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, event_id, venue_area_id")
		}).
		Preload("OrderItem.EventTicket.VenueArea", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama_area, tipe")
		}).
		Preload("OrderItem.EventTicket.Event", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama_konser, foto, tanggal_mulai, tanggal_selesai, status, venue_id")
		}).
		Preload("OrderItem.EventTicket.Event.Venue", func(tx *gorm.DB) *gorm.DB {
			return tx.Select("id, nama, kota")
		})

	if ticketID != nil {
		q = q.Where("tickets.id = ?", *ticketID)
	} else {
		q = q.Where("tickets.kode_tiket = ?", *kodeTiket)
	}

	var ticket models.Ticket
	if err := q.First(&ticket).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail tiket",
		})
	}

	if ticket.OrderItem == nil || ticket.OrderItem.Order == nil {
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Tiket tidak ditemukan",
		})
	}
	ord := ticket.OrderItem.Order
	ordIsPaid := strings.EqualFold(strings.TrimSpace(ord.Status), "paid")
	ordIsCancelledPaid := strings.EqualFold(strings.TrimSpace(ord.Status), "cancelled") && ord.PaidAt != nil
	if !ordIsPaid && !ordIsCancelledPaid {
		return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
			Message: "Tiket tidak ditemukan",
		})
	}

	refundsByOrderID, err := attachLatestRefundsToOrders(db, []models.Order{*ord})
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data refund tiket",
		})
	}

	tipeArea := ""
	if ticket.OrderItem.EventTicket != nil && ticket.OrderItem.EventTicket.VenueArea != nil {
		tipeArea = ticket.OrderItem.EventTicket.VenueArea.Tipe
	}
	evDTO, venueDTO := extractEventAndVenueFromOrderItems([]models.OrderItem{*ticket.OrderItem})
	dto := buildCustomerTicketDTO(
		ticket,
		ord.ID,
		ord.KodeOrder,
		ord.Status,
		ticket.OrderItem.NamaTiket,
		tipeArea,
		evDTO,
		venueDTO,
		refundsByOrderID[ord.ID],
	)

	return c.JSON(customerTicketDetailResponse{
		Message: "Detail tiket berhasil diambil",
		Data:    &dto,
	})
}
