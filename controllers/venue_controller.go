package controllers

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
)

type createVenueRequest struct {
	Nama           string  `json:"nama"`
	Alamat         string  `json:"alamat"`
	Kota           string  `json:"kota"`
	Provinsi       *string `json:"provinsi"`
	Negara         *string `json:"negara"`
	Deskripsi      *string `json:"deskripsi"`
	Foto           *string `json:"foto"`
	KapasitasTotal *int    `json:"kapasitas_total"`
}

type patchVenueRequest struct {
	Nama           *string `json:"nama"`
	Alamat         *string `json:"alamat"`
	Kota           *string `json:"kota"`
	Provinsi       *string `json:"provinsi"`
	Negara         *string `json:"negara"`
	Deskripsi      *string `json:"deskripsi"`
	Foto           *string `json:"foto"`
	KapasitasTotal *int    `json:"kapasitas_total"`
}

type venueResponse struct {
	Message string        `json:"message"`
	Data    *models.Venue `json:"data,omitempty"`
}

type venueListResponse struct {
	Message string         `json:"message"`
	Total   int64          `json:"total"`
	Data    []models.Venue `json:"data"`
}

func trimOptionalString(val *string) *string {
	if val == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*val)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func parseVenueIDParam(c *fiber.Ctx) (int64, error) {
	id, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("ID venue tidak valid")
	}
	return id, nil
}

// GetVenues - GET /api/venues (Public)
func GetVenues(c *fiber.Ctx) error {
	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var venues []models.Venue
	if err := config.DB.WithContext(c.UserContext()).Order("id ASC").Find(&venues).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data venue",
		})
	}

	if venues == nil {
		venues = []models.Venue{}
	}

	return c.JSON(venueListResponse{
		Message: "Data venue berhasil diambil",
		Total:   int64(len(venues)),
		Data:    venues,
	})
}

// GetVenueByID - GET /api/venues/:id (Public)
func GetVenueByID(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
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
	if err := config.DB.WithContext(c.UserContext()).Preload("Areas").First(&venue, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail venue",
		})
	}

	return c.JSON(venueResponse{
		Message: "Detail venue berhasil diambil",
		Data:    &venue,
	})
}

// CreateVenue - POST /api/venues (Protected + AdminOnly)
func CreateVenue(c *fiber.Ctx) error {
	req := new(createVenueRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanNama := strings.TrimSpace(req.Nama)
	if cleanNama == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama venue wajib diisi",
		})
	}
	cleanAlamat := strings.TrimSpace(req.Alamat)
	if cleanAlamat == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Alamat venue wajib diisi",
		})
	}
	cleanKota := strings.TrimSpace(req.Kota)
	if cleanKota == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Kota venue wajib diisi",
		})
	}
	if req.KapasitasTotal == nil || *req.KapasitasTotal < 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kapasitas_total wajib diisi dan tidak boleh kurang dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	venue := models.Venue{
		Nama:           cleanNama,
		Alamat:         cleanAlamat,
		Kota:           cleanKota,
		Provinsi:       trimOptionalString(req.Provinsi),
		Negara:         trimOptionalString(req.Negara),
		Deskripsi:      trimOptionalString(req.Deskripsi),
		Foto:           trimOptionalString(req.Foto),
		KapasitasTotal: *req.KapasitasTotal,
	}

	if err := config.DB.WithContext(c.UserContext()).Create(&venue).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan venue",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(venueResponse{
		Message: "Venue berhasil ditambahkan",
		Data:    &venue,
	})
}

// UpdateVenue - PUT /api/venues/:id (Protected + AdminOnly)
func UpdateVenue(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	req := new(createVenueRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanNama := strings.TrimSpace(req.Nama)
	if cleanNama == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama venue wajib diisi",
		})
	}
	cleanAlamat := strings.TrimSpace(req.Alamat)
	if cleanAlamat == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Alamat venue wajib diisi",
		})
	}
	cleanKota := strings.TrimSpace(req.Kota)
	if cleanKota == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Kota venue wajib diisi",
		})
	}
	if req.KapasitasTotal == nil || *req.KapasitasTotal < 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "kapasitas_total wajib diisi dan tidak boleh kurang dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var venue models.Venue
	if err := config.DB.WithContext(c.UserContext()).First(&venue, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data venue",
		})
	}

	updates := map[string]interface{}{
		"nama":            cleanNama,
		"alamat":          cleanAlamat,
		"kota":            cleanKota,
		"provinsi":        trimOptionalString(req.Provinsi),
		"negara":          trimOptionalString(req.Negara),
		"deskripsi":       trimOptionalString(req.Deskripsi),
		"foto":            trimOptionalString(req.Foto),
		"kapasitas_total": *req.KapasitasTotal,
		"updated_at":      time.Now(),
	}

	if err := config.DB.WithContext(c.UserContext()).Model(&models.Venue{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui data venue",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Preload("Areas").First(&venue, id).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Venue diperbarui tetapi gagal memuat detail relasi",
		})
	}

	return c.JSON(venueResponse{
		Message: "Venue berhasil diperbarui",
		Data:    &venue,
	})
}

// PatchVenue - PATCH /api/venues/:id (Protected + AdminOnly)
func PatchVenue(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	req := new(patchVenueRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.Nama == nil && req.Alamat == nil && req.Kota == nil &&
		req.Provinsi == nil && req.Negara == nil && req.Deskripsi == nil &&
		req.Foto == nil && req.KapasitasTotal == nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Minimal satu field harus dikirim untuk diperbarui",
		})
	}

	updates := make(map[string]interface{})

	if req.Nama != nil {
		cleanNama := strings.TrimSpace(*req.Nama)
		if cleanNama == "" {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Nama venue tidak boleh kosong",
			})
		}
		updates["nama"] = cleanNama
	}
	if req.Alamat != nil {
		cleanAlamat := strings.TrimSpace(*req.Alamat)
		if cleanAlamat == "" {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Alamat venue tidak boleh kosong",
			})
		}
		updates["alamat"] = cleanAlamat
	}
	if req.Kota != nil {
		cleanKota := strings.TrimSpace(*req.Kota)
		if cleanKota == "" {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kota venue tidak boleh kosong",
			})
		}
		updates["kota"] = cleanKota
	}
	if req.Provinsi != nil {
		updates["provinsi"] = trimOptionalString(req.Provinsi)
	}
	if req.Negara != nil {
		updates["negara"] = trimOptionalString(req.Negara)
	}
	if req.Deskripsi != nil {
		updates["deskripsi"] = trimOptionalString(req.Deskripsi)
	}
	if req.Foto != nil {
		updates["foto"] = trimOptionalString(req.Foto)
	}
	if req.KapasitasTotal != nil {
		if *req.KapasitasTotal < 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "kapasitas_total tidak boleh kurang dari 0",
			})
		}
		updates["kapasitas_total"] = *req.KapasitasTotal
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var venue models.Venue
	if err := config.DB.WithContext(c.UserContext()).First(&venue, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data venue",
		})
	}

	updates["updated_at"] = time.Now()

	if err := config.DB.WithContext(c.UserContext()).Model(&models.Venue{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui data venue",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Preload("Areas").First(&venue, id).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Venue diperbarui tetapi gagal memuat detail relasi",
		})
	}

	return c.JSON(venueResponse{
		Message: "Venue berhasil diperbarui",
		Data:    &venue,
	})
}

// DeleteVenue - DELETE /api/venues/:id (Protected + AdminOnly)
func DeleteVenue(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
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
	if err := config.DB.WithContext(c.UserContext()).First(&venue, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data venue",
		})
	}

	var eventCount int64
	if err := config.DB.WithContext(c.UserContext()).Table("events").Where("venue_id = ?", id).Count(&eventCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa relasi venue pada event",
		})
	}
	if eventCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Venue tidak dapat dihapus karena masih digunakan oleh event",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Delete(&venue).Error; err != nil {
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Venue tidak dapat dihapus karena masih digunakan oleh event",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghapus venue",
		})
	}

	cleanupStorageObjectIfOwned(c.UserContext(), bucketVenues, venue.LayoutImageURL, "")

	return c.JSON(models.SuccessResponse{
		Message: "Venue berhasil dihapus",
	})
}

func slugifyVenueFolder(nama string, id int64) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(nama)) {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlphaNum {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 64 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return fmt.Sprintf("venue-%d", id)
	}
	return slug
}

// UploadVenueLayout - POST/PUT /api/venues/:id/layout (Protected + AdminOnly)
func UploadVenueLayout(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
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
	if err := config.DB.WithContext(c.UserContext()).First(&venue, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data venue",
		})
	}

	data, detectedMIME, ext, statusCode, errMsg := readValidatedUploadedImage(c, "file")
	if statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	fileName, err := generateUploadFileName(ext)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyiapkan nama file denah",
		})
	}

	objectPath := fmt.Sprintf("%s/seating-plan-%s", slugifyVenueFolder(venue.Nama, venue.ID), fileName)
	newURL, err := uploadToSupabaseStorageFunc(c.UserContext(), bucketVenues, objectPath, detectedMIME, data)
	if err != nil {
		log.Printf("[VENUE LAYOUT UPLOAD ERROR] venue_id=%d path=%s err=%v", id, objectPath, err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengunggah denah venue ke penyimpanan",
		})
	}

	oldURL := venue.LayoutImageURL
	now := time.Now()
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.Venue{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{
			"layout_image_url": newURL,
			"updated_at":       now,
		}).Error; err != nil {
		newURLCopy := newURL
		cleanupStorageObjectIfOwned(c.UserContext(), bucketVenues, &newURLCopy, "")
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyimpan URL denah venue",
		})
	}

	// Bersihkan file lama hanya setelah upload baru & pembaruan database berhasil.
	cleanupStorageObjectIfOwned(c.UserContext(), bucketVenues, oldURL, newURL)

	venue.LayoutImageURL = &newURL
	venue.UpdatedAt = now
	if err := config.DB.WithContext(c.UserContext()).Preload("Areas").First(&venue, id).Error; err != nil {
		// Tetap kembalikan struct terbaru jika reload relasi gagal
		venue.LayoutImageURL = &newURL
	}

	hadOld := oldURL != nil && strings.TrimSpace(*oldURL) != ""
	respStatus := fiber.StatusOK
	respMessage := "Denah venue berhasil diperbarui"
	if !hadOld && c.Method() == fiber.MethodPost {
		respStatus = fiber.StatusCreated
		respMessage = "Denah venue berhasil diunggah"
	}

	return c.Status(respStatus).JSON(venueResponse{
		Message: respMessage,
		Data:    &venue,
	})
}

// DeleteVenueLayout - DELETE /api/venues/:id/layout (Protected + AdminOnly)
func DeleteVenueLayout(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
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
	if err := config.DB.WithContext(c.UserContext()).First(&venue, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data venue",
		})
	}

	oldURL := venue.LayoutImageURL
	now := time.Now()
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.Venue{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{
			"layout_image_url": nil,
			"updated_at":       now,
		}).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghapus denah venue",
		})
	}

	cleanupStorageObjectIfOwned(c.UserContext(), bucketVenues, oldURL, "")

	venue.LayoutImageURL = nil
	venue.UpdatedAt = now
	if err := config.DB.WithContext(c.UserContext()).Preload("Areas").First(&venue, id).Error; err != nil {
		venue.LayoutImageURL = nil
	}

	return c.JSON(venueResponse{
		Message: "Denah venue berhasil dihapus",
		Data:    &venue,
	})
}
