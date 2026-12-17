package controllers

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

func getJWTSecret() (string, error) {
	secretKey := strings.TrimSpace(os.Getenv("JWT_SECRET"))
	if secretKey == "" {
		return "", errors.New("JWT_SECRET belum dikonfigurasi pada environment variables")
	}
	return secretKey, nil
}

func extractUserIDFromClaims(claims jwt.MapClaims) (int, bool) {
	return middleware.ExtractUserIDFromClaims(claims)
}

func Register(c *fiber.Ctx) error {
	req := new(models.RegisterRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	// Validasi nama
	cleanName := strings.TrimSpace(req.Nama)
	if cleanName == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama wajib diisi",
		})
	}

	// Normalisasi email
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

	// Validasi nomor HP jika disertakan (kolom no_hp di database bersifat nullable)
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

	// Validasi password (tanpa mengubah password asli dengan TrimSpace sebelum hashing)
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

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	// 1. Pengecekan awal email terdaftar
	var count int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.User{}).
		Where("LOWER(email) = ?", cleanEmail).Count(&count).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Terjadi kesalahan pada server saat memproses registrasi",
		})
	}
	if count > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Email sudah digunakan",
		})
	}

	// 2. Hash password menggunakan bcrypt
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses keamanan password",
		})
	}

	// 3. Lookup role 'customer' dari tabel roles (tanpa hardcode ID fallback)
	var customerRole models.Role
	if err := config.DB.WithContext(c.UserContext()).
		Where("LOWER(nama_role) = ?", "customer").
		First(&customerRole).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses registrasi: Role default tidak ditemukan pada sistem",
		})
	}

	newUser := models.User{
		Nama:     cleanName,
		Email:    cleanEmail,
		Password: string(hashedPassword),
		NoHP:     noHP,
		RoleID:   customerRole.ID,
	}

	// 4. Insert user ke database dengan penanganan race condition (unique constraint)
	if err := config.DB.WithContext(c.UserContext()).Create(&newUser).Error; err != nil {
		errLower := strings.ToLower(err.Error())
		if strings.Contains(errLower, "duplicate key") ||
			strings.Contains(errLower, "unique constraint") ||
			strings.Contains(errLower, "23505") {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Email sudah digunakan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyimpan data pengguna",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(models.SuccessResponse{
		Message: "Registrasi berhasil",
	})
}

func Login(c *fiber.Ctx) error {
	req := new(models.LoginRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if cleanEmail == "" || strings.TrimSpace(req.Password) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Email dan password wajib diisi",
		})
	}

	if !isValidEmail(cleanEmail) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format email tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var user models.User
	var hashedPassword string

	// Query user dengan role terbaru dari database
	err := config.DB.WithContext(c.UserContext()).Table("users").
		Select("users.id, users.nama, users.email, users.password, users.no_hp, users.role_id, roles.nama_role as role").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("LOWER(users.email) = ?", cleanEmail).
		Row().Scan(&user.ID, &user.Nama, &user.Email, &hashedPassword, &user.NoHP, &user.RoleID, &user.Role)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Pesan umum untuk mencegah kebocoran informasi apakah email terdaftar
			return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
				Message: "Email atau password salah",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Terjadi kesalahan pada server saat memproses login",
		})
	}

	// Bandingkan password bcrypt
	if err := bcrypt.CompareHashAndPassword([]byte(hashedPassword), []byte(req.Password)); err != nil {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Email atau password salah",
		})
	}

	// Normalisasi role pengguna
	user.Role = strings.ToLower(strings.TrimSpace(user.Role))

	// Buat access token dan refresh token
	accessToken, refreshToken, refreshExpiresAt, err := generateTokens(user)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal membuat sesi autentikasi",
		})
	}

	// Simpan hash SHA-256 dari refresh token ke database
	refreshTokenRecord := models.RefreshToken{
		UserID:    user.ID,
		TokenHash: hashRefreshToken(refreshToken),
		ExpiresAt: refreshExpiresAt,
	}
	if err := config.DB.WithContext(c.UserContext()).Create(&refreshTokenRecord).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menyimpan sesi autentikasi",
		})
	}

	return c.JSON(models.LoginResponse{
		Message:      "Login berhasil",
		Token:        accessToken,
		RefreshToken: refreshToken,
		User:         user,
	})
}

var errRefreshTokenAlreadyUsed = errors.New("refresh token sudah digunakan atau dicabut")

// RefreshToken - POST /api/refresh (Menukar refresh token lama dengan access token baru)
func RefreshToken(c *fiber.Ctx) error {
	req := new(models.RefreshRequest)
	if err := c.BodyParser(req); err != nil || strings.TrimSpace(req.RefreshToken) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid atau refresh_token kosong",
		})
	}

	rawRefreshToken := strings.TrimSpace(req.RefreshToken)

	secretKey, err := getJWTSecret()
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Konfigurasi server keamanan belum diatur",
		})
	}

	// Parsing refresh token dengan validasi ketat algoritma HS256 dan kewajiban klaim exp
	token, err := jwt.Parse(rawRefreshToken, func(token *jwt.Token) (interface{}, error) {
		if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, errors.New("algoritma signing tidak valid")
		}
		return []byte(secretKey), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())

	if err != nil || !token.Valid {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Refresh token tidak valid atau telah kadaluarsa",
		})
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Klaim token tidak valid",
		})
	}

	// Validasi klaim exp
	if expVal, ok := claims["exp"]; !ok || expVal == nil {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Refresh token wajib memiliki masa kadaluarsa (exp)",
		})
	}

	// Pastikan jenis token adalah refresh token
	if tokenType, ok := claims["token_type"].(string); !ok || tokenType != "refresh" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Token yang diberikan bukan refresh token yang sah",
		})
	}

	userID, ok := extractUserIDFromClaims(claims)
	if !ok || userID <= 0 {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Data pengguna pada token tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	// Hitung SHA-256 hash dan verifikasi token pada database
	tokenHash := hashRefreshToken(rawRefreshToken)
	var storedToken models.RefreshToken
	if err := config.DB.WithContext(c.UserContext()).
		Where("token_hash = ?", tokenHash).
		First(&storedToken).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
				Message: "Refresh token tidak valid atau tidak terdaftar",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Terjadi kesalahan pada server saat memverifikasi refresh token",
		})
	}

	now := time.Now()
	if storedToken.UserID != userID || storedToken.RevokedAt != nil || !storedToken.ExpiresAt.After(now) {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Refresh token telah dicabut atau kadaluarsa",
		})
	}

	// Ambil data dan role pengguna terbaru langsung dari database
	var user models.User
	err = config.DB.WithContext(c.UserContext()).Table("users").
		Select("users.id, users.nama, users.email, users.no_hp, users.role_id, roles.nama_role as role").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("users.id = ?", userID).
		First(&user).Error

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Terjadi kesalahan pada server saat memverifikasi pengguna",
		})
	}

	user.Role = strings.ToLower(strings.TrimSpace(user.Role))

	// Buat access token & refresh token baru
	newAccessToken, newRefreshToken, newRefreshExpiresAt, err := generateTokens(user)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui sesi autentikasi",
		})
	}

	// Rotasi atomik dalam transaksi: cabut token lama dan simpan hash token baru
	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		revokedAt := time.Now()
		res := tx.Model(&models.RefreshToken{}).
			Where("id = ? AND revoked_at IS NULL AND expires_at > ?", storedToken.ID, revokedAt).
			Update("revoked_at", revokedAt)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errRefreshTokenAlreadyUsed
		}

		newTokenRecord := models.RefreshToken{
			UserID:    user.ID,
			TokenHash: hashRefreshToken(newRefreshToken),
			ExpiresAt: newRefreshExpiresAt,
		}
		if err := tx.Create(&newTokenRecord).Error; err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, errRefreshTokenAlreadyUsed) {
			return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
				Message: "Refresh token telah digunakan atau dicabut",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui sesi autentikasi",
		})
	}

	return c.JSON(models.RefreshResponse{
		Message:      "Token berhasil diperbarui",
		Token:        newAccessToken,
		RefreshToken: newRefreshToken,
	})
}

// Logout - POST /api/logout (Mencabut refresh token aktif)
func Logout(c *fiber.Ctx) error {
	req := new(models.RefreshRequest)
	if err := c.BodyParser(req); err != nil || strings.TrimSpace(req.RefreshToken) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid atau refresh_token kosong",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	tokenHash := hashRefreshToken(strings.TrimSpace(req.RefreshToken))
	now := time.Now()

	res := config.DB.WithContext(c.UserContext()).
		Model(&models.RefreshToken{}).
		Where("token_hash = ? AND revoked_at IS NULL AND expires_at > ?", tokenHash, now).
		Update("revoked_at", now)
	if res.Error != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Terjadi kesalahan pada server saat memproses logout",
		})
	}
	if res.RowsAffected == 0 {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Refresh token tidak valid, sudah dicabut, atau telah kadaluarsa",
		})
	}

	return c.JSON(models.SuccessResponse{
		Message: "Logout berhasil",
	})
}

const (
	maxAccessExpMinutes = math.MaxInt64 / int64(time.Minute)
	maxRefreshExpDays   = math.MaxInt64 / int64(24*time.Hour)
)

func getAccessExpDuration() time.Duration {
	val := strings.TrimSpace(os.Getenv("JWT_ACCESS_EXP_MINUTES"))
	if minutes, err := strconv.ParseInt(val, 10, 64); err == nil && minutes > 0 && minutes <= maxAccessExpMinutes {
		return time.Duration(minutes) * time.Minute
	}
	return 15 * time.Minute // default 15 menit
}

func getRefreshExpDuration() time.Duration {
	val := strings.TrimSpace(os.Getenv("JWT_REFRESH_EXP_DAYS"))
	if days, err := strconv.ParseInt(val, 10, 64); err == nil && days > 0 && days <= maxRefreshExpDays {
		return time.Duration(days) * 24 * time.Hour
	}
	return 7 * 24 * time.Hour // default 7 hari
}

func hashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func generateTokens(user models.User) (string, string, time.Time, error) {
	secretKey, err := getJWTSecret()
	if err != nil {
		return "", "", time.Time{}, err
	}

	now := time.Now()

	// 1. Access Token (membawa identitas & role terbaru, masa aktif default 15 menit)
	accessToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    user.ID,
		"nama":       user.Nama,
		"email":      user.Email,
		"role_id":    user.RoleID,
		"role":       user.Role,
		"token_type": "access",
		"iat":        now.Unix(),
		"exp":        now.Add(getAccessExpDuration()).Unix(),
	})

	accessString, err := accessToken.SignedString([]byte(secretKey))
	if err != nil {
		return "", "", time.Time{}, err
	}

	// 2. Refresh Token (user_id, token_type, dan jti acak agar token_hash unik; masa aktif default 7 hari)
	jtiBytes := make([]byte, 16)
	if _, err := rand.Read(jtiBytes); err != nil {
		return "", "", time.Time{}, err
	}
	refreshExpiresAt := now.Add(getRefreshExpDuration())
	refreshToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    user.ID,
		"token_type": "refresh",
		"jti":        hex.EncodeToString(jtiBytes),
		"iat":        now.Unix(),
		"exp":        refreshExpiresAt.Unix(),
	})

	refreshString, err := refreshToken.SignedString([]byte(secretKey))
	if err != nil {
		return "", "", time.Time{}, err
	}

	return accessString, refreshString, refreshExpiresAt, nil
}

func Profile(c *fiber.Ctx) error {
	// Ambil userID dari Fiber Locals (telah divalidasi oleh middleware Protected dari database)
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

	// Ambil profil data user terbaru dari database
	var user models.User
	err := config.DB.WithContext(c.UserContext()).Table("users").
		Select("users.id, users.nama, users.email, users.no_hp, users.avatar_url, users.role_id, roles.nama_role as role, users.created_at, users.updated_at").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("users.id = ?", userID).
		First(&user).Error

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Terjadi kesalahan pada server saat mengambil profil pengguna",
		})
	}

	user.Role = strings.ToLower(strings.TrimSpace(user.Role))

	return c.JSON(models.ProfileResponse{
		Message: "Profile berhasil diakses",
		User:    user,
	})
}

type updateProfileRequest struct {
	Nama *string `json:"nama"`
}

// UpdateProfile - PUT/PATCH /api/profile (Protected, memperbarui nama pengguna yang login)
func UpdateProfile(c *fiber.Ctx) error {
	userID, ok := c.Locals("userID").(int)
	if !ok || userID <= 0 {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi pengguna tidak valid",
		})
	}

	req := new(updateProfileRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.Nama == nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama wajib diisi",
		})
	}

	cleanName := strings.TrimSpace(*req.Nama)
	if cleanName == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama wajib diisi",
		})
	}
	if utf8.RuneCountInString(cleanName) > 150 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama maksimal 150 karakter",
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

	now := time.Now()
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.User{}).
		Where("id = ?", userID).
		Updates(map[string]interface{}{
			"nama":       cleanName,
			"updated_at": now,
		}).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui profil pengguna",
		})
	}

	user.Nama = cleanName
	user.UpdatedAt = now

	return c.JSON(models.ProfileResponse{
		Message: "Profil berhasil diperbarui",
		User:    *user,
	})
}

func isValidEmail(email string) bool {
	regex := regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`)
	return regex.MatchString(email)
}

func isValidPhone(phone string) bool {
	phone = strings.TrimSpace(phone)
	regex := regexp.MustCompile(`^(\+?[0-9]{10,15})$`)
	return regex.MatchString(phone)
}
