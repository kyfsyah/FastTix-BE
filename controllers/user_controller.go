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
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type createUserRequest struct {
	Nama     string  `json:"nama"`
	Email    string  `json:"email"`
	Password string  `json:"password"`
	NoHP     *string `json:"no_hp"`
	RoleID   int     `json:"role_id"`
}

type updateUserRequest struct {
	Nama     *string `json:"nama"`
	Email    *string `json:"email"`
	Password *string `json:"password"`
	NoHP     *string `json:"no_hp"`
	RoleID   *int    `json:"role_id"`
}

type userResponse struct {
	Message string       `json:"message"`
	Data    *models.User `json:"data,omitempty"`
}

type userListResponse struct {
	Message string        `json:"message"`
	Total   int64         `json:"total"`
	Data    []models.User `json:"data"`
}

type roleListResponse struct {
	Message string        `json:"message"`
	Total   int64         `json:"total"`
	Data    []models.Role `json:"data"`
}

// GetAllRoles - GET /api/roles (Admin / Superadmin)
func GetAllRoles(c *fiber.Ctx) error {
	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var roles []models.Role
	if err := config.DB.WithContext(c.UserContext()).Order("id ASC").Find(&roles).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data role",
		})
	}

	return c.JSON(roleListResponse{
		Message: "Data role berhasil diambil",
		Total:   int64(len(roles)),
		Data:    roles,
	})
}

// GetAllUsers - GET /api/users (Admin / Superadmin)
func GetAllUsers(c *fiber.Ctx) error {
	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	roleFilter := strings.ToLower(strings.TrimSpace(c.Query("role")))
	searchFilter := strings.ToLower(strings.TrimSpace(c.Query("search")))

	query := config.DB.WithContext(c.UserContext()).
		Table("users").
		Select("users.id, users.nama, users.email, users.no_hp, users.avatar_url, users.role_id, roles.nama_role as role, users.created_at, users.updated_at").
		Joins("JOIN roles ON roles.id = users.role_id")

	if roleFilter != "" {
		query = query.Where("LOWER(roles.nama_role) = ?", roleFilter)
	}

	if searchFilter != "" {
		likePattern := "%" + searchFilter + "%"
		query = query.Where(
			"LOWER(users.nama) LIKE ? OR LOWER(users.email) LIKE ? OR LOWER(COALESCE(users.no_hp, '')) LIKE ?",
			likePattern, likePattern, likePattern,
		)
	}

	var users []models.User
	if err := query.Order("users.id ASC").Find(&users).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data pengguna",
		})
	}

	for i := range users {
		users[i].Role = strings.ToLower(strings.TrimSpace(users[i].Role))
	}

	return c.JSON(userListResponse{
		Message: "Data pengguna berhasil diambil",
		Total:   int64(len(users)),
		Data:    users,
	})
}

// GetUserByID - GET /api/users/:id (Admin / Superadmin)
func GetUserByID(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID pengguna tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var user models.User
	err = config.DB.WithContext(c.UserContext()).
		Table("users").
		Select("users.id, users.nama, users.email, users.no_hp, users.avatar_url, users.role_id, roles.nama_role as role, users.created_at, users.updated_at").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("users.id = ?", id).
		First(&user).Error

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail pengguna",
		})
	}

	user.Role = strings.ToLower(strings.TrimSpace(user.Role))

	return c.JSON(userResponse{
		Message: "Detail pengguna berhasil diambil",
		Data:    &user,
	})
}

// CreateUser - POST /api/users (Admin / Superadmin)
func CreateUser(c *fiber.Ctx) error {
	req := new(createUserRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanName := strings.TrimSpace(req.Nama)
	if cleanName == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama wajib diisi",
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

	if req.RoleID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "role_id wajib diisi dan harus lebih dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	// Validasi target role
	var targetRole models.Role
	if err := config.DB.WithContext(c.UserContext()).First(&targetRole, req.RoleID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Role yang dipilih tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memverifikasi role pengguna",
		})
	}

	targetRoleLower := strings.ToLower(strings.TrimSpace(targetRole.NamaRole))
	_, callerRole := getAuthUser(c)
	if targetRoleLower == "superadmin" && callerRole != "superadmin" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya superadmin yang dapat membuat akun superadmin",
		})
	}

	// Cek duplikasi email
	var existingCount int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.User{}).
		Where("LOWER(email) = ?", cleanEmail).
		Count(&existingCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi email",
		})
	}
	if existingCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Email sudah digunakan",
		})
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memproses keamanan password",
		})
	}

	newUser := models.User{
		Nama:     cleanName,
		Email:    cleanEmail,
		Password: string(hashedPassword),
		NoHP:     noHP,
		RoleID:   targetRole.ID,
	}

	if err := config.DB.WithContext(c.UserContext()).Create(&newUser).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Email sudah digunakan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan pengguna",
		})
	}

	newUser.Role = targetRoleLower

	return c.Status(fiber.StatusCreated).JSON(userResponse{
		Message: "Pengguna berhasil ditambahkan",
		Data:    &newUser,
	})
}

// UpdateUser - PUT/PATCH /api/users/:id (Admin / Superadmin)
func UpdateUser(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID pengguna tidak valid",
		})
	}

	req := new(updateUserRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.Nama == nil && req.Email == nil && req.Password == nil && req.NoHP == nil && req.RoleID == nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Minimal satu field harus dikirim untuk diperbarui",
		})
	}

	if req.Nama != nil && strings.TrimSpace(*req.Nama) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Nama wajib diisi",
		})
	}

	if req.Email != nil {
		cleanEmail := strings.ToLower(strings.TrimSpace(*req.Email))
		if cleanEmail == "" || !isValidEmail(cleanEmail) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Format email tidak valid",
			})
		}
	}

	if req.Password != nil {
		if strings.TrimSpace(*req.Password) == "" {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Password tidak boleh kosong",
			})
		}
		if utf8.RuneCountInString(*req.Password) < 8 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Password minimal 8 karakter",
			})
		}
		if len(*req.Password) > 72 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Password maksimal 72 byte",
			})
		}
	}

	if req.NoHP != nil && strings.TrimSpace(*req.NoHP) != "" {
		if !isValidPhone(strings.TrimSpace(*req.NoHP)) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Format nomor HP tidak valid (minimal 10-15 digit angka)",
			})
		}
	}

	if req.RoleID != nil && *req.RoleID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "role_id tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var existingUser models.User
	err = config.DB.WithContext(c.UserContext()).
		Table("users").
		Select("users.id, users.nama, users.email, users.no_hp, users.avatar_url, users.role_id, roles.nama_role as role, users.created_at, users.updated_at").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("users.id = ?", id).
		First(&existingUser).Error

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data pengguna",
		})
	}

	existingUser.Role = strings.ToLower(strings.TrimSpace(existingUser.Role))
	callerID, callerRole := getAuthUser(c)

	if existingUser.Role == "superadmin" && callerRole != "superadmin" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya superadmin yang dapat memperbarui akun superadmin",
		})
	}

	updates := make(map[string]interface{})
	shouldRevokeTokens := false

	if req.Nama != nil {
		cleanName := strings.TrimSpace(*req.Nama)
		updates["nama"] = cleanName
		existingUser.Nama = cleanName
	}

	if req.Email != nil {
		cleanEmail := strings.ToLower(strings.TrimSpace(*req.Email))
		var count int64
		if err := config.DB.WithContext(c.UserContext()).Model(&models.User{}).
			Where("LOWER(email) = ? AND id <> ?", cleanEmail, id).
			Count(&count).Error; err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memeriksa duplikasi email",
			})
		}
		if count > 0 {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Email sudah digunakan",
			})
		}
		updates["email"] = cleanEmail
		existingUser.Email = cleanEmail
	}

	if req.NoHP != nil {
		trimmedPhone := strings.TrimSpace(*req.NoHP)
		if trimmedPhone == "" {
			updates["no_hp"] = nil
			existingUser.NoHP = nil
		} else {
			updates["no_hp"] = trimmedPhone
			existingUser.NoHP = &trimmedPhone
		}
	}

	if req.RoleID != nil && *req.RoleID != existingUser.RoleID {
		if callerID > 0 && callerID == id {
			return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
				Message: "Forbidden: Anda tidak dapat mengubah role akun Anda sendiri",
			})
		}

		var targetRole models.Role
		if err := config.DB.WithContext(c.UserContext()).First(&targetRole, *req.RoleID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
					Message: "Role yang dipilih tidak ditemukan",
				})
			}
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memverifikasi role pengguna",
			})
		}

		targetRoleLower := strings.ToLower(strings.TrimSpace(targetRole.NamaRole))
		if targetRoleLower == "superadmin" && callerRole != "superadmin" {
			return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
				Message: "Forbidden: Hanya superadmin yang dapat menetapkan role superadmin",
			})
		}

		updates["role_id"] = targetRole.ID
		existingUser.RoleID = targetRole.ID
		existingUser.Role = targetRoleLower
		shouldRevokeTokens = true
	}

	if req.Password != nil {
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(*req.Password), bcrypt.DefaultCost)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memproses keamanan password",
			})
		}
		updates["password"] = string(hashedPassword)
		shouldRevokeTokens = true
	}

	now := time.Now()
	updates["updated_at"] = now
	existingUser.UpdatedAt = now

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.User{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		if shouldRevokeTokens {
			if err := tx.Model(&models.RefreshToken{}).
				Where("user_id = ? AND revoked_at IS NULL", id).
				Update("revoked_at", now).Error; err != nil {
				return err
			}
		}
		return nil
	})

	if err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Email sudah digunakan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui data pengguna",
		})
	}

	return c.JSON(userResponse{
		Message: "Pengguna berhasil diperbarui",
		Data:    &existingUser,
	})
}

// DeleteUser - DELETE /api/users/:id (Admin / Superadmin)
func DeleteUser(c *fiber.Ctx) error {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID pengguna tidak valid",
		})
	}

	callerID, callerRole := getAuthUser(c)
	if callerID > 0 && callerID == id {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Anda tidak dapat menghapus akun Anda sendiri",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var existingUser models.User
	err = config.DB.WithContext(c.UserContext()).
		Table("users").
		Select("users.id, users.role_id, roles.nama_role as role").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("users.id = ?", id).
		First(&existingUser).Error

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Pengguna tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data pengguna",
		})
	}

	existingUser.Role = strings.ToLower(strings.TrimSpace(existingUser.Role))
	if existingUser.Role == "superadmin" && callerRole != "superadmin" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya superadmin yang dapat menghapus akun superadmin",
		})
	}

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", id).Delete(&models.RefreshToken{}).Error; err != nil {
			return err
		}
		return tx.Delete(&models.User{}, id).Error
	})

	if err != nil {
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Pengguna tidak dapat dihapus karena masih memiliki data terkait",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghapus pengguna",
		})
	}

	return c.JSON(models.SuccessResponse{
		Message: "Pengguna berhasil dihapus",
	})
}
