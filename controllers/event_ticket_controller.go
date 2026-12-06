package controllers

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
)

type createEventTicketRequest struct {
	KategoriID *int  `json:"kategori_id"`
	Harga      int64 `json:"harga"`
	Kuota      *int  `json:"kuota"`
}

type updateEventTicketRequest struct {
	KategoriID *int   `json:"kategori_id"`
	Harga      *int64 `json:"harga"`
	Kuota      *int   `json:"kuota"`
}

type eventTicketResponse struct {
	Message string              `json:"message"`
	Data    *models.EventTicket `json:"data,omitempty"`
}

type eventTicketListResponse struct {
	Message string               `json:"message"`
	Total   int64                `json:"total"`
	Data    []models.EventTicket `json:"data"`
}

var (
	errTicketCategoryNotFound       = errors.New("kategori tiket tidak ditemukan")
	errDuplicateEventTicketCategory = errors.New("kategori tiket sudah terdaftar pada event ini")
	errKuotaLessThanTerjual         = errors.New("kuota tidak boleh lebih kecil dari jumlah tiket yang sudah terjual")
	errEventTicketHasSales          = errors.New("tiket event sudah memiliki tiket terjual")
)

func parseEventIDParam(c *fiber.Ctx) (int, error) {
	raw := c.Params("eventId")
	if raw == "" {
		raw = c.Params("event_id")
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, errors.New("ID konser tidak valid")
	}
	return id, nil
}

func canAccessDraftEvent(c *fiber.Ctx, event *models.Event) (bool, error) {
	userID, userRole := tryGetAuthUser(c)
	if userID > 0 && middleware.IsGlobalAdmin(userRole) {
		return true, nil
	}
	if userRole == "organizer" && userID > 0 && event.OrganizerID != nil {
		var count int64
		if err := config.DB.WithContext(c.UserContext()).Table("organizer_members").
			Where("organizer_id = ? AND user_id = ? AND status = 'active' AND role IN ('owner', 'admin', 'event_manager')", *event.OrganizerID, userID).
			Count(&count).Error; err != nil {
			return false, err
		}
		return count > 0, nil
	}
	return false, nil
}

func authorizeEventTicketWrite(c *fiber.Ctx, event *models.Event, allowedOrgRoles ...string) (int, string) {
	currentUserID, currentUserRole := getAuthUser(c)
	if currentUserID <= 0 || currentUserRole == "" {
		return fiber.StatusUnauthorized, "Unauthorized: Sesi autentikasi tidak ditemukan"
	}

	if middleware.IsGlobalAdmin(currentUserRole) {
		return 0, ""
	}

	if currentUserRole != "organizer" {
		return fiber.StatusForbidden, "Forbidden: Anda tidak memiliki izin untuk mengelola tiket event"
	}

	if event.OrganizerID == nil {
		return fiber.StatusForbidden, "Forbidden: Event ini tidak dikelola oleh organizer Anda"
	}

	_, err := verifyOrganizerMemberAccess(c, currentUserID, *event.OrganizerID, allowedOrgRoles...)
	if err != nil {
		return fiber.StatusForbidden, fmt.Sprintf("Forbidden: %s", err.Error())
	}

	return 0, ""
}

// GetEventTickets - GET /api/events/:eventId/tickets
func GetEventTickets(c *fiber.Ctx) error {
	eventID, err := parseEventIDParam(c)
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

	var event models.Event
	if err := config.DB.WithContext(c.UserContext()).First(&event, eventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data konser",
		})
	}

	if event.Status == "draft" {
		allowed, err := canAccessDraftEvent(c, &event)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memverifikasi akses konser",
			})
		}
		if !allowed {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		}
	}

	var tickets []models.EventTicket
	if err := config.DB.WithContext(c.UserContext()).
		Preload("Kategori").
		Where("event_id = ?", eventID).
		Order("id ASC").
		Find(&tickets).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data tiket event",
		})
	}

	return c.JSON(eventTicketListResponse{
		Message: "Data tiket event berhasil diambil",
		Total:   int64(len(tickets)),
		Data:    tickets,
	})
}

// GetEventTicketByID - GET /api/event-tickets/:id
func GetEventTicketByID(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID tiket event tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var ticket models.EventTicket
	if err := config.DB.WithContext(c.UserContext()).
		Preload("Kategori").
		First(&ticket, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail tiket event",
		})
	}

	var event models.Event
	if err := config.DB.WithContext(c.UserContext()).First(&event, ticket.EventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data konser",
		})
	}

	if event.Status == "draft" {
		allowed, err := canAccessDraftEvent(c, &event)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memverifikasi akses konser",
			})
		}
		if !allowed {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		}
	}

	return c.JSON(eventTicketResponse{
		Message: "Detail tiket event berhasil diambil",
		Data:    &ticket,
	})
}

// CreateEventTicket - POST /api/events/:eventId/tickets
func CreateEventTicket(c *fiber.Ctx) error {
	eventID, err := parseEventIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	req := new(createEventTicketRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.KategoriID == nil || *req.KategoriID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kategori_id wajib diisi dan harus lebih dari 0",
		})
	}
	if req.Harga < 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "harga tidak boleh kurang dari 0",
		})
	}
	if req.Kuota == nil || *req.Kuota < 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kuota wajib diisi dan tidak boleh kurang dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var event models.Event
	if err := config.DB.WithContext(c.UserContext()).First(&event, eventID).Error; err != nil {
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

	var category models.TicketCategory
	if err := config.DB.WithContext(c.UserContext()).First(&category, *req.KategoriID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kategori tiket tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memverifikasi kategori tiket",
		})
	}

	var dupCount int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.EventTicket{}).
		Where("event_id = ? AND kategori_id = ?", event.ID, *req.KategoriID).
		Count(&dupCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi kategori tiket event",
		})
	}
	if dupCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Kategori tiket sudah terdaftar pada event ini",
		})
	}

	ticket := models.EventTicket{
		EventID:    event.ID,
		KategoriID: *req.KategoriID,
		Harga:      req.Harga,
		Kuota:      *req.Kuota,
		Terjual:    0,
	}

	if err := config.DB.WithContext(c.UserContext()).Create(&ticket).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Kategori tiket sudah terdaftar pada event ini",
			})
		}
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Event atau kategori tiket tidak valid",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan tiket event",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).
		Preload("Kategori").
		First(&ticket, ticket.ID).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Tiket dibuat tetapi gagal memuat detail relasi",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(eventTicketResponse{
		Message: "Tiket event berhasil ditambahkan",
		Data:    &ticket,
	})
}

// UpdateEventTicket - PUT/PATCH /api/event-tickets/:id
func UpdateEventTicket(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID tiket event tidak valid",
		})
	}

	req := new(updateEventTicketRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.KategoriID == nil && req.Harga == nil && req.Kuota == nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Minimal satu field harus dikirim untuk diperbarui",
		})
	}

	if req.KategoriID != nil && *req.KategoriID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kategori_id harus lebih dari 0",
		})
	}
	if req.Harga != nil && *req.Harga < 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "harga tidak boleh kurang dari 0",
		})
	}
	if req.Kuota != nil && *req.Kuota < 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kuota tidak boleh kurang dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var ticket models.EventTicket
	if err := config.DB.WithContext(c.UserContext()).First(&ticket, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data tiket event",
		})
	}

	var event models.Event
	if err := config.DB.WithContext(c.UserContext()).First(&event, ticket.EventID).Error; err != nil {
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

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&ticket, id).Error; err != nil {
			return err
		}

		updates := make(map[string]interface{})

		if req.KategoriID != nil && *req.KategoriID != ticket.KategoriID {
			var category models.TicketCategory
			if err := tx.First(&category, *req.KategoriID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errTicketCategoryNotFound
				}
				return err
			}

			var dupCount int64
			if err := tx.Model(&models.EventTicket{}).
				Where("event_id = ? AND kategori_id = ? AND id <> ?", ticket.EventID, *req.KategoriID, ticket.ID).
				Count(&dupCount).Error; err != nil {
				return err
			}
			if dupCount > 0 {
				return errDuplicateEventTicketCategory
			}

			updates["kategori_id"] = *req.KategoriID
			ticket.KategoriID = *req.KategoriID
		}

		if req.Harga != nil {
			updates["harga"] = *req.Harga
			ticket.Harga = *req.Harga
		}

		if req.Kuota != nil {
			if *req.Kuota < ticket.Terjual {
				return errKuotaLessThanTerjual
			}
			updates["kuota"] = *req.Kuota
			ticket.Kuota = *req.Kuota
		}

		now := time.Now()
		updates["updated_at"] = now
		ticket.UpdatedAt = now

		if err := tx.Model(&models.EventTicket{}).Where("id = ?", ticket.ID).Updates(updates).Error; err != nil {
			return err
		}

		return tx.Preload("Kategori").First(&ticket, ticket.ID).Error
	})

	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		case errors.Is(err, errTicketCategoryNotFound):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kategori tiket tidak ditemukan",
			})
		case errors.Is(err, errKuotaLessThanTerjual):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kuota tidak boleh lebih kecil dari jumlah tiket yang sudah terjual",
			})
		case errors.Is(err, errDuplicateEventTicketCategory), isUniqueConstraintError(err):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Kategori tiket sudah terdaftar pada event ini",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memperbarui tiket event",
			})
		}
	}

	return c.JSON(eventTicketResponse{
		Message: "Tiket event berhasil diperbarui",
		Data:    &ticket,
	})
}

// DeleteEventTicket - DELETE /api/event-tickets/:id
func DeleteEventTicket(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID tiket event tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var ticket models.EventTicket
	if err := config.DB.WithContext(c.UserContext()).First(&ticket, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data tiket event",
		})
	}

	var event models.Event
	if err := config.DB.WithContext(c.UserContext()).First(&event, ticket.EventID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data konser",
		})
	}

	if statusCode, errMsg := authorizeEventTicketWrite(c, &event, "owner", "admin"); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&ticket, id).Error; err != nil {
			return err
		}
		if ticket.Terjual > 0 {
			return errEventTicketHasSales
		}

		res := tx.Where("id = ? AND terjual = 0", ticket.ID).Delete(&models.EventTicket{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errEventTicketHasSales
		}
		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		case errors.Is(err, errEventTicketHasSales), isForeignKeyConstraintError(err):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Tiket event tidak dapat dihapus karena sudah memiliki tiket terjual atau relasi transaksi",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal menghapus tiket event",
			})
		}
	}

	return c.JSON(models.SuccessResponse{
		Message: "Tiket event berhasil dihapus",
	})
}
