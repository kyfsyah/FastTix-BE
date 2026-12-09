package controllers

import (
	"errors"
	"strconv"
	"strings"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
)

type createVenueAreaRequest struct {
	NamaArea  string `json:"nama_area"`
	Tipe      string `json:"tipe"`
	Kapasitas *int   `json:"kapasitas"`
}

type patchVenueAreaRequest struct {
	NamaArea  *string `json:"nama_area"`
	Tipe      *string `json:"tipe"`
	Kapasitas *int    `json:"kapasitas"`
}

type venueAreaResponse struct {
	Message string            `json:"message"`
	Data    *models.VenueArea `json:"data,omitempty"`
}

type venueAreaListResponse struct {
	Message string             `json:"message"`
	Total   int64              `json:"total"`
	Data    []models.VenueArea `json:"data"`
}

func parseVenueAreaParentID(c *fiber.Ctx) (int64, error) {
	raw := c.Params("venueId")
	if raw == "" {
		raw = c.Params("venue_id")
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("ID venue tidak valid")
	}
	return id, nil
}

func normalizeVenueAreaTipe(raw string) (string, bool) {
	tipe := strings.ToLower(strings.TrimSpace(raw))
	if tipe != "standing" && tipe != "seating" {
		return "", false
	}
	return tipe, true
}

// GetVenueAreas - GET /api/venues/:venueId/areas (Public)
func GetVenueAreas(c *fiber.Ctx) error {
	venueID, err := parseVenueAreaParentID(c)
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

	var venue models.Venue
	if err := config.DB.WithContext(c.UserContext()).First(&venue, venueID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data venue",
		})
	}

	var areas []models.VenueArea
	if err := config.DB.WithContext(c.UserContext()).
		Where("venue_id = ?", venueID).
		Order("id ASC").
		Find(&areas).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data area venue",
		})
	}

	if areas == nil {
		areas = []models.VenueArea{}
	}

	return c.JSON(venueAreaListResponse{
		Message: "Data area venue berhasil diambil",
		Total:   int64(len(areas)),
		Data:    areas,
	})
}

// GetVenueAreaByID - GET /api/venue-areas/:id (Public)
func GetVenueAreaByID(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID area venue tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var area models.VenueArea
	if err := config.DB.WithContext(c.UserContext()).Preload("Seats").First(&area, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail area venue",
		})
	}

	return c.JSON(venueAreaResponse{
		Message: "Detail area venue berhasil diambil",
		Data:    &area,
	})
}

// CreateVenueArea - POST /api/venues/:venueId/areas (Protected + AdminOnly)
func CreateVenueArea(c *fiber.Ctx) error {
	venueID, err := parseVenueAreaParentID(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	req := new(createVenueAreaRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanNama := strings.TrimSpace(req.NamaArea)
	if cleanNama == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nama_area wajib diisi",
		})
	}

	cleanTipe, ok := normalizeVenueAreaTipe(req.Tipe)
	if !ok {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "tipe area tidak valid. Pilihan: standing atau seating",
		})
	}

	if req.Kapasitas == nil || *req.Kapasitas <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kapasitas wajib diisi dan harus lebih dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var venue models.Venue
	if err := config.DB.WithContext(c.UserContext()).First(&venue, venueID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data venue",
		})
	}

	var dupCount int64
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.VenueArea{}).
		Where("venue_id = ? AND LOWER(nama_area) = ?", venueID, strings.ToLower(cleanNama)).
		Count(&dupCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi nama area",
		})
	}
	if dupCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Nama area sudah digunakan pada venue ini",
		})
	}

	area := models.VenueArea{
		VenueID:   venueID,
		NamaArea:  cleanNama,
		Tipe:      cleanTipe,
		Kapasitas: *req.Kapasitas,
	}

	if err := config.DB.WithContext(c.UserContext()).Create(&area).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nama area sudah digunakan pada venue ini",
			})
		}
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan area venue",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(venueAreaResponse{
		Message: "Area venue berhasil ditambahkan",
		Data:    &area,
	})
}

// UpdateVenueArea - PUT /api/venue-areas/:id (Protected + AdminOnly)
func UpdateVenueArea(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID area venue tidak valid",
		})
	}

	req := new(createVenueAreaRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanNama := strings.TrimSpace(req.NamaArea)
	if cleanNama == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nama_area wajib diisi",
		})
	}

	cleanTipe, ok := normalizeVenueAreaTipe(req.Tipe)
	if !ok {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "tipe area tidak valid. Pilihan: standing atau seating",
		})
	}

	if req.Kapasitas == nil || *req.Kapasitas <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kapasitas wajib diisi dan harus lebih dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var area models.VenueArea
	if err := config.DB.WithContext(c.UserContext()).First(&area, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data area venue",
		})
	}

	var dupCount int64
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.VenueArea{}).
		Where("venue_id = ? AND LOWER(nama_area) = ? AND id <> ?", area.VenueID, strings.ToLower(cleanNama), id).
		Count(&dupCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi nama area",
		})
	}
	if dupCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Nama area sudah digunakan pada venue ini",
		})
	}

	if statusCode, errMsg := validateVenueAreaCapacityAgainstEventTickets(c, id, *req.Kapasitas); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	updates := map[string]interface{}{
		"nama_area": cleanNama,
		"tipe":      cleanTipe,
		"kapasitas": *req.Kapasitas,
	}

	if req.Kapasitas != nil {
		if statusCode, errMsg := validateVenueAreaCapacityAgainstEventTickets(c, id, *req.Kapasitas); statusCode != 0 {
			return c.Status(statusCode).JSON(models.ErrorResponse{
				Message: errMsg,
			})
		}
	}

	if err := config.DB.WithContext(c.UserContext()).Model(&models.VenueArea{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nama area sudah digunakan pada venue ini",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui area venue",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Preload("Seats").First(&area, id).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Area venue diperbarui tetapi gagal memuat detail relasi",
		})
	}

	return c.JSON(venueAreaResponse{
		Message: "Area venue berhasil diperbarui",
		Data:    &area,
	})
}

func validateVenueAreaCapacityAgainstEventTickets(c *fiber.Ctx, areaID int64, newKapasitas int) (int, string) {
	var maxKuota int64
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.EventTicket{}).
		Select("COALESCE(MAX(kuota), 0)").
		Where("venue_area_id = ?", areaID).
		Scan(&maxKuota).Error; err != nil {
		return fiber.StatusInternalServerError, "Gagal memeriksa kuota tiket event pada area venue"
	}
	if int64(newKapasitas) < maxKuota {
		return fiber.StatusConflict, "Kapasitas area tidak boleh lebih kecil dari kuota tiket event yang sudah terdaftar"
	}
	return 0, ""
}

// PatchVenueArea - PATCH /api/venue-areas/:id (Protected + AdminOnly)
func PatchVenueArea(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID area venue tidak valid",
		})
	}

	req := new(patchVenueAreaRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.NamaArea == nil && req.Tipe == nil && req.Kapasitas == nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Minimal satu field harus dikirim untuk diperbarui",
		})
	}

	updates := make(map[string]interface{})
	var cleanNama string
	checkDupNama := false

	if req.NamaArea != nil {
		cleanNama = strings.TrimSpace(*req.NamaArea)
		if cleanNama == "" {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "nama_area tidak boleh kosong",
			})
		}
		updates["nama_area"] = cleanNama
		checkDupNama = true
	}

	if req.Tipe != nil {
		cleanTipe, ok := normalizeVenueAreaTipe(*req.Tipe)
		if !ok {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "tipe area tidak valid. Pilihan: standing atau seating",
			})
		}
		updates["tipe"] = cleanTipe
	}

	if req.Kapasitas != nil {
		if *req.Kapasitas <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "kapasitas harus lebih dari 0",
			})
		}
		updates["kapasitas"] = *req.Kapasitas
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var area models.VenueArea
	if err := config.DB.WithContext(c.UserContext()).First(&area, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data area venue",
		})
	}

	if checkDupNama {
		var dupCount int64
		if err := config.DB.WithContext(c.UserContext()).
			Model(&models.VenueArea{}).
			Where("venue_id = ? AND LOWER(nama_area) = ? AND id <> ?", area.VenueID, strings.ToLower(cleanNama), id).
			Count(&dupCount).Error; err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memeriksa duplikasi nama area",
			})
		}
		if dupCount > 0 {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nama area sudah digunakan pada venue ini",
			})
		}
	}

	if req.Kapasitas != nil {
		if statusCode, errMsg := validateVenueAreaCapacityAgainstEventTickets(c, id, *req.Kapasitas); statusCode != 0 {
			return c.Status(statusCode).JSON(models.ErrorResponse{
				Message: errMsg,
			})
		}
	}

	if err := config.DB.WithContext(c.UserContext()).Model(&models.VenueArea{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nama area sudah digunakan pada venue ini",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui area venue",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Preload("Seats").First(&area, id).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Area venue diperbarui tetapi gagal memuat detail relasi",
		})
	}

	return c.JSON(venueAreaResponse{
		Message: "Area venue berhasil diperbarui",
		Data:    &area,
	})
}

// DeleteVenueArea - DELETE /api/venue-areas/:id (Protected + AdminOnly)
func DeleteVenueArea(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID area venue tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var area models.VenueArea
	if err := config.DB.WithContext(c.UserContext()).First(&area, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data area venue",
		})
	}

	var eventTicketCount int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.EventTicket{}).Where("venue_area_id = ?", id).Count(&eventTicketCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa relasi tiket event pada area venue",
		})
	}
	if eventTicketCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Area venue tidak dapat dihapus karena masih digunakan oleh tiket event",
		})
	}

	var seatCount int64
	if err := config.DB.WithContext(c.UserContext()).Table("venue_seats").Where("venue_area_id = ?", id).Count(&seatCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa relasi kursi pada area venue",
		})
	}
	if seatCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Area venue tidak dapat dihapus karena masih memiliki kursi",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Delete(&area).Error; err != nil {
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Area venue tidak dapat dihapus karena masih memiliki relasi kursi",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghapus area venue",
		})
	}

	return c.JSON(models.SuccessResponse{
		Message: "Area venue berhasil dihapus",
	})
}
