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

type createTicketCategoryRequest struct {
	NamaKategori string  `json:"nama_kategori"`
	Deskripsi    *string `json:"deskripsi"`
}

type updateTicketCategoryRequest struct {
	NamaKategori *string `json:"nama_kategori"`
	Deskripsi    *string `json:"deskripsi"`
}

type ticketCategoryResponse struct {
	Message string                 `json:"message"`
	Data    *models.TicketCategory `json:"data,omitempty"`
}

type ticketCategoryListResponse struct {
	Message string                  `json:"message"`
	Total   int64                   `json:"total"`
	Data    []models.TicketCategory `json:"data"`
}

// GetAllTicketCategories - GET /api/ticket-categories (Public)
func GetAllTicketCategories(c *fiber.Ctx) error {
	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var categories []models.TicketCategory
	if err := config.DB.WithContext(c.UserContext()).Order("id ASC").Find(&categories).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data kategori tiket",
		})
	}

	return c.JSON(ticketCategoryListResponse{
		Message: "Data kategori tiket berhasil diambil",
		Total:   int64(len(categories)),
		Data:    categories,
	})
}

// GetTicketCategoryByID - GET /api/ticket-categories/:id (Public)
func GetTicketCategoryByID(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID kategori tiket tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var category models.TicketCategory
	if err := config.DB.WithContext(c.UserContext()).First(&category, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Kategori tiket tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data kategori tiket",
		})
	}

	return c.JSON(ticketCategoryResponse{
		Message: "Detail kategori tiket berhasil diambil",
		Data:    &category,
	})
}

// CreateTicketCategory - POST /api/ticket-categories (Admin / Superadmin)
func CreateTicketCategory(c *fiber.Ctx) error {
	req := new(createTicketCategoryRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanName := strings.TrimSpace(req.NamaKategori)
	if cleanName == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama kategori tiket wajib diisi",
		})
	}
	if utf8.RuneCountInString(cleanName) > 100 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama kategori tiket maksimal 100 karakter",
		})
	}

	var deskripsi *string
	if req.Deskripsi != nil {
		trimmedDesc := strings.TrimSpace(*req.Deskripsi)
		if trimmedDesc != "" {
			deskripsi = &trimmedDesc
		}
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var existingCount int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.TicketCategory{}).
		Where("LOWER(nama_kategori) = ?", strings.ToLower(cleanName)).
		Count(&existingCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi kategori tiket",
		})
	}
	if existingCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Nama kategori tiket sudah digunakan",
		})
	}

	category := models.TicketCategory{
		NamaKategori: cleanName,
		Deskripsi:    deskripsi,
	}

	if err := config.DB.WithContext(c.UserContext()).Create(&category).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nama kategori tiket sudah digunakan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan kategori tiket",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(ticketCategoryResponse{
		Message: "Kategori tiket berhasil ditambahkan",
		Data:    &category,
	})
}

// UpdateTicketCategory - PUT/PATCH /api/ticket-categories/:id (Admin / Superadmin)
func UpdateTicketCategory(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID kategori tiket tidak valid",
		})
	}

	req := new(updateTicketCategoryRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.NamaKategori == nil && req.Deskripsi == nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Minimal satu field harus dikirim untuk diperbarui",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var category models.TicketCategory
	if err := config.DB.WithContext(c.UserContext()).First(&category, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Kategori tiket tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data kategori tiket",
		})
	}

	updates := make(map[string]interface{})

	if req.NamaKategori != nil {
		cleanName := strings.TrimSpace(*req.NamaKategori)
		if cleanName == "" {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Nama kategori tiket wajib diisi",
			})
		}
		if utf8.RuneCountInString(cleanName) > 100 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Nama kategori tiket maksimal 100 karakter",
			})
		}

		var count int64
		if err := config.DB.WithContext(c.UserContext()).Model(&models.TicketCategory{}).
			Where("LOWER(nama_kategori) = ? AND id <> ?", strings.ToLower(cleanName), id).
			Count(&count).Error; err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memeriksa duplikasi nama kategori tiket",
			})
		}
		if count > 0 {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nama kategori tiket sudah digunakan",
			})
		}

		updates["nama_kategori"] = cleanName
		category.NamaKategori = cleanName
	}

	if req.Deskripsi != nil {
		cleanDesc := strings.TrimSpace(*req.Deskripsi)
		if cleanDesc == "" {
			updates["deskripsi"] = nil
			category.Deskripsi = nil
		} else {
			updates["deskripsi"] = cleanDesc
			category.Deskripsi = &cleanDesc
		}
	}

	now := time.Now()
	updates["updated_at"] = now
	category.UpdatedAt = now

	if err := config.DB.WithContext(c.UserContext()).Model(&category).Updates(updates).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nama kategori tiket sudah digunakan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui kategori tiket",
		})
	}

	return c.JSON(ticketCategoryResponse{
		Message: "Kategori tiket berhasil diperbarui",
		Data:    &category,
	})
}

// DeleteTicketCategory - DELETE /api/ticket-categories/:id (Admin / Superadmin)
func DeleteTicketCategory(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID kategori tiket tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var category models.TicketCategory
	if err := config.DB.WithContext(c.UserContext()).First(&category, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Kategori tiket tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data kategori tiket",
		})
	}

	var ticketCount int64
	if err := config.DB.WithContext(c.UserContext()).Table("event_tickets").Where("kategori_id = ?", id).Count(&ticketCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa relasi kategori pada tiket event",
		})
	}
	if ticketCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Kategori tiket tidak dapat dihapus karena masih digunakan oleh tiket event",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Delete(&category).Error; err != nil {
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Kategori tiket tidak dapat dihapus karena masih digunakan oleh tiket event",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghapus kategori tiket",
		})
	}

	return c.JSON(models.SuccessResponse{
		Message: "Kategori tiket berhasil dihapus",
	})
}
