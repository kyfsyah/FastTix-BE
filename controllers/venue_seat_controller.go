package controllers

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type createVenueSeatRequest struct {
	NomorKursi string  `json:"nomor_kursi"`
	Baris      *string `json:"baris"`
}

type patchVenueSeatRequest struct {
	NomorKursi *string `json:"nomor_kursi"`
	Baris      *string `json:"baris"`
}

type venueSeatResponse struct {
	Message string            `json:"message"`
	Data    *models.VenueSeat `json:"data,omitempty"`
}

const (
	defaultVenueSeatPage  = 1
	defaultVenueSeatLimit = 50
	maxVenueSeatLimit     = 100
)

type paginationMeta struct {
	Page       int   `json:"page"`
	Limit      int   `json:"limit"`
	Total      int64 `json:"total"`
	TotalPages int64 `json:"total_pages"`
}

type venueSeatListResponse struct {
	Message    string             `json:"message"`
	Data       []models.VenueSeat `json:"data"`
	Pagination paginationMeta     `json:"pagination"`
}

func parseVenueSeatAreaID(c *fiber.Ctx) (int64, error) {
	raw := c.Params("areaId")
	if raw == "" {
		raw = c.Params("area_id")
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("ID area venue tidak valid")
	}
	return id, nil
}

func parseVenueSeatPagination(c *fiber.Ctx) (int, int, int, error) {
	page := defaultVenueSeatPage
	if rawPage := strings.TrimSpace(c.Query("page")); rawPage != "" {
		parsedPage, err := strconv.Atoi(rawPage)
		if err != nil || parsedPage <= 0 {
			return 0, 0, 0, errors.New("Parameter page harus berupa bilangan bulat positif")
		}
		page = parsedPage
	}

	limit := defaultVenueSeatLimit
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsedLimit, err := strconv.Atoi(rawLimit)
		if err != nil || parsedLimit <= 0 {
			return 0, 0, 0, errors.New("Parameter limit harus berupa bilangan bulat positif")
		}
		if parsedLimit > maxVenueSeatLimit {
			parsedLimit = maxVenueSeatLimit
		}
		limit = parsedLimit
	}

	if page-1 > math.MaxInt/limit {
		return 0, 0, 0, errors.New("Parameter page terlalu besar")
	}

	offset := (page - 1) * limit
	return page, limit, offset, nil
}

// GetVenueSeats - GET /api/venue-areas/:areaId/seats (Public)
func GetVenueSeats(c *fiber.Ctx) error {
	areaID, err := parseVenueSeatAreaID(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	page, limit, offset, err := parseVenueSeatPagination(c)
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

	db := config.DB.WithContext(c.UserContext())

	var area models.VenueArea
	if err := db.First(&area, areaID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data area venue",
		})
	}

	var total int64
	if err := db.Model(&models.VenueSeat{}).
		Where("venue_area_id = ?", areaID).
		Count(&total).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghitung total data kursi venue",
		})
	}

	var totalPages int64
	if total > 0 {
		totalPages = (total + int64(limit) - 1) / int64(limit)
	}

	if total == 0 {
		return c.JSON(venueSeatListResponse{
			Message: "Data kursi venue berhasil diambil",
			Data:    []models.VenueSeat{},
			Pagination: paginationMeta{
				Page:       page,
				Limit:      limit,
				Total:      0,
				TotalPages: 0,
			},
		})
	}

	var seats []models.VenueSeat
	if err := db.Where("venue_area_id = ?", areaID).
		Order("id ASC").
		Limit(limit).
		Offset(offset).
		Find(&seats).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data kursi venue",
		})
	}

	if seats == nil {
		seats = []models.VenueSeat{}
	}

	return c.JSON(venueSeatListResponse{
		Message: "Data kursi venue berhasil diambil",
		Data:    seats,
		Pagination: paginationMeta{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

// GetVenueSeatByID - GET /api/venue-seats/:id (Public)
func GetVenueSeatByID(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID kursi venue tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var seat models.VenueSeat
	if err := config.DB.WithContext(c.UserContext()).First(&seat, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Kursi venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail kursi venue",
		})
	}

	return c.JSON(venueSeatResponse{
		Message: "Detail kursi venue berhasil diambil",
		Data:    &seat,
	})
}

// CreateVenueSeat - POST /api/venue-areas/:areaId/seats (Protected + AdminOnly)
func CreateVenueSeat(c *fiber.Ctx) error {
	areaID, err := parseVenueSeatAreaID(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	req := new(createVenueSeatRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanNomor := strings.TrimSpace(req.NomorKursi)
	if cleanNomor == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nomor_kursi wajib diisi",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var area models.VenueArea
	if err := config.DB.WithContext(c.UserContext()).First(&area, areaID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data area venue",
		})
	}

	var dupCount int64
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.VenueSeat{}).
		Where("venue_area_id = ? AND LOWER(nomor_kursi) = ?", areaID, strings.ToLower(cleanNomor)).
		Count(&dupCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi nomor kursi",
		})
	}
	if dupCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Nomor kursi sudah digunakan pada area ini",
		})
	}

	seat := models.VenueSeat{
		VenueAreaID: areaID,
		NomorKursi:  cleanNomor,
		Baris:       trimOptionalString(req.Baris),
	}

	if err := config.DB.WithContext(c.UserContext()).Create(&seat).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nomor kursi sudah digunakan pada area ini",
			})
		}
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan kursi venue",
		})
	}

	return c.Status(fiber.StatusCreated).JSON(venueSeatResponse{
		Message: "Kursi venue berhasil ditambahkan",
		Data:    &seat,
	})
}

const maxBulkSeatCreate = 500

type bulkCreateVenueSeatsRequest struct {
	Rows        []string `json:"rows"`
	StartNumber int      `json:"start_number"`
	EndNumber   int      `json:"end_number"`
	Prefix      string   `json:"prefix"`
	Separator   string   `json:"separator"`
}

type bulkCreateVenueSeatsData struct {
	CreatedCount int                `json:"created_count"`
	SkippedCount int                `json:"skipped_count"`
	Seats        []models.VenueSeat `json:"seats"`
}

type bulkCreateVenueSeatsResponse struct {
	Message string                   `json:"message"`
	Data    bulkCreateVenueSeatsData `json:"data"`
}

var (
	errBulkSeatAreaNotFound = errors.New("area venue tidak ditemukan")
	errBulkSeatNotSeating   = errors.New("area bukan bertipe seating")
)

type errBulkSeatCapacityExceeded struct {
	kapasitas int
	existing  int
}

func (e *errBulkSeatCapacityExceeded) Error() string {
	remaining := e.kapasitas - e.existing
	if remaining < 0 {
		remaining = 0
	}
	return fmt.Sprintf("Jumlah kursi melebihi kapasitas area (%d). Sisa slot kursi tersedia: %d", e.kapasitas, remaining)
}

func generateBulkSeatCandidates(areaID int64, cleanedRows []string, startNumber, endNumber int, prefix, separator string) []models.VenueSeat {
	perRow := endNumber - startNumber + 1
	if len(cleanedRows) == 0 {
		candidates := make([]models.VenueSeat, 0, perRow)
		for num := startNumber; num <= endNumber; num++ {
			candidates = append(candidates, models.VenueSeat{
				VenueAreaID: areaID,
				NomorKursi:  prefix + strconv.Itoa(num),
			})
		}
		return candidates
	}

	candidates := make([]models.VenueSeat, 0, len(cleanedRows)*perRow)
	for _, row := range cleanedRows {
		rowCopy := row
		for num := startNumber; num <= endNumber; num++ {
			candidates = append(candidates, models.VenueSeat{
				VenueAreaID: areaID,
				NomorKursi:  prefix + row + separator + strconv.Itoa(num),
				Baris:       &rowCopy,
			})
		}
	}
	return candidates
}

// BulkCreateVenueSeats - POST /api/venue-areas/:areaId/seats/bulk (Protected + AdminOnly)
func BulkCreateVenueSeats(c *fiber.Ctx) error {
	areaID, err := parseVenueSeatAreaID(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: err.Error(),
		})
	}

	req := new(bulkCreateVenueSeatsRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.StartNumber < 1 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "start_number wajib bilangan bulat minimal 1",
		})
	}
	if req.EndNumber < req.StartNumber {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "end_number tidak boleh lebih kecil dari start_number",
		})
	}

	cleanedRows := make([]string, 0, len(req.Rows))
	seenRows := make(map[string]bool, len(req.Rows))
	for _, rawRow := range req.Rows {
		row := strings.TrimSpace(rawRow)
		if row == "" {
			continue
		}
		lowerRow := strings.ToLower(row)
		if seenRows[lowerRow] {
			continue
		}
		seenRows[lowerRow] = true
		cleanedRows = append(cleanedRows, row)
	}

	perRowCount := req.EndNumber - req.StartNumber + 1
	rowMultiplier := len(cleanedRows)
	if rowMultiplier == 0 {
		rowMultiplier = 1
	}
	if perRowCount > maxBulkSeatCreate || rowMultiplier > maxBulkSeatCreate || perRowCount*rowMultiplier > maxBulkSeatCreate {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: fmt.Sprintf("Maksimal %d kursi dapat ditambahkan dalam satu kali permintaan", maxBulkSeatCreate),
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	candidates := generateBulkSeatCandidates(
		areaID,
		cleanedRows,
		req.StartNumber,
		req.EndNumber,
		strings.TrimSpace(req.Prefix),
		req.Separator,
	)

	toInsert := make([]models.VenueSeat, 0, len(candidates))
	skippedCount := 0

	err = config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		var area models.VenueArea
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&area, areaID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errBulkSeatAreaNotFound
			}
			return err
		}

		if !strings.EqualFold(strings.TrimSpace(area.Tipe), "seating") {
			return errBulkSeatNotSeating
		}

		var existingSeats []models.VenueSeat
		if err := tx.Select("id, nomor_kursi").Where("venue_area_id = ?", areaID).Find(&existingSeats).Error; err != nil {
			return err
		}

		existingNumbers := make(map[string]bool, len(existingSeats)+len(candidates))
		for _, seat := range existingSeats {
			existingNumbers[strings.ToLower(strings.TrimSpace(seat.NomorKursi))] = true
		}

		for _, candidate := range candidates {
			key := strings.ToLower(strings.TrimSpace(candidate.NomorKursi))
			if existingNumbers[key] {
				skippedCount++
				continue
			}
			existingNumbers[key] = true
			toInsert = append(toInsert, candidate)
		}

		if area.Kapasitas > 0 && len(existingSeats)+len(toInsert) > area.Kapasitas {
			return &errBulkSeatCapacityExceeded{
				kapasitas: area.Kapasitas,
				existing:  len(existingSeats),
			}
		}

		if len(toInsert) > 0 {
			if err := tx.CreateInBatches(&toInsert, 100).Error; err != nil {
				return err
			}
		}

		return nil
	})

	if err != nil {
		if errors.Is(err, errBulkSeatAreaNotFound) || isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Area venue tidak ditemukan",
			})
		}
		if errors.Is(err, errBulkSeatNotSeating) {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Kursi hanya dapat ditambahkan pada area bertipe seating",
			})
		}
		var capErr *errBulkSeatCapacityExceeded
		if errors.As(err, &capErr) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: capErr.Error(),
			})
		}
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Sebagian nomor kursi sudah terdaftar pada area ini",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menambahkan kursi venue secara massal",
		})
	}

	if len(toInsert) == 0 {
		return c.Status(fiber.StatusOK).JSON(bulkCreateVenueSeatsResponse{
			Message: "Seluruh nomor kursi pada rentang tersebut sudah terdaftar",
			Data: bulkCreateVenueSeatsData{
				CreatedCount: 0,
				SkippedCount: skippedCount,
				Seats:        []models.VenueSeat{},
			},
		})
	}

	return c.Status(fiber.StatusCreated).JSON(bulkCreateVenueSeatsResponse{
		Message: fmt.Sprintf("%d kursi berhasil ditambahkan", len(toInsert)),
		Data: bulkCreateVenueSeatsData{
			CreatedCount: len(toInsert),
			SkippedCount: skippedCount,
			Seats:        toInsert,
		},
	})
}

// UpdateVenueSeat - PUT /api/venue-seats/:id (Protected + AdminOnly)
func UpdateVenueSeat(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID kursi venue tidak valid",
		})
	}

	req := new(createVenueSeatRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	cleanNomor := strings.TrimSpace(req.NomorKursi)
	if cleanNomor == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nomor_kursi wajib diisi",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var seat models.VenueSeat
	if err := config.DB.WithContext(c.UserContext()).First(&seat, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Kursi venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data kursi venue",
		})
	}

	var dupCount int64
	if err := config.DB.WithContext(c.UserContext()).
		Model(&models.VenueSeat{}).
		Where("venue_area_id = ? AND LOWER(nomor_kursi) = ? AND id <> ?", seat.VenueAreaID, strings.ToLower(cleanNomor), id).
		Count(&dupCount).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memeriksa duplikasi nomor kursi",
		})
	}
	if dupCount > 0 {
		return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
			Message: "Nomor kursi sudah digunakan pada area ini",
		})
	}

	updates := map[string]interface{}{
		"nomor_kursi": cleanNomor,
		"baris":       trimOptionalString(req.Baris),
	}

	if err := config.DB.WithContext(c.UserContext()).Model(&models.VenueSeat{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nomor kursi sudah digunakan pada area ini",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui kursi venue",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).First(&seat, id).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Kursi venue diperbarui tetapi gagal memuat detail terbaru",
		})
	}

	return c.JSON(venueSeatResponse{
		Message: "Kursi venue berhasil diperbarui",
		Data:    &seat,
	})
}

// PatchVenueSeat - PATCH /api/venue-seats/:id (Protected + AdminOnly)
func PatchVenueSeat(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID kursi venue tidak valid",
		})
	}

	req := new(patchVenueSeatRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	if req.NomorKursi == nil && req.Baris == nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Minimal satu field harus dikirim untuk diperbarui",
		})
	}

	updates := make(map[string]interface{})
	var cleanNomor string
	checkDupNomor := false

	if req.NomorKursi != nil {
		cleanNomor = strings.TrimSpace(*req.NomorKursi)
		if cleanNomor == "" {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "nomor_kursi tidak boleh kosong",
			})
		}
		updates["nomor_kursi"] = cleanNomor
		checkDupNomor = true
	}

	if req.Baris != nil {
		updates["baris"] = trimOptionalString(req.Baris)
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var seat models.VenueSeat
	if err := config.DB.WithContext(c.UserContext()).First(&seat, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Kursi venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data kursi venue",
		})
	}

	if checkDupNomor {
		var dupCount int64
		if err := config.DB.WithContext(c.UserContext()).
			Model(&models.VenueSeat{}).
			Where("venue_area_id = ? AND LOWER(nomor_kursi) = ? AND id <> ?", seat.VenueAreaID, strings.ToLower(cleanNomor), id).
			Count(&dupCount).Error; err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal memeriksa duplikasi nomor kursi",
			})
		}
		if dupCount > 0 {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nomor kursi sudah digunakan pada area ini",
			})
		}
	}

	if err := config.DB.WithContext(c.UserContext()).Model(&models.VenueSeat{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		if isUniqueConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Nomor kursi sudah digunakan pada area ini",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal memperbarui kursi venue",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).First(&seat, id).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Kursi venue diperbarui tetapi gagal memuat detail terbaru",
		})
	}

	return c.JSON(venueSeatResponse{
		Message: "Kursi venue berhasil diperbarui",
		Data:    &seat,
	})
}

// DeleteVenueSeat - DELETE /api/venue-seats/:id (Protected + AdminOnly)
func DeleteVenueSeat(c *fiber.Ctx) error {
	id, err := parseVenueIDParam(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "ID kursi venue tidak valid",
		})
	}

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var seat models.VenueSeat
	if err := config.DB.WithContext(c.UserContext()).First(&seat, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Kursi venue tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mencari data kursi venue",
		})
	}

	if err := config.DB.WithContext(c.UserContext()).Delete(&seat).Error; err != nil {
		if isForeignKeyConstraintError(err) {
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Kursi venue tidak dapat dihapus karena masih memiliki relasi data lain",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghapus kursi venue",
		})
	}

	return c.JSON(models.SuccessResponse{
		Message: "Kursi venue berhasil dihapus",
	})
}
