package controllers

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

	errCheckInTicketNotFound     = errors.New("tiket tidak ditemukan")
	errCheckInRelationNotFound   = errors.New("relasi tiket atau event tidak ditemukan")
	errCheckInEventMismatch      = errors.New("tiket tidak terdaftar pada event yang dipilih")
	errCheckInOrderNotPaid       = errors.New("order belum berstatus paid")
	errCheckInEventInvalidStatus = errors.New("event berstatus draft atau dibatalkan")
	errCheckInTicketCancelled    = errors.New("tiket sudah dibatalkan")
	errCheckInTicketAlreadyUsed  = errors.New("tiket sudah digunakan")
	errCheckInTicketNotValid     = errors.New("status tiket tidak valid untuk check-in")
	errCheckInTicketRefundActive = errors.New("tiket sedang dalam proses refund atau sudah terkait refund aktif")

	checkInNowFunc = func() time.Time { return time.Now().UTC() }
)

type checkInTicketRequest struct {
	QRToken string `json:"qr_token"`
	EventID *int   `json:"event_id"`
}

type checkInTicketData struct {
	TicketID    int64     `json:"ticket_id"`
	KodeTiket   string    `json:"kode_tiket"`
	Status      string    `json:"status"`
	UsedAt      time.Time `json:"used_at"`
	NamaPemesan string    `json:"nama_pemesan"`
	NamaTiket   string    `json:"nama_tiket,omitempty"`
	VenueSeatID *int64    `json:"venue_seat_id,omitempty"`
	NomorKursi  *string   `json:"nomor_kursi,omitempty"`
	BarisKursi  *string   `json:"baris_kursi,omitempty"`
	NamaKonser  string    `json:"nama_konser"`
	EventID     int       `json:"event_id"`
}

type checkInTicketResponse struct {
	Message string            `json:"message"`
	Data    checkInTicketData `json:"data"`
}

type ticketCheckInContext struct {
	Ticket      models.Ticket
	OrderItem   models.OrderItem
	Order       models.Order
	EventTicket models.EventTicket
	Event       models.Event
}

func isValidUUIDString(raw string) bool {
	return uuidPattern.MatchString(raw)
}

func loadTicketCheckInContext(db *gorm.DB, qrToken string, lockTicketRow bool) (*ticketCheckInContext, error) {
	var ticket models.Ticket
	ticketQuery := db
	if lockTicketRow {
		ticketQuery = ticketQuery.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := ticketQuery.Where("qr_token = ?", qrToken).First(&ticket).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errCheckInTicketNotFound
		}
		return nil, err
	}
	if ticket.VenueSeatID != nil {
		var seat models.VenueSeat
		if err := db.Select("id, venue_area_id, nomor_kursi, baris").
			First(&seat, *ticket.VenueSeatID).Error; err == nil {
			ticket.VenueSeat = &seat
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}

	var orderItem models.OrderItem
	if err := db.First(&orderItem, ticket.OrderItemID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errCheckInRelationNotFound
		}
		return nil, err
	}

	var order models.Order
	if err := db.First(&order, orderItem.OrderID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errCheckInRelationNotFound
		}
		return nil, err
	}

	var eventTicket models.EventTicket
	if err := db.First(&eventTicket, orderItem.EventTicketID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errCheckInRelationNotFound
		}
		return nil, err
	}

	var event models.Event
	if err := db.First(&event, eventTicket.EventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errCheckInRelationNotFound
		}
		return nil, err
	}

	return &ticketCheckInContext{
		Ticket:      ticket,
		OrderItem:   orderItem,
		Order:       order,
		EventTicket: eventTicket,
		Event:       event,
	}, nil
}

// CheckInTicket - POST /api/organizer/tickets/check-in (Protected + AdminOrOrganizer)
func CheckInTicket(c *fiber.Ctx) error {
	actorID, actorRole := getAuthUser(c)
	if actorID <= 0 || actorRole == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}
	if !middleware.IsGlobalAdmin(actorRole) && actorRole != "organizer" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Anda tidak memiliki izin untuk melakukan check-in tiket",
		})
	}

	req := new(checkInTicketRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanToken := strings.ToLower(strings.TrimSpace(req.QRToken))
	if cleanToken == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "qr_token wajib diisi",
		})
	}
	if !isValidUUIDString(cleanToken) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format qr_token tidak valid",
		})
	}

	if req.EventID == nil || *req.EventID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "event_id wajib diisi dan harus lebih dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	ctxDB := config.DB.WithContext(c.UserContext())

	preCtx, err := loadTicketCheckInContext(ctxDB, cleanToken, false)
	if err != nil {
		switch {
		case errors.Is(err, errCheckInTicketNotFound), errors.Is(err, errCheckInRelationNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket tidak ditemukan",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal mencari data tiket",
			})
		}
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, &preCtx.Event, "owner", "admin", "event_manager", "ticketing"); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	var respData checkInTicketData

	err = ctxDB.Transaction(func(tx *gorm.DB) error {
		txCtx, err := loadTicketCheckInContext(tx, cleanToken, true)
		if err != nil {
			return err
		}

		if txCtx.Event.ID != *req.EventID {
			return errCheckInEventMismatch
		}

		if strings.ToLower(strings.TrimSpace(txCtx.Order.Status)) != "paid" {
			return errCheckInOrderNotPaid
		}

		eventStatus := strings.ToLower(strings.TrimSpace(txCtx.Event.Status))
		if eventStatus == "draft" || eventStatus == "cancelled" {
			return errCheckInEventInvalidStatus
		}

		ticketStatus := strings.ToLower(strings.TrimSpace(txCtx.Ticket.Status))
		if ticketStatus == "cancelled" {
			return errCheckInTicketCancelled
		}
		if ticketStatus == "used" || txCtx.Ticket.UsedAt != nil {
			return errCheckInTicketAlreadyUsed
		}
		if ticketStatus != "valid" {
			return errCheckInTicketNotValid
		}

		// Cegah check-in jika tiket masih memiliki refund_items berstatus active (transaksi dikunci via FOR UPDATE pada tickets).
		var activeRefundCount int64
		if err := tx.Model(&models.RefundItem{}).
			Where("ticket_id = ? AND status = ?", txCtx.Ticket.ID, "active").
			Count(&activeRefundCount).Error; err != nil {
			return err
		}
		if activeRefundCount > 0 {
			return errCheckInTicketRefundActive
		}

		nowUTC := checkInNowFunc()
		updateRes := tx.Model(&models.Ticket{}).
			Where("id = ? AND status = ? AND used_at IS NULL", txCtx.Ticket.ID, "valid").
			Updates(map[string]interface{}{
				"status":     "used",
				"used_at":    nowUTC,
				"updated_at": nowUTC,
			})
		if updateRes.Error != nil {
			return updateRes.Error
		}
		if updateRes.RowsAffected != 1 {
			return errCheckInTicketAlreadyUsed
		}

		var nomorKursi *string
		var barisKursi *string
		if txCtx.Ticket.VenueSeat != nil {
			nomorKursi = &txCtx.Ticket.VenueSeat.NomorKursi
			barisKursi = txCtx.Ticket.VenueSeat.Baris
		}

		respData = checkInTicketData{
			TicketID:    txCtx.Ticket.ID,
			KodeTiket:   txCtx.Ticket.KodeTiket,
			Status:      "used",
			UsedAt:      nowUTC,
			NamaPemesan: txCtx.Order.NamaPemesan,
			NamaTiket:   txCtx.OrderItem.NamaTiket,
			VenueSeatID: txCtx.Ticket.VenueSeatID,
			NomorKursi:  nomorKursi,
			BarisKursi:  barisKursi,
			NamaKonser:  txCtx.Event.NamaKonser,
			EventID:     txCtx.Event.ID,
		}
		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, errCheckInTicketNotFound), errors.Is(err, errCheckInRelationNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket tidak ditemukan",
			})
		case errors.Is(err, errCheckInEventMismatch):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Tiket tidak terdaftar pada event yang dipilih",
			})
		case errors.Is(err, errCheckInOrderNotPaid):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Order belum berstatus paid sehingga tiket belum dapat digunakan",
			})
		case errors.Is(err, errCheckInEventInvalidStatus):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Event berstatus draft atau dibatalkan sehingga check-in tidak diperbolehkan",
			})
		case errors.Is(err, errCheckInTicketCancelled):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Tiket sudah dibatalkan dan tidak dapat digunakan untuk check-in",
			})
		case errors.Is(err, errCheckInTicketAlreadyUsed):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Tiket sudah digunakan",
			})
		case errors.Is(err, errCheckInTicketNotValid):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Status tiket tidak valid untuk check-in",
			})
		case errors.Is(err, errCheckInTicketRefundActive):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Tiket sedang dalam proses refund atau sudah terkait refund aktif",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memproses check-in tiket",
			})
		}
	}

	return c.JSON(checkInTicketResponse{
		Message: "Check-in berhasil",
		Data:    respData,
	})
}
