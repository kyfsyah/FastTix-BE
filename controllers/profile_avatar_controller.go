package controllers

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
)

func loadAuthenticatedProfileUser(c *fiber.Ctx, userID int) (*models.User, error) {
	var user models.User
	err := config.DB.WithContext(c.UserContext()).
		Table("users").
		Select("users.id, users.nama, users.email, users.no_hp, users.avatar_url, users.role_id, roles.nama_role as role, users.created_at, users.updated_at").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("users.id = ?", userID).
		First(&user).Error
	if err != nil {
		return nil, err
	}
	user.Role = strings.ToLower(strings.TrimSpace(user.Role))
	return &user, nil
}

// UploadMyAvatar - POST/PUT /api/profile/avatar (Protected, selalu memakai userID dari JWT terverifikasi)
func UploadMyAvatar(c *fiber.Ctx) error {
	userID, ok := c.Locals("userID").(int)
	if !ok || userID <= 0 {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi pengguna tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	user, err := loadAuthenticatedProfileUser(c, userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil profil pengguna",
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
			Message: "Gagal menyiapkan nama file foto profil",
		})
	}

	objectPath := fmt.Sprintf("user-%d/profile-%s", userID, fileName)
	newURL, err := uploadToSupabaseStorageFunc(c.UserContext(), bucketAvatars, objectPath, detectedMIME, data)
	if err != nil {
		log.Printf("[AVATAR UPLOAD ERROR] user_id=%d path=%s err=%v", userID, objectPath, err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengunggah foto profil ke penyimpanan",
		})
	}

	oldURL := user.AvatarURL
	now := time.Now()
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.User{}).
		Where("id = ?", userID).
		Updates(map[string]interface{}{
			"avatar_url": newURL,
			"updated_at": now,
		}).Error; err != nil {
		newURLCopy := newURL
		cleanupStorageObjectIfOwned(c.UserContext(), bucketAvatars, &newURLCopy, "")
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyimpan URL foto profil",
		})
	}

	// Hapus foto lama setelah upload baru dan pembaruan database berhasil.
	cleanupStorageObjectIfOwned(c.UserContext(), bucketAvatars, oldURL, newURL)

	user.AvatarURL = &newURL
	user.UpdatedAt = now

	hadOld := oldURL != nil && strings.TrimSpace(*oldURL) != ""
	respStatus := fiber.StatusOK
	respMessage := "Foto profil berhasil diperbarui"
	if !hadOld && c.Method() == fiber.MethodPost {
		respStatus = fiber.StatusCreated
		respMessage = "Foto profil berhasil diunggah"
	}

	return c.Status(respStatus).JSON(models.ProfileResponse{
		Message: respMessage,
		User:    *user,
	})
}

// DeleteMyAvatar - DELETE /api/profile/avatar (Protected, menghapus foto profil milik pengguna yang login)
func DeleteMyAvatar(c *fiber.Ctx) error {
	userID, ok := c.Locals("userID").(int)
	if !ok || userID <= 0 {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi pengguna tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	user, err := loadAuthenticatedProfileUser(c, userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil profil pengguna",
		})
	}

	oldURL := user.AvatarURL
	now := time.Now()
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.User{}).
		Where("id = ?", userID).
		Updates(map[string]interface{}{
			"avatar_url": nil,
			"updated_at": now,
		}).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghapus foto profil",
		})
	}

	cleanupStorageObjectIfOwned(c.UserContext(), bucketAvatars, oldURL, "")

	user.AvatarURL = nil
	user.UpdatedAt = now

	return c.JSON(models.ProfileResponse{
		Message: "Foto profil berhasil dihapus",
		User:    *user,
	})
}
