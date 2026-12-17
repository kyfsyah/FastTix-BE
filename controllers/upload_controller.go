package controllers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
)

const (
	bucketEventPhotos     = "event-photos"
	bucketOrganizerPhotos = "organizer-photos"
	bucketBandPhotos      = "band-photos"
	bucketSingerPhotos    = "singer-photos"
	bucketVenues          = "venues"
	bucketAvatars         = "avatars"
	maxUploadFileSize     = 5 * 1024 * 1024 // 5 MB
)

var (
	uploadToSupabaseStorageFunc   = config.UploadToSupabaseStorage
	deleteFromSupabaseStorageFunc = config.DeleteFromSupabaseStorage
	extractStorageObjectPathFunc  = config.ExtractSupabaseObjectPathFromPublicURL
)

var allowedUploadMIMETypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
}

type uploadPhotoResponse struct {
	Message  string `json:"message"`
	FileName string `json:"file_name"`
	Bucket   string `json:"bucket"`
	URL      string `json:"url"`
}

func generateUploadFileName(ext string) (string, error) {
	randBytes := make([]byte, 16)
	if _, err := rand.Read(randBytes); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d-%s%s", time.Now().UTC().Unix(), hex.EncodeToString(randBytes), ext), nil
}

func authorizeUploadAccess(c *fiber.Ctx, allowedOrgRoles ...string) (int, string) {
	userID, userRole := getAuthUser(c)
	if userID <= 0 || userRole == "" {
		return fiber.StatusUnauthorized, "Unauthorized: Sesi autentikasi tidak ditemukan"
	}

	if middleware.IsGlobalAdmin(userRole) {
		return 0, ""
	}

	if userRole != "organizer" {
		return fiber.StatusForbidden, "Forbidden: Anda tidak memiliki izin untuk mengunggah foto"
	}

	if config.DB == nil {
		return fiber.StatusInternalServerError, "Layanan database tidak tersedia"
	}

	rawOrgID := strings.TrimSpace(c.FormValue("organizer_id"))
	if rawOrgID != "" {
		orgID, err := strconv.Atoi(rawOrgID)
		if err != nil || orgID <= 0 {
			return fiber.StatusBadRequest, "organizer_id tidak valid"
		}
		if _, err := verifyOrganizerMemberAccess(c, userID, orgID, allowedOrgRoles...); err != nil {
			return fiber.StatusForbidden, fmt.Sprintf("Forbidden: %s", err.Error())
		}
		return 0, ""
	}

	allowedLower := make([]string, 0, len(allowedOrgRoles))
	for _, r := range allowedOrgRoles {
		allowedLower = append(allowedLower, strings.ToLower(strings.TrimSpace(r)))
	}

	var activeCount int64
	if err := config.DB.WithContext(c.UserContext()).
		Table("organizer_members").
		Joins("JOIN organizers ON organizers.id = organizer_members.organizer_id").
		Where("organizer_members.user_id = ? AND organizer_members.status = 'active' AND organizers.status = 'active' AND LOWER(organizer_members.role) IN ?", userID, allowedLower).
		Count(&activeCount).Error; err != nil {
		return fiber.StatusInternalServerError, "Gagal memeriksa keanggotaan organizer"
	}
	if activeCount == 0 {
		return fiber.StatusForbidden, "Forbidden: Anda tidak memiliki keanggotaan aktif pada organizer yang berstatus aktif"
	}

	return 0, ""
}

func readValidatedUploadedImage(c *fiber.Ctx, fieldName string) ([]byte, string, string, int, string) {
	fileHeader, err := c.FormFile(fieldName)
	if err != nil || fileHeader == nil {
		return nil, "", "", fiber.StatusBadRequest, "File foto wajib diunggah pada field 'file'"
	}

	if fileHeader.Size <= 0 {
		return nil, "", "", fiber.StatusBadRequest, "File foto tidak boleh kosong"
	}
	if fileHeader.Size > maxUploadFileSize {
		return nil, "", "", fiber.StatusRequestEntityTooLarge, "Ukuran file foto maksimal 5 MB"
	}

	src, err := fileHeader.Open()
	if err != nil {
		return nil, "", "", fiber.StatusBadRequest, "Gagal membaca file foto yang diunggah"
	}
	defer src.Close()

	data, err := io.ReadAll(io.LimitReader(src, maxUploadFileSize+1))
	if err != nil {
		return nil, "", "", fiber.StatusBadRequest, "Gagal memproses isi file foto"
	}
	if len(data) == 0 {
		return nil, "", "", fiber.StatusBadRequest, "File foto tidak boleh kosong"
	}
	if len(data) > maxUploadFileSize {
		return nil, "", "", fiber.StatusRequestEntityTooLarge, "Ukuran file foto maksimal 5 MB"
	}

	detectedMIME := http.DetectContentType(data)
	ext, allowed := allowedUploadMIMETypes[detectedMIME]
	if !allowed {
		return nil, "", "", fiber.StatusBadRequest, "Format file tidak didukung. Gunakan gambar JPEG, PNG, atau WebP"
	}

	return data, detectedMIME, ext, 0, ""
}

func cleanupStorageObjectIfOwned(ctx context.Context, bucket string, rawURL *string, skipIfEquals string) {
	if rawURL == nil {
		return
	}
	trimmed := strings.TrimSpace(*rawURL)
	if trimmed == "" || trimmed == strings.TrimSpace(skipIfEquals) {
		return
	}
	objectPath, ok := extractStorageObjectPathFunc(trimmed, bucket)
	if !ok {
		return
	}
	if err := deleteFromSupabaseStorageFunc(ctx, bucket, objectPath); err != nil && !errors.Is(err, config.ErrStorageObjectNotFound) {
		log.Printf("[STORAGE CLEANUP WARN] gagal menghapus file lama bucket=%s path=%s err=%v", bucket, objectPath, err)
	}
}

func handlePhotoUpload(c *fiber.Ctx, bucket, successMessage string, allowedOrgRoles ...string) error {
	if statusCode, errMsg := authorizeUploadAccess(c, allowedOrgRoles...); statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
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
			Message: "Gagal menyiapkan nama file upload",
		})
	}

	publicURL, err := uploadToSupabaseStorageFunc(c.UserContext(), bucket, fileName, detectedMIME, data)
	if err != nil {
		log.Printf("[UPLOAD ERROR] bucket=%s file=%s mime=%s size=%d err=%v", bucket, fileName, detectedMIME, len(data), err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengunggah foto ke penyimpanan",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(uploadPhotoResponse{
		Message:  successMessage,
		FileName: fileName,
		Bucket:   bucket,
		URL:      publicURL,
	})
}

// UploadEventPhoto - POST /api/uploads/event-photo (Protected + AdminOrOrganizer)
func UploadEventPhoto(c *fiber.Ctx) error {
	return handlePhotoUpload(c, bucketEventPhotos, "Foto event berhasil diunggah", "owner", "admin", "event_manager")
}

// UploadOrganizerPhoto - POST /api/uploads/organizer-photo (Protected + AdminOrOrganizer)
func UploadOrganizerPhoto(c *fiber.Ctx) error {
	return handlePhotoUpload(c, bucketOrganizerPhotos, "Logo organizer berhasil diunggah", "owner", "admin")
}

// UploadBandPhoto - POST /api/uploads/band-photo (Protected + AdminOrOrganizer)
func UploadBandPhoto(c *fiber.Ctx) error {
	return handlePhotoUpload(c, bucketBandPhotos, "Foto band berhasil diunggah", "owner", "admin", "event_manager")
}

// UploadSingerPhoto - POST /api/uploads/singer-photo (Protected + AdminOrOrganizer)
func UploadSingerPhoto(c *fiber.Ctx) error {
	return handlePhotoUpload(c, bucketSingerPhotos, "Foto penyanyi berhasil diunggah", "owner", "admin", "event_manager")
}
