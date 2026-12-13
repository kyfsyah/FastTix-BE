package controllers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestCreateOfflineOrder_AuthorizationAndValidation(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token", func(t *testing.T) {
		app := fiber.New()
		app.Post("/api/organizer/orders", middleware.Protected, middleware.AdminOrOrganizer, CreateOfflineOrder)
		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/organizer/orders", strings.NewReader(`{}`)))
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("status = %d, expected 401", resp.StatusCode)
		}
	})

	t.Run("AdminOrOrganizer and handler reject customer role with 403", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Post("/api/organizer/orders", middleware.AdminOrOrganizer, CreateOfflineOrder)

		req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders", strings.NewReader(`{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":1}]}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("customer status = %d, expected 403", resp.StatusCode)
		}
	})

	t.Run("input validation returns 400 and valid payload reaches DB guard 500", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Post("/api/organizer/orders", CreateOfflineOrder)

		cases := []struct {
			name         string
			body         string
			expectedCode int
		}{
			{"invalid JSON", `{bad`, fiber.StatusBadRequest},
			{"missing event_id", `{"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":1}]}`, fiber.StatusBadRequest},
			{"empty nama_pemesan", `{"event_id":7,"nama_pemesan":"","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":1}]}`, fiber.StatusBadRequest},
			{"invalid email_pemesan", `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"bad-email","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":1}]}`, fiber.StatusBadRequest},
			{"invalid no_hp", `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"123","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":1}]}`, fiber.StatusBadRequest},
			{"invalid metode_pembayaran", `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"qris","items":[{"event_ticket_id":7,"quantity":1}]}`, fiber.StatusBadRequest},
			{"empty items", `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[]}`, fiber.StatusBadRequest},
			{"zero event_ticket_id", `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":0,"quantity":1}]}`, fiber.StatusBadRequest},
			{"zero quantity", `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":0}]}`, fiber.StatusBadRequest},
			{"duplicate event_ticket_id", `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":1},{"event_ticket_id":7,"quantity":2}]}`, fiber.StatusBadRequest},
			{"valid payload reaches DB guard 500", `{"event_id":7,"nama_pemesan":"Andi Wijaya","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"TRANSFER","items":[{"event_ticket_id":7,"quantity":2}]}`, fiber.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}

type stubOfflineOrderDBState struct {
	eventExists     bool
	eventID         int64
	eventStatus     string
	penjualanDibuka bool
	eventOrgID      *int64

	memberExists bool
	memberRole   string
	memberStatus string
	orgStatus    string

	tickets map[int64]stubOrderTicketRow

	insertOrderErr   error
	insertItemsErr   error
	insertPaymentErr error

	commitCount      int
	rollbackCount    int
	terjualUpdated   int
	paymentInserted  int
	queriedTicketIDs []int64
}

var stubOfflineOrderDriverCounter atomic.Int64

type stubOfflineOrderDriver struct {
	state *stubOfflineOrderDBState
}

func (d *stubOfflineOrderDriver) Open(_ string) (driver.Conn, error) {
	return &stubOfflineOrderConn{state: d.state}, nil
}

type stubOfflineOrderTx struct {
	state *stubOfflineOrderDBState
}

func (t *stubOfflineOrderTx) Commit() error {
	t.state.commitCount++
	return nil
}

func (t *stubOfflineOrderTx) Rollback() error {
	t.state.rollbackCount++
	return nil
}

type stubOfflineOrderConn struct {
	state *stubOfflineOrderDBState
}

func (c *stubOfflineOrderConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubOfflineOrderConn) Close() error { return nil }
func (c *stubOfflineOrderConn) Begin() (driver.Tx, error) {
	return &stubOfflineOrderTx{state: c.state}, nil
}

func (c *stubOfflineOrderConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "event_tickets"`) {
		c.state.terjualUpdated++
	}
	return driver.RowsAffected(1), nil
}

func (c *stubOfflineOrderConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `insert into "orders"`) {
		if c.state.insertOrderErr != nil {
			return nil, c.state.insertOrderErr
		}
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(201)}}}, nil
	}
	if strings.Contains(qLower, `insert into "order_items"`) {
		if c.state.insertItemsErr != nil {
			return nil, c.state.insertItemsErr
		}
		var rows [][]driver.Value
		for id := range c.state.tickets {
			rows = append(rows, []driver.Value{id})
		}
		if len(rows) == 0 {
			rows = [][]driver.Value{{int64(1)}}
		}
		return &stubGenericRows{cols: []string{"id"}, rows: rows}, nil
	}
	if strings.Contains(qLower, `insert into "payments"`) {
		if c.state.insertPaymentErr != nil {
			return nil, c.state.insertPaymentErr
		}
		c.state.paymentInserted++
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(301)}}}, nil
	}
	if strings.Contains(qLower, `from "events"`) {
		if !c.state.eventExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		evID := c.state.eventID
		if evID == 0 {
			evID = 7
		}
		var orgVal driver.Value
		if c.state.eventOrgID != nil {
			orgVal = *c.state.eventOrgID
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "status", "penjualan_dibuka", "organizer_id", "category_id", "created_at", "updated_at"},
			rows: [][]driver.Value{{evID, "Konser Offline FastTix", c.state.eventStatus, c.state.penjualanDibuka, orgVal, int64(1), time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "organizer_members"`) {
		if !c.state.memberExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		orgID := int64(5)
		if c.state.eventOrgID != nil {
			orgID = *c.state.eventOrgID
		}
		return &stubGenericRows{
			cols: []string{"id", "organizer_id", "user_id", "role", "status"},
			rows: [][]driver.Value{{int64(1), orgID, int64(50), c.state.memberRole, c.state.memberStatus}},
		}, nil
	}
	if strings.Contains(qLower, `from "organizers"`) {
		orgID := int64(5)
		if c.state.eventOrgID != nil {
			orgID = *c.state.eventOrgID
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_organizer", "status"},
			rows: [][]driver.Value{{orgID, "FastTix Organizer", c.state.orgStatus}},
		}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) {
		var reqID int64
		if len(args) >= 1 {
			if id, ok := args[0].Value.(int64); ok {
				reqID = id
				c.state.queriedTicketIDs = append(c.state.queriedTicketIDs, id)
			}
		}
		tRow, ok := c.state.tickets[reqID]
		if !ok {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: [][]driver.Value{{tRow.id, tRow.eventID, tRow.kategoriID, tRow.venueAreaID, tRow.harga, tRow.kuota, tRow.terjual, time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "ticket_categories"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama_kategori", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "VIP", time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		return &stubGenericRows{
			cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas", "created_at"},
			rows: [][]driver.Value{{int64(4), int64(10), "Tribun A", "seating", int64(500), time.Now()}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubOfflineOrderDB(t *testing.T, state *stubOfflineOrderDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_offline_order_pg_%d", stubOfflineOrderDriverCounter.Add(1))
	sql.Register(driverName, &stubOfflineOrderDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("failed opening stub sql DB: %v", err)
	}
	gormDB, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("failed opening stub gorm DB: %v", err)
	}
	config.DB = gormDB
	t.Cleanup(func() { _ = sqlDB.Close() })
}

func TestCreateOfflineOrder_WithStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	orgID := int64(5)

	newActorApp := func(userID int, role string) *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", role)
			return c.Next()
		})
		app.Post("/api/organizer/orders", CreateOfflineOrder)
		return app
	}

	t.Run("organizer ownership and membership authorization", func(t *testing.T) {
		validBody := `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":1}]}`

		cases := []struct {
			name         string
			actorRole    string
			state        *stubOfflineOrderDBState
			expectedCode int
		}{
			{
				name:         "event without organizer rejected 403 for organizer user",
				actorRole:    "organizer",
				state:        &stubOfflineOrderDBState{eventExists: true, eventID: 7, eventOrgID: nil},
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "organizer not member of event organizer returns 403",
				actorRole:    "organizer",
				state:        &stubOfflineOrderDBState{eventExists: true, eventID: 7, eventOrgID: &orgID, memberExists: false},
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "inactive organizer membership returns 403",
				actorRole:    "organizer",
				state:        &stubOfflineOrderDBState{eventExists: true, eventID: 7, eventOrgID: &orgID, memberExists: true, memberRole: "ticketing", memberStatus: "inactive", orgStatus: "active"},
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "finance role in organizer returns 403",
				actorRole:    "organizer",
				state:        &stubOfflineOrderDBState{eventExists: true, eventID: 7, eventOrgID: &orgID, memberExists: true, memberRole: "finance", memberStatus: "active", orgStatus: "active"},
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "suspended organizer returns 403",
				actorRole:    "organizer",
				state:        &stubOfflineOrderDBState{eventExists: true, eventID: 7, eventOrgID: &orgID, memberExists: true, memberRole: "owner", memberStatus: "active", orgStatus: "suspended"},
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:      "active ticketing role succeeds 201",
				actorRole: "organizer",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: true, eventOrgID: &orgID,
					memberExists: true, memberRole: "ticketing", memberStatus: "active", orgStatus: "active",
					tickets: map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 0}},
				},
				expectedCode: fiber.StatusCreated,
			},
			{
				name:      "global admin succeeds 201 for operational offline order",
				actorRole: "admin",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "ongoing", penjualanDibuka: true, eventOrgID: &orgID,
					tickets: map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 0}},
				},
				expectedCode: fiber.StatusCreated,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubOfflineOrderDB(t, tc.state)
				app := newActorApp(50, tc.actorRole)
				req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders", strings.NewReader(validBody))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					b, _ := io.ReadAll(resp.Body)
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(b))
				}
			})
		}
	})

	t.Run("validation, free ticket guard, and transaction rollbacks", func(t *testing.T) {
		validBody := `{"event_id":7,"nama_pemesan":"Andi","email_pemesan":"andi@example.com","no_hp":"081234567890","metode_pembayaran":"cash","items":[{"event_ticket_id":7,"quantity":2}]}`

		cases := []struct {
			name             string
			state            *stubOfflineOrderDBState
			expectedCode     int
			expectedMsg      string
			expectedRollback int
			expectedCommit   int
			expectedTerjual  int
			expectedPayment  int
		}{
			{
				name:             "event not found returns 404",
				state:            &stubOfflineOrderDBState{eventExists: false},
				expectedCode:     fiber.StatusNotFound,
				expectedRollback: 0,
			},
			{
				name: "ticket from different event returns 400 and rolls back",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: true, eventOrgID: &orgID,
					tickets: map[int64]stubOrderTicketRow{7: {id: 7, eventID: 99, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 0}},
				},
				expectedCode:     fiber.StatusBadRequest,
				expectedRollback: 1,
			},
			{
				name: "event draft returns 409 and rolls back",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "draft", penjualanDibuka: true, eventOrgID: &orgID,
					tickets: map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 0}},
				},
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name: "penjualan_dibuka false returns 409 and rolls back",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: false, eventOrgID: &orgID,
					tickets: map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 0}},
				},
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name: "insufficient quota returns 409 and rolls back",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: true, eventOrgID: &orgID,
					tickets: map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 1, terjual: 0}},
				},
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name: "free ticket returns 400 and does not create payment",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: true, eventOrgID: &orgID,
					tickets: map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 0, kuota: 10, terjual: 0}},
				},
				expectedCode:     fiber.StatusBadRequest,
				expectedMsg:      "Tiket gratis belum didukung untuk offline order",
				expectedRollback: 1,
			},
			{
				name: "rollback when order insert fails",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: true, eventOrgID: &orgID,
					tickets:        map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 0}},
					insertOrderErr: errors.New("db order fail"),
				},
				expectedCode:     fiber.StatusInternalServerError,
				expectedRollback: 1,
				expectedTerjual:  1,
			},
			{
				name: "rollback when order_items insert fails",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: true, eventOrgID: &orgID,
					tickets:        map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 0}},
					insertItemsErr: errors.New("db items fail"),
				},
				expectedCode:     fiber.StatusInternalServerError,
				expectedRollback: 1,
				expectedTerjual:  1,
			},
			{
				name: "rollback when payment insert fails",
				state: &stubOfflineOrderDBState{
					eventExists: true, eventID: 7, eventStatus: "upcoming", penjualanDibuka: true, eventOrgID: &orgID,
					tickets:          map[int64]stubOrderTicketRow{7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 0}},
					insertPaymentErr: errors.New("db payment fail"),
				},
				expectedCode:     fiber.StatusInternalServerError,
				expectedRollback: 1,
				expectedTerjual:  1,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubOfflineOrderDB(t, tc.state)
				app := newActorApp(1, "admin")
				req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders", strings.NewReader(validBody))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				bodyBytes, _ := io.ReadAll(resp.Body)

				if resp.StatusCode != tc.expectedCode {
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(bodyBytes))
				}
				if tc.expectedMsg != "" && !strings.Contains(string(bodyBytes), tc.expectedMsg) {
					t.Errorf("body = %s, expected to contain %q", string(bodyBytes), tc.expectedMsg)
				}
				if tc.state.rollbackCount != tc.expectedRollback {
					t.Errorf("rollbackCount = %d, expected %d", tc.state.rollbackCount, tc.expectedRollback)
				}
				if tc.state.commitCount != tc.expectedCommit {
					t.Errorf("commitCount = %d, expected %d", tc.state.commitCount, tc.expectedCommit)
				}
				if tc.state.terjualUpdated != tc.expectedTerjual {
					t.Errorf("terjualUpdated = %d, expected %d", tc.state.terjualUpdated, tc.expectedTerjual)
				}
				if tc.state.paymentInserted != tc.expectedPayment {
					t.Errorf("paymentInserted = %d, expected %d", tc.state.paymentInserted, tc.expectedPayment)
				}
			})
		}
	})

	t.Run("success creates offline order and pending payment with ascending lock and 5% fee", func(t *testing.T) {
		state := &stubOfflineOrderDBState{
			eventExists:     true,
			eventID:         7,
			eventStatus:     "ongoing",
			penjualanDibuka: true,
			eventOrgID:      &orgID,
			memberExists:    true,
			memberRole:      "owner",
			memberStatus:    "active",
			orgStatus:       "active",
			tickets: map[int64]stubOrderTicketRow{
				7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 150000, kuota: 10, terjual: 2},
				9: {id: 9, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 50010, kuota: 10, terjual: 0},
			},
		}
		setupStubOfflineOrderDB(t, state)
		app := newActorApp(50, "organizer")

		body := `{"event_id":7,"nama_pemesan":"Andi Wijaya","email_pemesan":"ANDI@example.com","no_hp":"081234567890","metode_pembayaran":"TRANSFER","items":[{"event_ticket_id":9,"quantity":1},{"event_ticket_id":7,"quantity":2}]}`
		req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		bodyBytes, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(bodyBytes))
		}
		if !reflect.DeepEqual(state.queriedTicketIDs, []int64{7, 9}) {
			t.Errorf("queriedTicketIDs = %v, expected [7 9]", state.queriedTicketIDs)
		}
		if state.commitCount != 1 || state.rollbackCount != 0 {
			t.Errorf("commit=%d rollback=%d, expected commit=1 rollback=0", state.commitCount, state.rollbackCount)
		}
		if state.terjualUpdated != 2 {
			t.Errorf("terjualUpdated = %d, expected 2", state.terjualUpdated)
		}
		if state.paymentInserted != 1 {
			t.Errorf("paymentInserted = %d, expected 1", state.paymentInserted)
		}

		var res offlineOrderResponse
		if err := json.Unmarshal(bodyBytes, &res); err != nil {
			t.Fatalf("failed unmarshaling response: %v, body = %s", err, string(bodyBytes))
		}
		if res.Data == nil || res.Payment == nil {
			t.Fatalf("expected non-nil data and payment, got %+v", res)
		}
		if !regexp.MustCompile(`^FTX-\d{8}-[0-9A-F]{8}$`).MatchString(res.Data.KodeOrder) {
			t.Errorf("KodeOrder = %q, unexpected format", res.Data.KodeOrder)
		}
		if res.Data.UserID != nil {
			t.Errorf("UserID = %v, expected nil for offline order", *res.Data.UserID)
		}
		if res.Data.SalesChannel != "offline" {
			t.Errorf("SalesChannel = %q, expected offline", res.Data.SalesChannel)
		}
		if res.Data.CreatedBy == nil || *res.Data.CreatedBy != 50 {
			t.Errorf("CreatedBy = %v, expected 50", res.Data.CreatedBy)
		}
		if res.Data.EmailPemesan != "andi@example.com" {
			t.Errorf("EmailPemesan = %q, expected andi@example.com", res.Data.EmailPemesan)
		}
		if res.Data.Status != "pending" {
			t.Errorf("Status = %q, expected pending", res.Data.Status)
		}
		if res.Data.ExpiredAt != nil {
			t.Errorf("ExpiredAt = %v, expected nil for offline order", res.Data.ExpiredAt)
		}
		// 150000*2 + 50010*1 = 350010; 5% of 350010 = 17500.5 -> rounded half-up = 17501; total = 367511
		if res.Data.Subtotal != models.Rupiah(350010) {
			t.Errorf("Subtotal = %d, expected 350010", res.Data.Subtotal)
		}
		if res.Data.AdminFee != models.Rupiah(17501) {
			t.Errorf("AdminFee = %d, expected 17501", res.Data.AdminFee)
		}
		if res.Data.TotalHarga != models.Rupiah(367511) {
			t.Errorf("TotalHarga = %d, expected 367511", res.Data.TotalHarga)
		}
		if len(res.Data.OrderItems) != 2 {
			t.Fatalf("len(OrderItems) = %d, expected 2", len(res.Data.OrderItems))
		}
		if res.Data.OrderItems[0].NamaTiket != "VIP - Tribun A" {
			t.Errorf("OrderItems[0].NamaTiket = %q, expected 'VIP - Tribun A'", res.Data.OrderItems[0].NamaTiket)
		}

		if res.Payment.OrderID != res.Data.ID {
			t.Errorf("Payment.OrderID = %d, expected %d", res.Payment.OrderID, res.Data.ID)
		}
		if res.Payment.MetodePembayaran != "transfer" {
			t.Errorf("Payment.MetodePembayaran = %q, expected transfer", res.Payment.MetodePembayaran)
		}
		if res.Payment.JumlahBayar != res.Data.TotalHarga {
			t.Errorf("Payment.JumlahBayar = %d, expected %d", res.Payment.JumlahBayar, res.Data.TotalHarga)
		}
		if res.Payment.Status != "pending" {
			t.Errorf("Payment.Status = %q, expected pending", res.Payment.Status)
		}
		if res.Payment.BuktiPembayaran != nil || res.Payment.VerifiedBy != nil || res.Payment.VerifiedAt != nil || res.Payment.CatatanAdmin != nil ||
			res.Payment.MidtransOrderID != nil || res.Payment.MidtransTransactionID != nil || res.Payment.PaymentType != nil || res.Payment.TransactionStatus != nil || res.Payment.SettlementTime != nil {
			t.Errorf("expected payment proof, verifier, and Midtrans fields to be nil, got %+v", res.Payment)
		}
	})
}
