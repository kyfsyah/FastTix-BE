package controllers

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

var (
	errAcceptInviteNotFound      = errors.New("undangan tidak ditemukan atau tidak valid")
	errAcceptInviteAlreadyUsed   = errors.New("undangan sudah digunakan dan tidak dapat digunakan kembali")
	errAcceptInviteRevoked       = errors.New("undangan telah dicabut dan tidak dapat digunakan")
	errAcceptInviteExpired       = errors.New("undangan sudah kedaluwarsa")
	errAcceptInviteInvalidStatus = errors.New("undangan tidak dapat digunakan")
	errAcceptInviteEmailTaken    = errors.New("email sudah terdaftar sebagai pengguna")
	errAcceptInviteSlugTaken     = errors.New("slug organizer sudah digunakan")
	errAcceptInviteRoleMissing   = errors.New("role organizer tidak ditemukan pada sistem")
	errAcceptInviteOwnerConflict = errors.New("konflik kepemilikan organizer")
)

var organizerSlugRegex = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func isValidOrganizerSlug(slug string) bool {
	return organizerSlugRegex.MatchString(slug)
}

type acceptOrganizerRegistrationInvitationRequest struct {
	Token         string  `json:"token"`
	NamaOrganizer string  `json:"nama_organizer"`
	Slug          string  `json:"slug"`
	Password      string  `json:"password"`
	NoHP          *string `json:"no_hp"`
	Alamat        *string `json:"alamat"`
	Deskripsi     *string `json:"deskripsi"`
}

type acceptInvitationUserData struct {
	ID    int    `json:"id"`
	Nama  string `json:"nama"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

type acceptInvitationOrganizerData struct {
	ID            int    `json:"id"`
	NamaOrganizer string `json:"nama_organizer"`
	Slug          string `json:"slug"`
	Status        string `json:"status"`
}

type acceptInvitationMembershipData struct {
	Role   string `json:"role"`
	Status string `json:"status"`
}

type acceptOrganizerInvitationData struct {
	User       acceptInvitationUserData       `json:"user"`
	Organizer  acceptInvitationOrganizerData  `json:"organizer"`
	Membership acceptInvitationMembershipData `json:"membership"`
}

type acceptOrganizerInvitationResponse struct {
	Message string                        `json:"message"`
	Data    acceptOrganizerInvitationData `json:"data"`
}

// AcceptOrganizerRegistrationInvitation - POST /api/organizer-registration-invitations/accept (Public)
func AcceptOrganizerRegistrationInvitation(c *fiber.Ctx) error {
	req := new(acceptOrganizerRegistrationInvitationRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	rawToken := strings.TrimSpace(req.Token)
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

	cleanNamaOrg := strings.TrimSpace(req.NamaOrganizer)
	if cleanNamaOrg == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nama_organizer wajib diisi",
		})
	}

	cleanSlug := strings.ToLower(strings.TrimSpace(req.Slug))
	if cleanSlug == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "slug wajib diisi",
		})
	}
	if !isValidOrganizerSlug(cleanSlug) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format slug tidak valid (gunakan huruf kecil, angka, dan tanda hubung)",
		})
	}

	if strings.TrimSpace(req.Password) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Password wajib diisi",
		})
	}
	if utf8.RuneCountInString(req.Password) < 8 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Password minimal 8 karakter",
		})
	}
	if len(req.Password) > 72 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Password maksimal 72 byte",
		})
	}

	var noHP *string
	if req.NoHP != nil && strings.TrimSpace(*req.NoHP) != "" {
		cleanedPhone := strings.TrimSpace(*req.NoHP)
		if !isValidPhone(cleanedPhone) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Format nomor HP tidak valid (minimal 10-15 digit angka)",
			})
		}
		noHP = &cleanedPhone
	}
	alamat := trimOptionalString(req.Alamat)
	deskripsi := trimOptionalString(req.Deskripsi)

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses keamanan password",
		})
	}

	tokenHash := hashInvitationToken(rawToken)

	var createdUser models.User
	var createdOrganizer models.Organizer
	var createdMember models.OrganizerMember
	var roleName string

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		var invitation models.OrganizerRegistrationInvitation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("token_hash = ?", tokenHash).
			First(&invitation).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errAcceptInviteNotFound
			}
			return err
		}

		now := time.Now()
		statusLower := strings.ToLower(strings.TrimSpace(invitation.Status))
		switch statusLower {
		case "accepted":
			return errAcceptInviteAlreadyUsed
		case "revoked":
			return errAcceptInviteRevoked
		case "expired":
			return errAcceptInviteExpired
		case "pending":
			if !invitation.ExpiresAt.After(now) {
				return errAcceptInviteExpired
			}
		default:
			return errAcceptInviteInvalidStatus
		}

		inviteEmail := strings.ToLower(strings.TrimSpace(invitation.Email))

		var existingUserCount int64
		if err := tx.Model(&models.User{}).
			Where("LOWER(email) = ?", inviteEmail).
			Count(&existingUserCount).Error; err != nil {
			return err
		}
		if existingUserCount > 0 {
			return errAcceptInviteEmailTaken
		}

		var existingSlugCount int64
		if err := tx.Model(&models.Organizer{}).
			Where("LOWER(slug) = ?", cleanSlug).
			Count(&existingSlugCount).Error; err != nil {
			return err
		}
		if existingSlugCount > 0 {
			return errAcceptInviteSlugTaken
		}

		var organizerRole models.Role
		if err := tx.Where("LOWER(nama_role) = ?", "organizer").
			First(&organizerRole).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errAcceptInviteRoleMissing
			}
			return err
		}
		roleName = strings.ToLower(strings.TrimSpace(organizerRole.NamaRole))

		createdUser = models.User{
			Nama:     cleanNamaOrg,
			Email:    inviteEmail,
			Password: string(hashedPassword),
			NoHP:     noHP,
			RoleID:   organizerRole.ID,
		}
		if err := tx.Create(&createdUser).Error; err != nil {
			return err
		}

		createdOrganizer = models.Organizer{
			NamaOrganizer: cleanNamaOrg,
			Slug:          cleanSlug,
			Deskripsi:     deskripsi,
			Email:         inviteEmail,
			NoHP:          noHP,
			Alamat:        alamat,
			Status:        "active",
			CreatedBy:     nil,
		}
		if err := tx.Create(&createdOrganizer).Error; err != nil {
			return err
		}

		joinedAt := now
		createdMember = models.OrganizerMember{
			OrganizerID: createdOrganizer.ID,
			UserID:      createdUser.ID,
			Role:        "owner",
			Status:      "active",
			JoinedAt:    &joinedAt,
		}
		if err := tx.Create(&createdMember).Error; err != nil {
			return err
		}

		res := tx.Model(&models.OrganizerRegistrationInvitation{}).
			Where("id = ? AND status = ? AND expires_at > ?", invitation.ID, "pending", now).
			Updates(map[string]interface{}{
				"status":      "accepted",
				"accepted_at": now,
				"updated_at":  now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errAcceptInviteAlreadyUsed
		}

		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, errAcceptInviteNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Undangan tidak ditemukan atau tidak valid",
			})
		case errors.Is(err, errAcceptInviteAlreadyUsed):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Undangan sudah digunakan dan tidak dapat digunakan kembali",
			})
		case errors.Is(err, errAcceptInviteRevoked):
			return c.Status(fiber.StatusGone).JSON(models.ErrorResponse{
				Message: "Undangan telah dicabut dan tidak dapat digunakan",
			})
		case errors.Is(err, errAcceptInviteExpired):
			return c.Status(fiber.StatusGone).JSON(models.ErrorResponse{
				Message: "Undangan sudah kedaluwarsa",
			})
		case errors.Is(err, errAcceptInviteInvalidStatus):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Undangan tidak dapat digunakan",
			})
		case errors.Is(err, errAcceptInviteEmailTaken):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Email sudah terdaftar sebagai pengguna",
			})
		case errors.Is(err, errAcceptInviteSlugTaken):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Slug organizer sudah digunakan",
			})
		case errors.Is(err, errAcceptInviteRoleMissing):
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Role organizer tidak ditemukan pada sistem",
			})
		case errors.Is(err, errAcceptInviteOwnerConflict):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Organizer sudah memiliki owner aktif",
			})
		case isUniqueConstraintError(err):
			errLower := strings.ToLower(err.Error())
			switch {
			case strings.Contains(errLower, "slug"):
				return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
					Message: "Slug organizer sudah digunakan",
				})
			case strings.Contains(errLower, "email"):
				return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
					Message: "Email sudah terdaftar sebagai pengguna",
				})
			case strings.Contains(errLower, "owner") || strings.Contains(errLower, "organizer_member"):
				return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
					Message: "Organizer sudah memiliki owner aktif",
				})
			default:
				return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
					Message: "Data pendaftaran organizer bentrok dengan data yang sudah ada",
				})
			}
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memproses penerimaan undangan organizer",
			})
		}
	}

	return c.Status(fiber.StatusCreated).JSON(acceptOrganizerInvitationResponse{
		Message: "Pendaftaran organizer berhasil. Silakan login.",
		Data: acceptOrganizerInvitationData{
			User: acceptInvitationUserData{
				ID:    createdUser.ID,
				Nama:  createdUser.Nama,
				Email: createdUser.Email,
				Role:  roleName,
			},
			Organizer: acceptInvitationOrganizerData{
				ID:            createdOrganizer.ID,
				NamaOrganizer: createdOrganizer.NamaOrganizer,
				Slug:          createdOrganizer.Slug,
				Status:        createdOrganizer.Status,
			},
			Membership: acceptInvitationMembershipData{
				Role:   createdMember.Role,
				Status: createdMember.Status,
			},
		},
	})
}
