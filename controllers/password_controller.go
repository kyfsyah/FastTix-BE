package controllers

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"math/big"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	forgotPasswordGenericMessage = "Jika email terdaftar di sistem kami, kode OTP 6 digit telah dikirim ke email Anda"
	forgotPasswordOTPSubject     = "Kode OTP Reset Password FastTix"
	forgotPasswordOTPEmailWindow = 5 * time.Minute
	forgotPasswordOTPEmailMaxReq = 3
	passwordResetOTPTTL          = 5 * time.Minute
	maxPasswordResetOTPAttempts  = 5
)

var (
	errPasswordUserNotFound    = errors.New("pengguna tidak ditemukan")
	errResetOTPInvalid         = errors.New("kode OTP tidak valid")
	errResetOTPExpired         = errors.New("kode OTP sudah kedaluwarsa")
	errResetOTPAlreadyUsed     = errors.New("kode OTP sudah digunakan")
	errResetOTPMaxAttempts     = errors.New("batas percobaan kode OTP tercapai")
	errResetPasswordHashFailed = errors.New("gagal memproses hash password")

	passwordNowFunc      = func() time.Time { return time.Now().UTC() }
	resetOTPEmailLimiter = newEmailRateLimiter(forgotPasswordOTPEmailMaxReq, forgotPasswordOTPEmailWindow)
)

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	ConfirmPassword string `json:"confirm_password"`
}

type forgotPasswordRequest struct {
	Email string `json:"email"`
}

type resetPasswordRequest struct {
	Email           string `json:"email"`
	OTP             string `json:"otp"`
	NewPassword     string `json:"new_password"`
	ConfirmPassword string `json:"confirm_password"`
}

// emailRateLimiter membatasi jumlah permintaan OTP per alamat email agar tidak bisa di-spam,
// sekaligus menghindari kebocoran status apakah email terdaftar atau belum.
type emailRateLimiter struct {
	mu       sync.Mutex
	max      int
	window   time.Duration
	requests map[string][]time.Time
}

func newEmailRateLimiter(max int, window time.Duration) *emailRateLimiter {
	return &emailRateLimiter{
		max:      max,
		window:   window,
		requests: make(map[string][]time.Time),
	}
}

func (l *emailRateLimiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-l.window)
	if len(l.requests) > 1000 {
		for k, times := range l.requests {
			filtered := filterRecentTimes(times, cutoff)
			if len(filtered) == 0 {
				delete(l.requests, k)
			} else {
				l.requests[k] = filtered
			}
		}
	}

	recent := filterRecentTimes(l.requests[key], cutoff)
	if len(recent) >= l.max {
		l.requests[key] = recent
		return false
	}

	recent = append(recent, now)
	l.requests[key] = recent
	return true
}

func (l *emailRateLimiter) RefundLast(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	times := l.requests[key]
	if len(times) == 0 {
		return
	}
	if len(times) == 1 {
		delete(l.requests, key)
		return
	}
	l.requests[key] = times[:len(times)-1]
}

func (l *emailRateLimiter) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = make(map[string][]time.Time)
}

func filterRecentTimes(times []time.Time, cutoff time.Time) []time.Time {
	var recent []time.Time
	for _, ts := range times {
		if ts.After(cutoff) {
			recent = append(recent, ts)
		}
	}
	return recent
}

func validateNewPasswordPair(newPassword, confirmPassword string) string {
	if strings.TrimSpace(newPassword) == "" {
		return "Password baru wajib diisi"
	}
	if utf8.RuneCountInString(newPassword) < 8 {
		return "Password baru minimal 8 karakter"
	}
	if len(newPassword) > 72 {
		return "Password baru maksimal 72 byte"
	}
	if confirmPassword == "" {
		return "Konfirmasi password baru wajib diisi"
	}
	if newPassword != confirmPassword {
		return "Password baru dan konfirmasi password tidak sama"
	}
	return ""
}

func isSixDigitNumericOTP(otp string) bool {
	if len(otp) != 6 {
		return false
	}
	for i := 0; i < len(otp); i++ {
		if otp[i] < '0' || otp[i] > '9' {
			return false
		}
	}
	return true
}

func generateSixDigitOTP() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func hashPasswordResetOTP(userID int, otp string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", userID, otp)))
	return hex.EncodeToString(sum[:])
}

func buildForgotPasswordOTPEmailHTML(nama, otp string, expiresAt time.Time) string {
	displayName := strings.TrimSpace(nama)
	if displayName == "" {
		displayName = "Pelanggan FastTix"
	}
	expiryText := expiresAt.UTC().Format("02 Jan 2006 15:04 UTC")
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="id">
<head>
  <meta charset="UTF-8">
  <title>Kode OTP Reset Password FastTix</title>
</head>
<body style="font-family: Arial, sans-serif; color: #1f2937; line-height: 1.6;">
  <h2>Reset Password FastTix</h2>
  <p>Halo %s,</p>
  <p>Kami menerima permintaan untuk mereset password akun FastTix Anda.</p>
  <p>Gunakan kode OTP berikut untuk melanjutkan proses reset password:</p>
  <p style="font-size: 28px; font-weight: bold; letter-spacing: 6px; color: #1d35b8; margin: 20px 0;">%s</p>
  <p><strong>Catatan Keamanan:</strong> Kode OTP ini hanya berlaku selama 5 menit (hingga %s) dan hanya dapat digunakan satu kali. Jangan bagikan kode ini kepada siapa pun.</p>
  <p>Jika Anda tidak merasa meminta reset password, silakan abaikan email ini.</p>
</body>
</html>`, html.EscapeString(displayName), html.EscapeString(otp), html.EscapeString(expiryText))
}

// ChangePassword - POST /api/change-password (Protected)
func ChangePassword(c *fiber.Ctx) error {
	userID, ok := c.Locals("userID").(int)
	if !ok || userID <= 0 {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi pengguna tidak valid",
		})
	}

	req := new(changePasswordRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if strings.TrimSpace(req.CurrentPassword) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Password lama wajib diisi",
		})
	}

	if errMsg := validateNewPasswordPair(req.NewPassword, req.ConfirmPassword); errMsg != "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	if req.NewPassword == req.CurrentPassword {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Password baru tidak boleh sama dengan password lama",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	db := config.DB.WithContext(c.UserContext())

	var user models.User
	if err := db.Table("users").
		Select("id, password").
		Where("id = ?", userID).
		First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memverifikasi data pengguna",
		})
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.CurrentPassword)); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Password lama tidak sesuai",
		})
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses keamanan password",
		})
	}

	now := passwordNowFunc()
	err = db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&models.User{}).
			Where("id = ?", userID).
			Updates(map[string]interface{}{
				"password":   string(hashedPassword),
				"updated_at": now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errPasswordUserNotFound
		}

		if err := tx.Model(&models.RefreshToken{}).
			Where("user_id = ? AND revoked_at IS NULL", userID).
			Update("revoked_at", now).Error; err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, errPasswordUserNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui password",
		})
	}

	return c.JSON(models.SuccessResponse{
		Message: "Password berhasil diperbarui. Silakan login kembali dengan password baru Anda.",
	})
}

// ForgotPassword - POST /api/forgot-password (Public)
func ForgotPassword(c *fiber.Ctx) error {
	req := new(forgotPasswordRequest)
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
	if utf8.RuneCountInString(cleanEmail) > 150 || !isValidEmail(cleanEmail) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format email tidak valid",
		})
	}

	now := passwordNowFunc()
	if !resetOTPEmailLimiter.Allow(cleanEmail, now) {
		return c.Status(fiber.StatusTooManyRequests).JSON(models.ErrorResponse{
			Message: "Terlalu banyak permintaan kode OTP. Silakan tunggu beberapa menit sebelum mencoba lagi.",
		})
	}

	if config.DB == nil {
		resetOTPEmailLimiter.RefundLast(cleanEmail)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	db := config.DB.WithContext(c.UserContext())

	var user models.User
	if err := db.Table("users").
		Select("id, nama, email").
		Where("LOWER(email) = ?", cleanEmail).
		First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Jangan membocorkan apakah email terdaftar atau tidak.
			return c.JSON(models.SuccessResponse{
				Message: forgotPasswordGenericMessage,
			})
		}
		resetOTPEmailLimiter.RefundLast(cleanEmail)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses permintaan reset password",
		})
	}

	if _, err := loadSMTPConfigFunc(); err != nil {
		resetOTPEmailLimiter.RefundLast(cleanEmail)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan pengiriman email belum dikonfigurasi dengan benar",
		})
	}

	rawOTP, err := generateSixDigitOTP()
	if err != nil {
		resetOTPEmailLimiter.RefundLast(cleanEmail)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal membuat kode OTP",
		})
	}

	expiresAt := now.Add(passwordResetOTPTTL)
	otpRecord := models.PasswordResetOTP{
		UserID:    user.ID,
		OTPHash:   hashPasswordResetOTP(user.ID, rawOTP),
		ExpiresAt: expiresAt,
		Attempts:  0,
		CreatedAt: now,
	}

	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.PasswordResetOTP{}).
			Where("user_id = ? AND used_at IS NULL", user.ID).
			Update("used_at", now).Error; err != nil {
			return err
		}
		return tx.Create(&otpRecord).Error
	}); err != nil {
		resetOTPEmailLimiter.RefundLast(cleanEmail)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyimpan kode OTP reset password",
		})
	}

	emailHTML := buildForgotPasswordOTPEmailHTML(user.Nama, rawOTP, expiresAt)
	if err := sendHTMLEmailFunc(user.Email, forgotPasswordOTPSubject, emailHTML); err != nil {
		failedAt := passwordNowFunc()
		_ = db.Model(&models.PasswordResetOTP{}).
			Where("id = ? AND used_at IS NULL", otpRecord.ID).
			Update("used_at", failedAt).Error
		resetOTPEmailLimiter.RefundLast(cleanEmail)
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengirim email OTP. Silakan coba lagi nanti.",
		})
	}

	return c.JSON(models.SuccessResponse{
		Message: forgotPasswordGenericMessage,
	})
}

// ResetPassword - POST /api/reset-password (Public)
func ResetPassword(c *fiber.Ctx) error {
	req := new(resetPasswordRequest)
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
	if utf8.RuneCountInString(cleanEmail) > 150 || !isValidEmail(cleanEmail) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format email tidak valid",
		})
	}

	cleanOTP := strings.TrimSpace(req.OTP)
	if cleanOTP == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Kode OTP wajib diisi",
		})
	}
	if !isSixDigitNumericOTP(cleanOTP) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Kode OTP harus berupa 6 digit angka",
		})
	}

	if errMsg := validateNewPasswordPair(req.NewPassword, req.ConfirmPassword); errMsg != "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var outcomeErr error
	now := passwordNowFunc()

	txErr := config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		var user models.User
		if err := tx.Table("users").
			Select("id, email").
			Where("LOWER(email) = ?", cleanEmail).
			First(&user).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errResetOTPInvalid
			}
			return err
		}

		var otpRecord models.PasswordResetOTP
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("user_id = ?", user.ID).
			Order("created_at DESC, id DESC").
			First(&otpRecord).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errResetOTPInvalid
			}
			return err
		}

		if otpRecord.Attempts >= maxPasswordResetOTPAttempts {
			return errResetOTPMaxAttempts
		}
		if otpRecord.UsedAt != nil {
			return errResetOTPAlreadyUsed
		}
		if !otpRecord.ExpiresAt.After(now) {
			return errResetOTPExpired
		}

		expectedHash := hashPasswordResetOTP(user.ID, cleanOTP)
		if subtle.ConstantTimeCompare([]byte(expectedHash), []byte(otpRecord.OTPHash)) != 1 {
			newAttempts := otpRecord.Attempts + 1
			updates := map[string]interface{}{
				"attempts": newAttempts,
			}
			if newAttempts >= maxPasswordResetOTPAttempts {
				updates["used_at"] = now
				outcomeErr = errResetOTPMaxAttempts
			} else {
				outcomeErr = errResetOTPInvalid
			}
			// Commit penambahan attempts agar brute force tidak ter-rollback.
			if err := tx.Model(&models.PasswordResetOTP{}).
				Where("id = ? AND used_at IS NULL", otpRecord.ID).
				Updates(updates).Error; err != nil {
				return err
			}
			return nil
		}

		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
		if err != nil {
			return errResetPasswordHashFailed
		}

		consumeRes := tx.Model(&models.PasswordResetOTP{}).
			Where("id = ? AND used_at IS NULL", otpRecord.ID).
			Update("used_at", now)
		if consumeRes.Error != nil {
			return consumeRes.Error
		}
		if consumeRes.RowsAffected != 1 {
			return errResetOTPAlreadyUsed
		}

		userRes := tx.Model(&models.User{}).
			Where("id = ?", user.ID).
			Updates(map[string]interface{}{
				"password":   string(hashedPassword),
				"updated_at": now,
			})
		if userRes.Error != nil {
			return userRes.Error
		}
		if userRes.RowsAffected == 0 {
			return errResetOTPInvalid
		}

		if err := tx.Model(&models.RefreshToken{}).
			Where("user_id = ? AND revoked_at IS NULL", user.ID).
			Update("revoked_at", now).Error; err != nil {
			return err
		}

		return nil
	})

	finalErr := txErr
	if finalErr == nil {
		finalErr = outcomeErr
	}

	if finalErr != nil {
		switch {
		case errors.Is(finalErr, errResetOTPInvalid):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kode OTP tidak valid",
			})
		case errors.Is(finalErr, errResetOTPExpired):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kode OTP sudah kedaluwarsa. Silakan minta kode OTP baru.",
			})
		case errors.Is(finalErr, errResetOTPAlreadyUsed):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kode OTP sudah digunakan dan tidak dapat digunakan kembali",
			})
		case errors.Is(finalErr, errResetOTPMaxAttempts):
			return c.Status(fiber.StatusTooManyRequests).JSON(models.ErrorResponse{
				Message: "Batas percobaan kode OTP telah tercapai. Silakan minta kode OTP baru.",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal mereset password pengguna",
			})
		}
	}

	return c.JSON(models.SuccessResponse{
		Message: "Password berhasil direset. Silakan login dengan password baru Anda.",
	})
}
