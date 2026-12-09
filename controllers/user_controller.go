package controllers

import (
	"errors"
	"math"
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

const (
	defaultUserPage  = 1
	defaultUserLimit = 20
	maxUserLimit     = 100
)

type createUserRequest struct {
	Nama     string  `json:"nama"`
	Email    string  `json:"email"`
	Password string  `json:"password"`
	NoHP     *string `json:"no_hp"`
	RoleID   *int    `json:"role_id"`
}

type updateUserRequest struct {
	Nama     string  `json:"nama"`
	Email    string  `json:"email"`
	Password *string `json:"password"`
	NoHP     *string `json:"no_hp"`
	RoleID   *int    `json:"role_id"`
}

type userResponse struct {
	Message string       `json:"message"`
	Data    *models.User `json:"data,omitempty"`
}

type userListResponse struct {
	Message    string         `json:"message"`
	Data       []models.User  `json:"data"`
	Pagination paginationMeta `json:"pagination"`
}

type roleListResponse struct {
	Message string        `json:"message"`
	Total   int64         `json:"total"`
	Data    []models.Role `json:"data"`
}

func parseUserIDParam(c *fiber.Ctx) (int, error) {
	id, err := strconv.Atoi(c.Params("id"))
	if err != nil || id <= 0 {
		return 0, errors.New("ID pengguna tidak valid")
	}
	return id, nil
}

func parseUserPagination(c *fiber.Ctx) (int, int, int, error) {
	page := defaultUserPage
	if rawPage := strings.TrimSpace(c.Query("page")); rawPage != "" {
		parsedPage, err := strconv.Atoi(rawPage)
		if err != nil || parsedPage <= 0 {
			return 0, 0, 0, errors.New("Parameter page harus berupa bilangan bulat positif")
		}
		page = parsedPage
	}

	limit := defaultUserLimit
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsedLimit, err := strconv.Atoi(rawLimit)
		if err != nil || parsedLimit <= 0 {
			return 0, 0, 0, errors.New("Parameter limit harus berupa bilangan bulat positif")
		}
		if parsedLimit > maxUserLimit {
			parsedLimit = maxUserLimit
		}
		limit = parsedLimit
	}

	if page-1 > math.MaxInt/limit {
		return 0, 0, 0, errors.New("Parameter page terlalu besar")
	}

	offset := (page - 1) * limit
	return page, limit, offset, nil
}

func isSuperAdminRole(role string) bool {
	return strings.ToLower(strings.TrimSpace(role)) == "superadmin"
}

func validateUserPassword(password string) error {
	if strings.TrimSpace(password) == "" {
		return errors.New("Password wajib diisi")
	}
	if utf8.RuneCountInString(password) < 8 {
		return errors.New("Password minimal 8 karakter")
	}
	if len(password) > 72 {
		return errors.New("Password maksimal 72 byte")
	}
	return nil
}

func fetchUserWithRoleByID(c *fiber.Ctx, id int) (*models.User, error) {
	var user models.User
	err := config.DB.WithContext(c.UserContext()).
		Table("users").
		Select("users.id, users.nama, users.email, users.no_hp, users.role_id, roles.nama_role as role, users.created_at, users.updated_at").
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("users.id = ?", id).
		First(&user).Error
	if err != nil {
		return nil, err
	}
	user.Role = strings.ToLower(strings.TrimSpace(user.Role))
	user.Password = ""
	return &user, nil
}

// GetUsers - GET /api/users (Protected + AdminOnly)
func GetUsers(c *fiber.Ctx) error {
	page, limit, offset, err := parseUserPagination(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	var filterRoleID *int
	if rawRoleID := strings.TrimSpace(c.Query("role_id")); rawRoleID != "" {
		parsedRoleID, err := strconv.Atoi(rawRoleID)
		if err != nil || parsedRoleID <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Parameter role_id harus berupa bilangan bulat positif",
			})
		}
		filterRoleID = &parsedRoleID
	}

	search := strings.ToLower(strings.TrimSpace(c.Query("search")))

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	baseQuery := config.DB.WithContext(c.UserContext()).
		Table("users").
		Joins("JOIN roles ON roles.id = users.role_id")

	if filterRoleID != nil {
		baseQuery = baseQuery.Where("users.role_id = ?", *filterRoleID)
	}
	if search != "" {
		pattern := "%" + search + "%"
		baseQuery = baseQuery.Where("(LOWER(users.nama) LIKE ? OR LOWER(users.email) LIKE ?)", pattern, pattern)
	}

	var total int64
	if err := baseQuery.Count(&total).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghitung total data pengguna",
		})
	}

	var totalPages int64
	if total > 0 {
		totalPages = (total + int64(limit) - 1) / int64(limit)
	}

	if total == 0 {
		return c.JSON(userListResponse{
			Message: "Data pengguna berhasil diambil",
			Data:    []models.User{},
			Pagination: paginationMeta{
				Page:       page,
				Limit:      limit,
				Total:      0,
				TotalPages: 0,
			},
		})
	}

	var users []models.User
	if err := baseQuery.
		Select("users.id, users.nama, users.email, users.no_hp, users.role_id, roles.nama_role as role, users.created_at, users.updated_at").
		Order("users.id ASC").
		Limit(limit).
		Offset(offset).
		Find(&users).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data pengguna",
		})
	}

	if users == nil {
		users = []models.User{}
	}
	for i := range users {
		users[i].Role = strings.ToLower(strings.TrimSpace(users[i].Role))
		users[i].Password = ""
	}

	return c.JSON(userListResponse{
		Message: "Data pengguna berhasil diambil",
		Data:    users,
		Pagination: paginationMeta{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

// GetUserByID - GET /api/users/:id (Protected + AdminOnly)
func GetUserByID(c *fiber.Ctx) error {
	id, err := parseUserIDParam(c)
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

	user, err := fetchUserWithRoleByID(c, id)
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

	return c.JSON(userResponse{
		Message: "Detail pengguna berhasil diambil",
		Data:    user,
	})
}

// CreateUser - POST /api/users (Protected + AdminOnly)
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

	if err := validateUserPassword(req.Password); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	if req.RoleID == nil || *req.RoleID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "role_id wajib diisi dan harus lebih dari 0",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var targetRole models.Role
	if err := config.DB.WithContext(c.UserContext()).First(&targetRole, *req.RoleID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Role tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memverifikasi role pengguna",
		})
	}

	_, actorRole := getAuthUser(c)
	if isSuperAdminRole(targetRole.NamaRole) && !isSuperAdminRole(actorRole) {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya superadmin yang boleh membuat akun superadmin",
		})
	}

	var dupCount int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.User{}).
		Where("LOWER(email) = ?", cleanEmail).
		Count(&dupCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi email",
		})
	}
	if dupCount > 0 {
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
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Role tidak valid",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan pengguna",
		})
	}

	newUser.Password = ""
	newUser.Role = strings.ToLower(strings.TrimSpace(targetRole.NamaRole))

	return c.Status(fiber.StatusCreated).JSON(userResponse{
		Message: "Pengguna berhasil ditambahkan",
		Data:    &newUser,
	})
}

// UpdateUser - PUT /api/users/:id (Protected + AdminOnly)
func UpdateUser(c *fiber.Ctx) error {
	id, err := parseUserIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	req := new(updateUserRequest)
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

	if req.RoleID == nil || *req.RoleID <= 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "role_id wajib diisi dan harus lebih dari 0",
		})
	}

	passwordChanged := false
	var hashedPassword string
	if req.Password != nil && *req.Password != "" {
		if err := validateUserPassword(*req.Password); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: err.Error(),
			})
		}
		hashedBytes, err := bcrypt.GenerateFromPassword([]byte(*req.Password), bcrypt.DefaultCost)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memproses keamanan password",
			})
		}
		hashedPassword = string(hashedBytes)
		passwordChanged = true
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	existingUser, err := fetchUserWithRoleByID(c, id)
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

	actorID, actorRole := getAuthUser(c)
	if isSuperAdminRole(existingUser.Role) && !isSuperAdminRole(actorRole) {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya superadmin yang boleh mengelola akun superadmin",
		})
	}

	var targetRole models.Role
	if err := config.DB.WithContext(c.UserContext()).First(&targetRole, *req.RoleID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Role tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memverifikasi role pengguna",
		})
	}

	if isSuperAdminRole(targetRole.NamaRole) && !isSuperAdminRole(actorRole) {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya superadmin yang boleh menetapkan role superadmin",
		})
	}

	roleChanged := targetRole.ID != existingUser.RoleID
	if actorID > 0 && actorID == existingUser.ID && roleChanged {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Anda tidak diperbolehkan mengubah role akun Anda sendiri",
		})
	}

	var dupCount int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.User{}).
		Where("LOWER(email) = ? AND id <> ?", cleanEmail, id).
		Count(&dupCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi email",
		})
	}
	if dupCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Email sudah digunakan",
		})
	}

	now := time.Now()
	updates := map[string]interface{}{
		"nama":       cleanName,
		"email":      cleanEmail,
		"no_hp":      noHP,
		"role_id":    targetRole.ID,
		"updated_at": now,
	}
	if passwordChanged {
		updates["password"] = hashedPassword
	}

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.User{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		if passwordChanged || roleChanged {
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
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Role tidak valid",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui pengguna",
		})
	}

	updatedUser, err := fetchUserWithRoleByID(c, id)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Pengguna diperbarui tetapi gagal memuat detail terbaru",
		})
	}

	return c.JSON(userResponse{
		Message: "Pengguna berhasil diperbarui",
		Data:    updatedUser,
	})
}

// DeleteUser - DELETE /api/users/:id (Protected + AdminOnly)
func DeleteUser(c *fiber.Ctx) error {
	id, err := parseUserIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	actorID, actorRole := getAuthUser(c)
	if actorID > 0 && actorID == id {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Anda tidak dapat menghapus akun Anda sendiri",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	existingUser, err := fetchUserWithRoleByID(c, id)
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

	if isSuperAdminRole(existingUser.Role) && !isSuperAdminRole(actorRole) {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya superadmin yang boleh menghapus akun superadmin",
		})
	}

	var memberCount int64
	if err := config.DB.WithContext(c.UserContext()).Model(&models.OrganizerMember{}).
		Where("user_id = ?", id).
		Count(&memberCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa relasi keanggotaan organizer",
		})
	}
	if memberCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Pengguna tidak dapat dihapus karena masih terdaftar sebagai anggota organizer",
		})
	}

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", id).Delete(&models.RefreshToken{}).Error; err != nil {
			return err
		}
		if err := tx.Where("id = ?", id).Delete(&models.User{}).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Pengguna tidak dapat dihapus karena masih memiliki relasi data penting",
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

// GetRoles - GET /api/roles (Protected + AdminOnly)
func GetRoles(c *fiber.Ctx) error {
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

	if roles == nil {
		roles = []models.Role{}
	}

	return c.JSON(roleListResponse{
		Message: "Data role berhasil diambil",
		Total:   int64(len(roles)),
		Data:    roles,
	})
}
