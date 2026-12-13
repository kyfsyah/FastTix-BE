package controllers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fasttix-backend/config"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	orderPendingExpiryDuration = 15 * time.Minute
	orderItemTicketNameMaxRune = 100
	defaultOrderPage           = 1
	defaultOrderLimit          = 20
	maxOrderLimit              = 100
)

type createOrderItemRequest struct {
	EventTicketID int64 `json:"event_ticket_id"`
	Quantity      int   `json:"quantity"`
}

type createOrderRequest struct {
	NamaPemesan  string                   `json:"nama_pemesan"`
	EmailPemesan string                   `json:"email_pemesan"`
	NoHP         string                   `json:"no_hp"`
	Items        []createOrderItemRequest `json:"items"`
}

type orderResponse struct {
	Message string        `json:"message"`
	Data    *models.Order `json:"data,omitempty"`
}

type orderListResponse struct {
	Message    string         `json:"message"`
	Data       []models.Order `json:"data"`
	Pagination paginationMeta `json:"pagination"`
}

var (
	errOrderTicketNotFound    = errors.New("tiket event tidak ditemukan")
	errOrderEventNotFound     = errors.New("konser tidak ditemukan")
	errOrderDifferentEvents   = errors.New("semua tiket dalam satu pesanan harus berasal dari event yang sama")
	errOrderEventNotActive    = errors.New("konser belum atau sudah tidak menerima pemesanan")
	errOrderSalesClosed       = errors.New("penjualan tiket konser belum dibuka")
	errOrderInsufficientQuota = errors.New("kuota tiket tidak mencukupi")
	errOrderAmountOverflow    = errors.New("perhitungan total harga melebihi batas maksimum")
)

func safeMulInt64(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, errOrderAmountOverflow
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	if a > math.MaxInt64/b {
		return 0, errOrderAmountOverflow
	}
	return a * b, nil
}

func safeAddInt64(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, errOrderAmountOverflow
	}
	if a > math.MaxInt64-b {
		return 0, errOrderAmountOverflow
	}
	return a + b, nil
}

// calculateOrderAdminFee menghitung admin fee 5% dari subtotal dalam bilangan bulat Rupiah
// dengan pembulatan setengah ke atas (half-up) tanpa menggunakan float64.
func calculateOrderAdminFee(subtotal int64) int64 {
	if subtotal <= 0 {
		return 0
	}
	fee := subtotal / 20
	if subtotal%20 >= 10 {
		fee++
	}
	return fee
}

func generateOrderCode(now time.Time) (string, error) {
	randBytes := make([]byte, 4)
	if _, err := rand.Read(randBytes); err != nil {
		return "", err
	}
	return fmt.Sprintf("FTX-%s-%s", now.UTC().Format("20060102"), strings.ToUpper(hex.EncodeToString(randBytes))), nil
}

func truncateUTF8Runes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func buildOrderItemTicketName(categoryName, areaName string) string {
	cat := strings.TrimSpace(categoryName)
	area := strings.TrimSpace(areaName)
	combined := cat
	if area != "" && cat != "" {
		combined = cat + " - " + area
	} else if combined == "" {
		combined = area
	}
	if combined == "" {
		combined = "Tiket Event"
	}
	return truncateUTF8Runes(combined, orderItemTicketNameMaxRune)
}

// CreateOrder - POST /api/orders (Protected, customer only)
func CreateOrder(c *fiber.Ctx) error {
	userID, userRole := getAuthUser(c)
	if userID <= 0 || userRole == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(models.ErrorResponse{
			Message: "Unauthorized: Sesi autentikasi tidak ditemukan",
		})
	}
	if userRole != "customer" {
		return c.Status(fiber.StatusForbidden).JSON(models.ErrorResponse{
			Message: "Forbidden: Hanya pengguna dengan role customer yang dapat membuat pesanan",
		})
	}

	req := new(createOrderRequest)
	if err := c.BodyParser(req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format request tidak valid",
		})
	}

	var currentUser *models.User
	if cu, ok := c.Locals("currentUser").(*models.User); ok && cu != nil {
		currentUser = cu
	}

	namaPemesan := strings.TrimSpace(req.NamaPemesan)
	if namaPemesan == "" && currentUser != nil {
		namaPemesan = strings.TrimSpace(currentUser.Nama)
	}
	if namaPemesan == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nama_pemesan wajib diisi",
		})
	}
	if utf8.RuneCountInString(namaPemesan) > 150 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "nama_pemesan maksimal 150 karakter",
		})
	}

	emailPemesan := strings.ToLower(strings.TrimSpace(req.EmailPemesan))
	if emailPemesan == "" && currentUser != nil {
		emailPemesan = strings.ToLower(strings.TrimSpace(currentUser.Email))
	}
	if emailPemesan == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "email_pemesan wajib diisi",
		})
	}
	if !isValidEmail(emailPemesan) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format email_pemesan tidak valid",
		})
	}
	if utf8.RuneCountInString(emailPemesan) > 150 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "email_pemesan maksimal 150 karakter",
		})
	}

	noHP := strings.TrimSpace(req.NoHP)
	if noHP == "" && currentUser != nil && currentUser.NoHP != nil {
		noHP = strings.TrimSpace(*currentUser.NoHP)
	}
	if noHP == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "no_hp wajib diisi",
		})
	}
	if !isValidPhone(noHP) {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "Format no_hp tidak valid (minimal 10-15 digit angka)",
		})
	}
	if utf8.RuneCountInString(noHP) > 20 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "no_hp maksimal 20 karakter",
		})
	}

	if len(req.Items) == 0 {
		return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
			Message: "items wajib diisi minimal satu tiket",
		})
	}

	seenTickets := make(map[int64]bool, len(req.Items))
	sortedItems := make([]createOrderItemRequest, len(req.Items))
	copy(sortedItems, req.Items)

	for _, item := range sortedItems {
		if item.EventTicketID <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "event_ticket_id harus lebih dari 0",
			})
		}
		if item.Quantity <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "quantity harus lebih dari 0",
			})
		}
		if seenTickets[item.EventTicketID] {
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "event_ticket_id tidak boleh duplikat dalam satu pesanan",
			})
		}
		seenTickets[item.EventTicketID] = true
	}

	sort.Slice(sortedItems, func(i, j int) bool {
		return sortedItems[i].EventTicketID < sortedItems[j].EventTicketID
	})

	if config.DB == nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Layanan database tidak tersedia",
		})
	}

	var createdOrder models.Order
	var createdItems []models.OrderItem

	err := config.DB.WithContext(c.UserContext()).Transaction(func(tx *gorm.DB) error {
		type preparedItem struct {
			ticket   models.EventTicket
			quantity int
			subtotal int64
		}

		prepared := make([]preparedItem, 0, len(sortedItems))
		var targetEventID int
		var orderSubtotal int64

		for _, reqItem := range sortedItems {
			var ticket models.EventTicket
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ?", reqItem.EventTicketID).
				First(&ticket).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errOrderTicketNotFound
				}
				return err
			}

			if targetEventID == 0 {
				targetEventID = ticket.EventID
			} else if ticket.EventID != targetEventID {
				return errOrderDifferentEvents
			}

			available := int64(ticket.Kuota) - int64(ticket.Terjual)
			if available < int64(reqItem.Quantity) {
				return errOrderInsufficientQuota
			}

			itemSubtotal, err := safeMulInt64(ticket.Harga, int64(reqItem.Quantity))
			if err != nil {
				return err
			}
			orderSubtotal, err = safeAddInt64(orderSubtotal, itemSubtotal)
			if err != nil {
				return err
			}

			prepared = append(prepared, preparedItem{
				ticket:   ticket,
				quantity: reqItem.Quantity,
				subtotal: itemSubtotal,
			})
		}

		var event models.Event
		if err := tx.First(&event, targetEventID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errOrderEventNotFound
			}
			return err
		}

		statusLower := strings.ToLower(strings.TrimSpace(event.Status))
		if statusLower != "upcoming" && statusLower != "ongoing" {
			return errOrderEventNotActive
		}
		if !event.PenjualanDibuka {
			return errOrderSalesClosed
		}

		createdItems = make([]models.OrderItem, 0, len(prepared))
		for _, p := range prepared {
			var category models.TicketCategory
			if err := tx.First(&category, p.ticket.KategoriID).Error; err != nil {
				return err
			}

			var venueArea models.VenueArea
			if err := tx.First(&venueArea, p.ticket.VenueAreaID).Error; err != nil {
				return err
			}

			res := tx.Model(&models.EventTicket{}).
				Where("id = ? AND terjual + ? <= kuota", p.ticket.ID, p.quantity).
				Update("terjual", gorm.Expr("terjual + ?", p.quantity))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errOrderInsufficientQuota
			}

			createdItems = append(createdItems, models.OrderItem{
				EventTicketID: int64(p.ticket.ID),
				NamaTiket:     buildOrderItemTicketName(category.NamaKategori, venueArea.NamaArea),
				Harga:         models.Rupiah(p.ticket.Harga),
				Quantity:      p.quantity,
				Subtotal:      models.Rupiah(p.subtotal),
			})
		}

		adminFee := calculateOrderAdminFee(orderSubtotal)
		totalHarga, err := safeAddInt64(orderSubtotal, adminFee)
		if err != nil {
			return err
		}

		nowUTC := time.Now().UTC()
		expiredAt := nowUTC.Add(orderPendingExpiryDuration)
		kodeOrder, err := generateOrderCode(nowUTC)
		if err != nil {
			return err
		}

		uid := int64(userID)
		createdOrder = models.Order{
			KodeOrder:    kodeOrder,
			UserID:       &uid,
			NamaPemesan:  namaPemesan,
			EmailPemesan: emailPemesan,
			NoHP:         noHP,
			Subtotal:     models.Rupiah(orderSubtotal),
			AdminFee:     models.Rupiah(adminFee),
			TotalHarga:   models.Rupiah(totalHarga),
			Status:       "pending",
			ExpiredAt:    &expiredAt,
		}

		if err := tx.Create(&createdOrder).Error; err != nil {
			return err
		}

		for i := range createdItems {
			createdItems[i].OrderID = createdOrder.ID
		}
		if err := tx.Create(&createdItems).Error; err != nil {
			return err
		}

		createdOrder.OrderItems = createdItems
		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, errOrderTicketNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Tiket event tidak ditemukan",
			})
		case errors.Is(err, errOrderEventNotFound):
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Konser tidak ditemukan",
			})
		case errors.Is(err, errOrderDifferentEvents):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Semua tiket dalam satu pesanan harus berasal dari event yang sama",
			})
		case errors.Is(err, errOrderAmountOverflow):
			return c.Status(fiber.StatusBadRequest).JSON(models.ErrorResponse{
				Message: "Jumlah atau total harga pesanan melebihi batas maksimum",
			})
		case errors.Is(err, errOrderEventNotActive):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Konser belum atau sudah tidak menerima pemesanan",
			})
		case errors.Is(err, errOrderSalesClosed):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Penjualan tiket konser belum dibuka",
			})
		case errors.Is(err, errOrderInsufficientQuota):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Kuota tiket tidak mencukupi",
			})
		case isUniqueConstraintError(err):
			return c.Status(fiber.StatusConflict).JSON(models.ErrorResponse{
				Message: "Terjadi konflik kode pesanan, silakan coba lagi",
			})
		default:
			return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
				Message: "Gagal membuat pesanan",
			})
		}
	}

	return c.Status(fiber.StatusCreated).JSON(orderResponse{
		Message: "Order berhasil dibuat",
		Data:    &createdOrder,
	})
}

func requireCustomerOrderAuth(c *fiber.Ctx) (int64, int, string) {
	userID, userRole := getAuthUser(c)
	if userID <= 0 || userRole == "" {
		return 0, fiber.StatusUnauthorized, "Unauthorized: Sesi autentikasi tidak ditemukan"
	}
	if userRole != "customer" {
		return 0, fiber.StatusForbidden, "Forbidden: Hanya pengguna dengan role customer yang dapat mengakses pesanan"
	}
	return int64(userID), 0, ""
}

func parseOrderIDParam(c *fiber.Ctx) (int64, error) {
	id, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("ID order tidak valid")
	}
	return id, nil
}

func parseOrderPagination(c *fiber.Ctx) (int, int, int, error) {
	page := defaultOrderPage
	if rawPage := strings.TrimSpace(c.Query("page")); rawPage != "" {
		parsedPage, err := strconv.Atoi(rawPage)
		if err != nil || parsedPage <= 0 {
			return 0, 0, 0, errors.New("Parameter page harus berupa bilangan bulat positif")
		}
		page = parsedPage
	}

	limit := defaultOrderLimit
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsedLimit, err := strconv.Atoi(rawLimit)
		if err != nil || parsedLimit <= 0 {
			return 0, 0, 0, errors.New("Parameter limit harus berupa bilangan bulat positif")
		}
		if parsedLimit > maxOrderLimit {
			parsedLimit = maxOrderLimit
		}
		limit = parsedLimit
	}

	if page-1 > math.MaxInt/limit {
		return 0, 0, 0, errors.New("Parameter page terlalu besar")
	}

	offset := (page - 1) * limit
	return page, limit, offset, nil
}

// GetMyOrders - GET /api/orders (Protected, customer only)
func GetMyOrders(c *fiber.Ctx) error {
	customerID, statusCode, errMsg := requireCustomerOrderAuth(c)
	if statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	page, limit, offset, err := parseOrderPagination(c)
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

	var total int64
	if err := db.Model(&models.Order{}).
		Where("user_id = ?", customerID).
		Count(&total).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal menghitung total data order",
		})
	}

	var totalPages int64
	if total > 0 {
		totalPages = (total + int64(limit) - 1) / int64(limit)
	}

	if total == 0 {
		return c.JSON(orderListResponse{
			Message: "Data order berhasil diambil",
			Data:    []models.Order{},
			Pagination: paginationMeta{
				Page:       page,
				Limit:      limit,
				Total:      0,
				TotalPages: 0,
			},
		})
	}

	var orders []models.Order
	if err := db.Preload("OrderItems", func(tx *gorm.DB) *gorm.DB {
		return tx.Order("id ASC")
	}).
		Where("user_id = ?", customerID).
		Order("created_at DESC, id DESC").
		Limit(limit).
		Offset(offset).
		Find(&orders).Error; err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil data order",
		})
	}

	if orders == nil {
		orders = []models.Order{}
	}

	return c.JSON(orderListResponse{
		Message: "Data order berhasil diambil",
		Data:    orders,
		Pagination: paginationMeta{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

// GetMyOrderByID - GET /api/orders/:id (Protected, customer only)
func GetMyOrderByID(c *fiber.Ctx) error {
	customerID, statusCode, errMsg := requireCustomerOrderAuth(c)
	if statusCode != 0 {
		return c.Status(statusCode).JSON(models.ErrorResponse{
			Message: errMsg,
		})
	}

	orderID, err := parseOrderIDParam(c)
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

	var order models.Order
	if err := config.DB.WithContext(c.UserContext()).
		Preload("OrderItems", func(tx *gorm.DB) *gorm.DB {
			return tx.Order("id ASC")
		}).
		Where("id = ? AND user_id = ?", orderID, customerID).
		First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(models.ErrorResponse{
				Message: "Order tidak ditemukan",
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(models.ErrorResponse{
			Message: "Gagal mengambil detail order",
		})
	}

	return c.JSON(orderResponse{
		Message: "Detail order berhasil diambil",
		Data:    &order,
	})
}
