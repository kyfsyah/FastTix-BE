package controllers

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
)

const organizerRegistrationInvitationSubject = "Undangan Pendaftaran Organizer FastTix"

var (
	loadSMTPConfigFunc = config.LoadSMTPConfig
	sendHTMLEmailFunc  = config.SendHTMLEmail
)

type createOrganizerRegistrationInvitationRequest struct {
	Email string `json:"email"`
}

type organizerRegistrationInvitationResponse struct {
	Message string                                  `json:"message"`
	Data    *models.OrganizerRegistrationInvitation `json:"data,omitempty"`
}

type validateOrganizerInvitationData struct {
	Email     string    `json:"email"`
	ExpiresAt time.Time `json:"expires_at"`
	Status    string    `json:"status"`
}

type validateOrganizerInvitationResponse struct {
	Message string                           `json:"message"`
	Data    *validateOrganizerInvitationData `json:"data,omitempty"`
}

func isValidInvitationTokenFormat(token string) bool {
	if len(token) != 64 {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}

func hashInvitationToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

func generateSecureInvitationToken() (string, string, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return "", "", err
	}
	rawToken := hex.EncodeToString(tokenBytes)
	sum := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(sum[:])
	return rawToken, tokenHash, nil
}

func buildOrganizerInvitationEmailHTML(inviteLink string, expiresAt time.Time) string {
	safeLink := html.EscapeString(inviteLink)
	expiryText := expiresAt.UTC().Format("02 Jan 2006 15:04 UTC")
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="id">
<head>
  <meta charset="UTF-8">
  <title>Undangan Pendaftaran Organizer FastTix</title>
</head>
<body style="font-family: Arial, sans-serif; color: #1f2937; line-height: 1.6;">
  <h2>Undangan Pendaftaran Organizer FastTix</h2>
  <p>Halo,</p>
  <p>Anda diundang oleh tim FastTix untuk mendaftar dan membuat akun Organizer.</p>
  <p>Silakan klik tautan berikut untuk menyelesaikan pendaftaran:</p>
  <p><a href="%s" style="display:inline-block;padding:10px 18px;background-color:#2563eb;color:#ffffff;text-decoration:none;border-radius:6px;">Terima Undangan Organizer</a></p>
  <p>Atau salin tautan berikut ke browser Anda:<br><a href="%s">%s</a></p>
  <p><strong>Catatan:</strong> Tautan ini berlaku selama 24 jam (hingga %s) dan hanya dapat digunakan satu kali.</p>
  <p>Jika Anda tidak merasa meminta undangan ini, silakan abaikan email ini.</p>
</body>
</html>`, safeLink, safeLink, safeLink, html.EscapeString(expiryText))
}

// CreateOrganizerRegistrationInvitation - POST /api/organizer-registration-invitations (Protected + AdminOnly)
func CreateOrganizerRegistrationInvitation(c *fiber.Ctx) error {
	req := new(createOrganizerRegistrationInvitationRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if cleanEmail == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Email wajib diisi",
		})
	}
	if !isValidEmail(cleanEmail) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format email tidak valid",
		})
	}

	actorID, _ := getAuthUser(c)
	if actorID <= 0 {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	db := config.DB.WithContext(c.UserContext())

	var existingUserCount int64
	if err := db.Model(&models.User{}).
		Where("LOWER(email) = ?", cleanEmail).
		Count(&existingUserCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa data pengguna",
		})
	}
	if existingUserCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Email sudah terdaftar sebagai pengguna",
		})
	}

	var pendingInviteCount int64
	if err := db.Model(&models.OrganizerRegistrationInvitation{}).
		Where("LOWER(email) = ? AND status = ?", cleanEmail, "pending").
		Count(&pendingInviteCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa undangan yang masih aktif",
		})
	}
	if pendingInviteCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Undangan pendaftaran organizer yang masih pending sudah ada untuk email ini",
		})
	}

	smtpCfg, err := loadSMTPConfigFunc()
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan pengiriman email belum dikonfigurasi dengan benar",
		})
	}

	rawToken, tokenHash, err := generateSecureInvitationToken()
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal membuat token undangan",
		})
	}

	now := time.Now()
	expiresAt := now.Add(24 * time.Hour)
	inviterID := actorID

	invitation := models.OrganizerRegistrationInvitation{
		Email:     cleanEmail,
		InvitedBy: &inviterID,
		TokenHash: tokenHash,
		Status:    "pending",
		ExpiresAt: expiresAt,
	}

	if err := db.Create(&invitation).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Undangan pendaftaran organizer yang masih pending sudah ada untuk email ini",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyimpan undangan pendaftaran organizer",
		})
	}

	inviteLink := fmt.Sprintf("%s/organizer/register?token=%s", smtpCfg.FrontendURL, url.QueryEscape(rawToken))
	emailHTML := buildOrganizerInvitationEmailHTML(inviteLink, expiresAt)

	if err := sendHTMLEmailFunc(cleanEmail, organizerRegistrationInvitationSubject, emailHTML); err != nil {
		// Batalkan status pending agar tidak mengunci pengiriman ulang jika email gagal terkirim
		_ = db.Model(&models.OrganizerRegistrationInvitation{}).
			Where("id = ?", invitation.ID).
			Updates(map[string]interface{}{
				"status":     "revoked",
				"updated_at": time.Now(),
			}).Error

		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Undangan gagal dikirim melalui email. Silakan coba lagi nanti.",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(organizerRegistrationInvitationResponse{
		Message: "Undangan pendaftaran organizer berhasil dikirim",
		Data:    &invitation,
	})
}

// ValidateOrganizerRegistrationInvitation - GET /api/organizer-registration-invitations/validate?token=<token> (Public)
func ValidateOrganizerRegistrationInvitation(c *fiber.Ctx) error {
	rawToken := strings.TrimSpace(c.Query("token"))
	if rawToken == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Token undangan wajib diisi",
		})
	}
	if !isValidInvitationTokenFormat(rawToken) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format token undangan tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	tokenHash := hashInvitationToken(rawToken)

	var invitation models.OrganizerRegistrationInvitation
	if err := config.DB.WithContext(c.UserContext()).
		Where("token_hash = ?", tokenHash).
		First(&invitation).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Undangan tidak ditemukan atau tidak valid",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memvalidasi undangan",
		})
	}

	statusLower := strings.ToLower(strings.TrimSpace(invitation.Status))
	switch statusLower {
	case "accepted":
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Undangan sudah digunakan dan tidak dapat digunakan kembali",
		})
	case "revoked":
		return c.Status(fiber.StatusGone).JSON(models.ErrorResponse{
			Message: "Undangan telah dicabut dan tidak dapat digunakan",
		})
	case "expired":
		return c.Status(fiber.StatusGone).JSON(models.ErrorResponse{
			Message: "Undangan sudah kedaluwarsa",
		})
	case "pending":
		if !invitation.ExpiresAt.After(time.Now()) {
			return c.Status(fiber.StatusGone).JSON(models.ErrorResponse{
				Message: "Undangan sudah kedaluwarsa",
			})
		}
	default:
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Undangan tidak dapat digunakan",
		})
	}

	return c.JSON(validateOrganizerInvitationResponse{
		Message: "Undangan valid",
		Data: &validateOrganizerInvitationData{
			Email:     invitation.Email,
			ExpiresAt: invitation.ExpiresAt,
			Status:    statusLower,
		},
	})
}
