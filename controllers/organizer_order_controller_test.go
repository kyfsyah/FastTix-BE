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
		if res.Payment.BuktiPembayaran != nil || res.Payment.VerifiedBy != nil || res.Payment.VerifiedAt != nil || res.Payment.Notes != nil ||
			res.Payment.MidtransOrderID != nil || res.Payment.MidtransTransactionID != nil || res.Payment.PaymentType != nil || res.Payment.TransactionStatus != nil || res.Payment.SettlementTime != nil {
			t.Errorf("expected payment proof, verifier, and Midtrans fields to be nil, got %+v", res.Payment)
		}
	})
}

func TestTicketGenerators_FormatAndUniqueness(t *testing.T) {
	now := time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)
	codeRe := regexp.MustCompile(`^TIX-20261214-[0-9A-F]{16}$`)
	uuidV4Re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	seenCodes := make(map[string]bool, 50)
	seenTokens := make(map[string]bool, 50)

	for i := 0; i < 50; i++ {
		code, err := generateTicketCode(now)
		if err != nil {
			t.Fatalf("generateTicketCode error: %v", err)
		}
		if len(code) > 100 || !codeRe.MatchString(code) {
			t.Errorf("unexpected ticket code %q (len=%d)", code, len(code))
		}
		if seenCodes[code] {
			t.Errorf("duplicate generated ticket code %q", code)
		}
		seenCodes[code] = true

		token, err := generateUUIDv4()
		if err != nil {
			t.Fatalf("generateUUIDv4 error: %v", err)
		}
		if !uuidV4Re.MatchString(token) {
			t.Errorf("unexpected UUID v4 token %q", token)
		}
		if seenTokens[token] {
			t.Errorf("duplicate generated QR token %q", token)
		}
		seenTokens[token] = true
	}
}

func TestConfirmOfflineOrderPayment_AuthorizationAndValidation(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token", func(t *testing.T) {
		app := fiber.New()
		app.Post("/api/organizer/orders/:id/confirm-payment", middleware.Protected, middleware.AdminOrOrganizer, ConfirmOfflineOrderPayment)
		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", nil))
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
		app.Post("/api/organizer/orders/:id/confirm-payment", middleware.AdminOrOrganizer, ConfirmOfflineOrderPayment)

		resp, _ := app.Test(httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", nil))
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("customer status = %d, expected 403", resp.StatusCode)
		}
	})

	t.Run("invalid order ID and malformed JSON body return 400, valid empty or note body reaches DB guard 500", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Post("/api/organizer/orders/:id/confirm-payment", ConfirmOfflineOrderPayment)

		cases := []struct {
			name         string
			path         string
			body         string
			expectedCode int
		}{
			{"non-numeric id", "/api/organizer/orders/abc/confirm-payment", `{}`, fiber.StatusBadRequest},
			{"zero id", "/api/organizer/orders/0/confirm-payment", `{}`, fiber.StatusBadRequest},
			{"negative id", "/api/organizer/orders/-5/confirm-payment", `{}`, fiber.StatusBadRequest},
			{"malformed JSON body", "/api/organizer/orders/2/confirm-payment", `{bad`, fiber.StatusBadRequest},
			{"empty body allowed", "/api/organizer/orders/2/confirm-payment", ``, fiber.StatusInternalServerError},
			{"null notes allowed", "/api/organizer/orders/2/confirm-payment", `{"notes":null}`, fiber.StatusInternalServerError},
			{"empty notes allowed", "/api/organizer/orders/2/confirm-payment", `{"notes":"   "}`, fiber.StatusInternalServerError},
			{"valid notes reaches DB guard", "/api/organizer/orders/2/confirm-payment", `{"notes":"Pembayaran cash sudah diterima"}`, fiber.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var reader io.Reader
				if tc.body != "" {
					reader = strings.NewReader(tc.body)
				}
				req := httptest.NewRequest(http.MethodPost, tc.path, reader)
				if tc.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}

type stubConfirmOrderItemRow struct {
	id            int64
	orderID       int64
	eventTicketID int64
	quantity      int
}

type stubInsertedTicket struct {
	orderItemID int64
	kodeTiket   string
	qrToken     string
	status      string
	issuedAtSet bool
}

type stubConfirmPaymentDBState struct {
	orderExists   bool
	orderID       int64
	orderStatus   string
	salesChannel  string
	paymentExists bool
	paymentID     int64
	paymentStatus string
	paymentMethod string

	orderItems []stubConfirmOrderItemRow
	ticketsMap map[int64]stubOrderTicketRow

	eventExists bool
	eventID     int64
	eventStatus string
	eventOrgID  *int64

	memberExists bool
	memberRole   string
	memberStatus string
	orgStatus    string

	existingTicketCount int64
	paymentRowsAffected int64
	orderRowsAffected   int64
	insertTicketsErr    error
	updatePaymentErr    error
	updateOrderErr      error

	commitCount              int
	rollbackCount            int
	paymentUpdated           int
	orderUpdated             int
	terjualUpdated           int
	ordersForUpdate          bool
	paymentsForUpdate        bool
	lastPaymentUpdateQuery   string
	paymentUpdateHasNotesCol bool
	paymentUpdateHasOldCol   bool
	lastPaymentNotes         *string
	insertedTickets          []stubInsertedTicket
}

var stubConfirmPaymentDriverCounter atomic.Int64

type stubConfirmPaymentDriver struct {
	state *stubConfirmPaymentDBState
}

func (d *stubConfirmPaymentDriver) Open(_ string) (driver.Conn, error) {
	return &stubConfirmPaymentConn{state: d.state}, nil
}

type stubConfirmPaymentTx struct {
	state *stubConfirmPaymentDBState
}

func (t *stubConfirmPaymentTx) Commit() error {
	t.state.commitCount++
	return nil
}

func (t *stubConfirmPaymentTx) Rollback() error {
	t.state.rollbackCount++
	return nil
}

type stubConfirmPaymentConn struct {
	state *stubConfirmPaymentDBState
}

func (c *stubConfirmPaymentConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubConfirmPaymentConn) Close() error { return nil }
func (c *stubConfirmPaymentConn) Begin() (driver.Tx, error) {
	return &stubConfirmPaymentTx{state: c.state}, nil
}

func (c *stubConfirmPaymentConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "event_tickets"`) {
		c.state.terjualUpdated++
		return driver.RowsAffected(1), nil
	}
	if strings.Contains(qLower, `update "payments"`) {
		if c.state.updatePaymentErr != nil {
			return nil, c.state.updatePaymentErr
		}
		c.state.lastPaymentUpdateQuery = query
		c.state.paymentUpdateHasNotesCol = false
		c.state.paymentUpdateHasOldCol = false
		c.state.lastPaymentNotes = nil
		setIdx := strings.Index(qLower, " set ")
		whereIdx := strings.Index(qLower, " where ")
		if setIdx >= 0 && whereIdx > setIdx {
			setClause := qLower[setIdx+len(" set ") : whereIdx]
			assignments := strings.Split(setClause, ",")
			for idx, assign := range assignments {
				parts := strings.SplitN(strings.TrimSpace(assign), "=", 2)
				if len(parts) == 2 {
					colName := strings.Trim(strings.TrimSpace(parts[0]), `"`)
					if colName == "catatan_admin" {
						c.state.paymentUpdateHasOldCol = true
					}
					if colName == "notes" && idx < len(args) {
						c.state.paymentUpdateHasNotesCol = true
						if args[idx].Value != nil {
							if s, ok := args[idx].Value.(string); ok {
								valCopy := s
								c.state.lastPaymentNotes = &valCopy
							}
						}
					}
				}
			}
		}
		if c.state.paymentRowsAffected < 0 {
			return driver.RowsAffected(0), nil
		}
		c.state.paymentUpdated++
		if c.state.paymentRowsAffected > 0 {
			return driver.RowsAffected(c.state.paymentRowsAffected), nil
		}
		return driver.RowsAffected(1), nil
	}
	if strings.Contains(qLower, `update "orders"`) {
		if c.state.updateOrderErr != nil {
			return nil, c.state.updateOrderErr
		}
		if c.state.orderRowsAffected < 0 {
			return driver.RowsAffected(0), nil
		}
		c.state.orderUpdated++
		if c.state.orderRowsAffected > 0 {
			return driver.RowsAffected(c.state.orderRowsAffected), nil
		}
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

func (c *stubConfirmPaymentConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "orders"`) {
		if strings.Contains(qLower, "for update") {
			c.state.ordersForUpdate = true
		}
		if !c.state.orderExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		oid := c.state.orderID
		if oid == 0 {
			oid = 2
		}
		return &stubGenericRows{
			cols: []string{"id", "kode_order", "nama_pemesan", "email_pemesan", "no_hp", "subtotal", "admin_fee", "total_harga", "status", "sales_channel", "created_at", "updated_at"},
			rows: [][]driver.Value{{oid, "FTX-20261214-AABBCCDD", "Andi", "andi@example.com", "081234567890", int64(200000), int64(10000), int64(210000), c.state.orderStatus, c.state.salesChannel, time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "order_items"`) {
		if len(c.state.orderItems) == 0 {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		rows := make([][]driver.Value, 0, len(c.state.orderItems))
		for _, item := range c.state.orderItems {
			rows = append(rows, []driver.Value{
				item.id, item.orderID, item.eventTicketID, "VIP - Tribun A", int64(100000), item.quantity, int64(100000) * int64(item.quantity), time.Now(),
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "event_ticket_id", "nama_tiket", "harga", "quantity", "subtotal", "created_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) {
		if len(c.state.ticketsMap) == 0 {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		rows := make([][]driver.Value, 0, len(args))
		seen := make(map[int64]bool)
		for _, arg := range args {
			if id, ok := arg.Value.(int64); ok && !seen[id] {
				if row, exists := c.state.ticketsMap[id]; exists {
					seen[id] = true
					rows = append(rows, []driver.Value{row.id, row.eventID, row.kategoriID, row.venueAreaID, row.harga, row.kuota, row.terjual, time.Now(), time.Now()})
				}
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: rows,
		}, nil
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
		evStatus := c.state.eventStatus
		if evStatus == "" {
			evStatus = "ongoing"
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_konser", "status", "penjualan_dibuka", "organizer_id", "category_id", "created_at", "updated_at"},
			rows: [][]driver.Value{{evID, "Konser Offline FastTix", evStatus, true, orgVal, int64(1), time.Now(), time.Now()}},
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
	if strings.Contains(qLower, `from "payments"`) {
		if strings.Contains(qLower, "for update") {
			c.state.paymentsForUpdate = true
		}
		if !c.state.paymentExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		pid := c.state.paymentID
		if pid == 0 {
			pid = 301
		}
		oid := c.state.orderID
		if oid == 0 {
			oid = 2
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "metode_pembayaran", "jumlah_bayar", "status", "created_at", "updated_at"},
			rows: [][]driver.Value{{pid, oid, c.state.paymentMethod, int64(210000), c.state.paymentStatus, time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `from "tickets"`) && strings.Contains(qLower, "count(") {
		return &stubGenericRows{
			cols: []string{"count"},
			rows: [][]driver.Value{{c.state.existingTicketCount}},
		}, nil
	}
	if strings.Contains(qLower, `insert into "tickets"`) {
		if c.state.insertTicketsErr != nil {
			return nil, c.state.insertTicketsErr
		}
		startCol := strings.Index(qLower, `insert into "tickets" (`)
		endCol := strings.Index(qLower, `) values`)
		if startCol >= 0 && endCol > startCol {
			rawCols := qLower[startCol+len(`insert into "tickets" (`) : endCol]
			colParts := strings.Split(rawCols, ",")
			cols := make([]string, len(colParts))
			for i, col := range colParts {
				cols[i] = strings.Trim(strings.TrimSpace(col), `"`)
			}
			numCols := len(cols)
			if numCols > 0 && len(args)%numCols == 0 {
				numRows := len(args) / numCols
				retRows := make([][]driver.Value, 0, numRows)
				for r := 0; r < numRows; r++ {
					var rec stubInsertedTicket
					for colIdx, colName := range cols {
						val := args[r*numCols+colIdx].Value
						switch colName {
						case "order_item_id":
							if v, ok := val.(int64); ok {
								rec.orderItemID = v
							}
						case "kode_tiket":
							if v, ok := val.(string); ok {
								rec.kodeTiket = v
							}
						case "qr_token":
							if v, ok := val.(string); ok {
								rec.qrToken = v
							}
						case "status":
							if v, ok := val.(string); ok {
								rec.status = v
							}
						case "issued_at":
							if val != nil {
								rec.issuedAtSet = true
							}
						}
					}
					c.state.insertedTickets = append(c.state.insertedTickets, rec)
					retRows = append(retRows, []driver.Value{int64(900 + r)})
				}
				return &stubGenericRows{cols: []string{"id"}, rows: retRows}, nil
			}
		}
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(900)}}}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubConfirmPaymentDB(t *testing.T, state *stubConfirmPaymentDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_confirm_payment_pg_%d", stubConfirmPaymentDriverCounter.Add(1))
	sql.Register(driverName, &stubConfirmPaymentDriver{state: state})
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

func TestConfirmOfflineOrderPayment_WithStubDB(t *testing.T) {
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
		app.Post("/api/organizer/orders/:id/confirm-payment", ConfirmOfflineOrderPayment)
		return app
	}

	baseState := func() *stubConfirmPaymentDBState {
		return &stubConfirmPaymentDBState{
			orderExists:   true,
			orderID:       2,
			orderStatus:   "pending",
			salesChannel:  "offline",
			paymentExists: true,
			paymentID:     301,
			paymentStatus: "pending",
			paymentMethod: "cash",
			orderItems: []stubConfirmOrderItemRow{
				{id: 11, orderID: 2, eventTicketID: 7, quantity: 2},
				{id: 12, orderID: 2, eventTicketID: 9, quantity: 3},
			},
			ticketsMap: map[int64]stubOrderTicketRow{
				7: {id: 7, eventID: 7, kategoriID: 1, venueAreaID: 4, harga: 100000, kuota: 10, terjual: 2},
				9: {id: 9, eventID: 7, kategoriID: 1, venueAreaID: 5, harga: 150000, kuota: 10, terjual: 3},
			},
			eventExists:  true,
			eventID:      7,
			eventOrgID:   &orgID,
			memberExists: true,
			memberRole:   "ticketing",
			memberStatus: "active",
			orgStatus:    "active",
		}
	}

	t.Run("authorization roles and ownership", func(t *testing.T) {
		cases := []struct {
			name         string
			actorRole    string
			mutate       func(s *stubConfirmPaymentDBState)
			expectedCode int
		}{
			{
				name:         "finance organizer role rejected 403",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberRole = "finance" },
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "inactive membership rejected 403",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberStatus = "inactive" },
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "suspended organizer rejected 403",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.orgStatus = "suspended" },
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "non-member organizer rejected 403",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberExists = false },
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "event without organizer rejected 403 for organizer",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.eventOrgID = nil },
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "owner role allowed 200",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberRole = "owner" },
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "admin role in organizer allowed 200",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberRole = "admin" },
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "event_manager role allowed 200",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberRole = "event_manager" },
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "ticketing role allowed 200",
				actorRole:    "organizer",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberRole = "ticketing" },
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "global admin allowed 200",
				actorRole:    "admin",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberExists = false },
				expectedCode: fiber.StatusOK,
			},
			{
				name:         "global superadmin allowed 200",
				actorRole:    "superadmin",
				mutate:       func(s *stubConfirmPaymentDBState) { s.memberExists = false },
				expectedCode: fiber.StatusOK,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				st := baseState()
				tc.mutate(st)
				setupStubConfirmPaymentDB(t, st)

				app := newActorApp(50, tc.actorRole)
				req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", nil)
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					b, _ := io.ReadAll(resp.Body)
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(b))
				}
			})
		}
	})

	t.Run("state validation, duplicate prevention, and rollbacks", func(t *testing.T) {
		cases := []struct {
			name             string
			actorRole        string
			mutate           func(s *stubConfirmPaymentDBState)
			expectedCode     int
			expectedCommit   int
			expectedRollback int
			expectUpdatedPay int
			expectUpdatedOrd int
		}{
			{
				name:             "order not found returns 404",
				actorRole:        "admin",
				mutate:           func(s *stubConfirmPaymentDBState) { s.orderExists = false },
				expectedCode:     fiber.StatusNotFound,
				expectedRollback: 0,
			},
			{
				name:             "online order returns 409 and rolls back",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.salesChannel = "online" },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name:             "paid order returns 409 and rolls back",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.orderStatus = "paid" },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name:             "cancelled order returns 409 and rolls back",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.orderStatus = "cancelled" },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name:             "payment not found returns 404 and rolls back",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.paymentExists = false },
				expectedCode:     fiber.StatusNotFound,
				expectedRollback: 1,
			},
			{
				name:             "already verified payment returns 409 and rolls back",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.paymentStatus = "verified" },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name:             "online/qris payment method returns 409 and rolls back",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.paymentMethod = "qris" },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name:             "empty order items returns 409",
				actorRole:        "admin",
				mutate:           func(s *stubConfirmPaymentDBState) { s.orderItems = nil },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 0,
			},
			{
				name:      "zero quantity order item returns 409",
				actorRole: "admin",
				mutate: func(s *stubConfirmPaymentDBState) {
					s.orderItems = []stubConfirmOrderItemRow{{id: 11, orderID: 2, eventTicketID: 7, quantity: 0}}
				},
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 0,
			},
			{
				name:             "existing issued tickets returns 409 and prevents duplicate issuance",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.existingTicketCount = 2 },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name:             "concurrent payment update race (RowsAffected 0) rolls back 409",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.paymentRowsAffected = -1 },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
			},
			{
				name:             "concurrent order update race (RowsAffected 0) rolls back 409",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.orderRowsAffected = -1 },
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
				expectUpdatedPay: 1,
			},
			{
				name:             "ticket insert DB failure rolls back payment verified and order paid updates",
				actorRole:        "organizer",
				mutate:           func(s *stubConfirmPaymentDBState) { s.insertTicketsErr = errors.New("db ticket insert fail") },
				expectedCode:     fiber.StatusInternalServerError,
				expectedRollback: 1,
				expectUpdatedPay: 1,
				expectUpdatedOrd: 1,
			},
			{
				name:      "ticket unique constraint conflict returns 409 and rolls back updates",
				actorRole: "organizer",
				mutate: func(s *stubConfirmPaymentDBState) {
					s.insertTicketsErr = errors.New("ERROR: duplicate key value violates unique constraint (23505)")
				},
				expectedCode:     fiber.StatusConflict,
				expectedRollback: 1,
				expectUpdatedPay: 1,
				expectUpdatedOrd: 1,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				st := baseState()
				tc.mutate(st)
				setupStubConfirmPaymentDB(t, st)

				app := newActorApp(50, tc.actorRole)
				req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", strings.NewReader(`{"notes":"Pembayaran cash diterima"}`))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				bodyBytes, _ := io.ReadAll(resp.Body)

				if resp.StatusCode != tc.expectedCode {
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(bodyBytes))
				}
				if st.commitCount != tc.expectedCommit {
					t.Errorf("commitCount = %d, expected %d", st.commitCount, tc.expectedCommit)
				}
				if st.rollbackCount != tc.expectedRollback {
					t.Errorf("rollbackCount = %d, expected %d", st.rollbackCount, tc.expectedRollback)
				}
				if st.paymentUpdated != tc.expectUpdatedPay {
					t.Errorf("paymentUpdated = %d, expected %d", st.paymentUpdated, tc.expectUpdatedPay)
				}
				if st.orderUpdated != tc.expectUpdatedOrd {
					t.Errorf("orderUpdated = %d, expected %d", st.orderUpdated, tc.expectUpdatedOrd)
				}
				if len(st.insertedTickets) != 0 {
					t.Errorf("expected 0 inserted tickets on error/rollback, got %d", len(st.insertedTickets))
				}
			})
		}
	})

	t.Run("success confirms transfer payment, marks order paid, locks rows, and issues quantity tickets", func(t *testing.T) {
		st := baseState()
		st.paymentMethod = "transfer"
		setupStubConfirmPaymentDB(t, st)

		app := newActorApp(50, "organizer")
		req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", strings.NewReader(`{"notes":"Pembayaran cash sudah diterima"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		bodyBytes, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(bodyBytes))
		}
		if !st.ordersForUpdate || !st.paymentsForUpdate {
			t.Errorf("expected FOR UPDATE locks on orders=%v and payments=%v", st.ordersForUpdate, st.paymentsForUpdate)
		}
		if st.terjualUpdated != 0 {
			t.Errorf("terjualUpdated = %d, expected 0 (quota must not be modified on confirm)", st.terjualUpdated)
		}
		if st.paymentUpdated != 1 || st.orderUpdated != 1 {
			t.Errorf("paymentUpdated=%d orderUpdated=%d, expected 1 and 1", st.paymentUpdated, st.orderUpdated)
		}
		if st.commitCount != 1 || st.rollbackCount != 0 {
			t.Errorf("commit=%d rollback=%d, expected commit=1 rollback=0", st.commitCount, st.rollbackCount)
		}
		if st.paymentUpdateHasOldCol {
			t.Errorf("legacy column catatan_admin must not be used in SQL update (%q)", st.lastPaymentUpdateQuery)
		}
		if !st.paymentUpdateHasNotesCol || st.lastPaymentNotes == nil || *st.lastPaymentNotes != "Pembayaran cash sudah diterima" {
			t.Errorf("expected notes='Pembayaran cash sudah diterima' in SQL update (%q), got hasCol=%v val=%v",
				st.lastPaymentUpdateQuery, st.paymentUpdateHasNotesCol, st.lastPaymentNotes)
		}

		var res confirmOfflinePaymentResponse
		if err := json.Unmarshal(bodyBytes, &res); err != nil {
			t.Fatalf("failed unmarshaling response: %v, body = %s", err, string(bodyBytes))
		}
		if res.Data == nil {
			t.Fatalf("expected non-nil response data")
		}
		if res.Data.OrderID != 2 || res.Data.Status != "paid" || res.Data.PaymentStatus != "verified" || res.Data.TotalTiket != 5 {
			t.Errorf("unexpected response data: %+v", res.Data)
		}

		if len(st.insertedTickets) != 5 {
			t.Fatalf("len(insertedTickets) = %d, expected 5 (2 + 3)", len(st.insertedTickets))
		}

		uuidV4Re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
		seenCodes := make(map[string]bool)
		seenQR := make(map[string]bool)
		itemCounts := make(map[int64]int)

		for i, tk := range st.insertedTickets {
			if tk.status != "valid" {
				t.Errorf("ticket[%d].status = %q, expected valid", i, tk.status)
			}
			if !tk.issuedAtSet {
				t.Errorf("ticket[%d].issued_at should not be nil", i)
			}
			if tk.kodeTiket == "" || len(tk.kodeTiket) > 100 || seenCodes[tk.kodeTiket] {
				t.Errorf("ticket[%d].kodeTiket invalid or duplicate: %q", i, tk.kodeTiket)
			}
			seenCodes[tk.kodeTiket] = true
			if !uuidV4Re.MatchString(tk.qrToken) || seenQR[tk.qrToken] {
				t.Errorf("ticket[%d].qrToken invalid or duplicate: %q", i, tk.qrToken)
			}
			seenQR[tk.qrToken] = true
			itemCounts[tk.orderItemID]++
		}
		if itemCounts[11] != 2 || itemCounts[12] != 3 {
			t.Errorf("issued counts per order_item_id = %v, expected map[11:2 12:3]", itemCounts)
		}
	})

	t.Run("notes handling variations (filled, omitted, null, empty, whitespace-trimmed, legacy fields ignored)", func(t *testing.T) {
		cases := []struct {
			name            string
			body            string
			contentType     string
			expectHasCol    bool
			expectSavedNote string
		}{
			{
				name:            "notes terisi tersimpan ke kolom notes",
				body:            `{"notes":"Pembayaran cash sudah diterima"}`,
				contentType:     "application/json",
				expectHasCol:    true,
				expectSavedNote: "Pembayaran cash sudah diterima",
			},
			{
				name:         "request tanpa body tetap berhasil dan notes tetap NULL",
				body:         ``,
				contentType:  "",
				expectHasCol: false,
			},
			{
				name:         "request JSON tanpa field notes tetap berhasil dan notes tetap NULL",
				body:         `{}`,
				contentType:  "application/json",
				expectHasCol: false,
			},
			{
				name:         "notes null tetap berhasil dan tidak menyimpan string kosong",
				body:         `{"notes":null}`,
				contentType:  "application/json",
				expectHasCol: false,
			},
			{
				name:         "notes string kosong tidak menyimpan string kosong dan tetap NULL",
				body:         `{"notes":""}`,
				contentType:  "application/json",
				expectHasCol: false,
			},
			{
				name:         "notes hanya whitespace tidak menyimpan string kosong dan tetap NULL",
				body:         `{"notes":"   \t\n  "}`,
				contentType:  "application/json",
				expectHasCol: false,
			},
			{
				name:            "notes dengan spasi awal dan akhir di-trim sebelum disimpan",
				body:            `{"notes":"   Lunas tunai di loket 2   "}`,
				contentType:     "application/json",
				expectHasCol:    true,
				expectSavedNote: "Lunas tunai di loket 2",
			},
			{
				name:         "field lama catatan_admin tidak digunakan dan diabaikan",
				body:         `{"catatan_admin":"Pembayaran cash sudah diterima"}`,
				contentType:  "application/json",
				expectHasCol: false,
			},
			{
				name:         "field catatan tidak digunakan dan diabaikan",
				body:         `{"catatan":"Pembayaran cash sudah diterima"}`,
				contentType:  "application/json",
				expectHasCol: false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				st := baseState()
				setupStubConfirmPaymentDB(t, st)

				app := newActorApp(50, "organizer")
				var reader io.Reader
				if tc.body != "" {
					reader = strings.NewReader(tc.body)
				}
				req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", reader)
				if tc.contentType != "" {
					req.Header.Set("Content-Type", tc.contentType)
				}
				resp, _ := app.Test(req)
				bodyBytes, _ := io.ReadAll(resp.Body)

				if resp.StatusCode != fiber.StatusOK {
					t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(bodyBytes))
				}
				if st.paymentUpdateHasOldCol {
					t.Errorf("legacy column catatan_admin must never appear in SQL update (%q)", st.lastPaymentUpdateQuery)
				}
				if st.paymentUpdateHasNotesCol != tc.expectHasCol {
					t.Errorf("paymentUpdateHasNotesCol = %v, expected %v (query=%q)",
						st.paymentUpdateHasNotesCol, tc.expectHasCol, st.lastPaymentUpdateQuery)
				}
				if tc.expectHasCol {
					if st.lastPaymentNotes == nil || *st.lastPaymentNotes != tc.expectSavedNote {
						t.Errorf("lastPaymentNotes = %v, expected %q", st.lastPaymentNotes, tc.expectSavedNote)
					}
				} else if st.lastPaymentNotes != nil {
					t.Errorf("expected lastPaymentNotes to be nil, got %q", *st.lastPaymentNotes)
				}
			})
		}
	})

	t.Run("cancelled and draft events reject offline payment confirmation without issuing tickets or modifying quota", func(t *testing.T) {
		for _, evStatus := range []string{"cancelled", "draft"} {
			t.Run("event_"+evStatus+"_rejected_409", func(t *testing.T) {
				st := baseState()
				st.eventStatus = evStatus
				setupStubConfirmPaymentDB(t, st)

				app := newActorApp(50, "organizer")
				req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", strings.NewReader(`{"notes":"Konfirmasi loket"}`))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				bodyBytes, _ := io.ReadAll(resp.Body)

				if resp.StatusCode != fiber.StatusConflict {
					t.Fatalf("[%s] status = %d, expected 409 Conflict, body = %s", evStatus, resp.StatusCode, string(bodyBytes))
				}
				if st.paymentUpdated != 0 || st.orderUpdated != 0 {
					t.Errorf("[%s] expected paymentUpdated=0 orderUpdated=0, got payment=%d order=%d", evStatus, st.paymentUpdated, st.orderUpdated)
				}
				if st.commitCount != 0 {
					t.Errorf("[%s] expected commitCount=0, got %d", evStatus, st.commitCount)
				}
				if len(st.insertedTickets) != 0 {
					t.Errorf("[%s] expected 0 issued tickets, got %d", evStatus, len(st.insertedTickets))
				}
				if st.terjualUpdated != 0 {
					t.Errorf("[%s] expected terjualUpdated=0, got %d", evStatus, st.terjualUpdated)
				}
				if st.ticketsMap[7].kuota != 10 || st.ticketsMap[7].terjual != 2 || st.ticketsMap[9].kuota != 10 || st.ticketsMap[9].terjual != 3 {
					t.Errorf("[%s] ticket quota/terjual changed unexpectedly: t7=%+v t9=%+v", evStatus, st.ticketsMap[7], st.ticketsMap[9])
				}
			})
		}

		t.Run("active upcoming event succeeds offline confirmation", func(t *testing.T) {
			st := baseState()
			st.eventStatus = "upcoming"
			setupStubConfirmPaymentDB(t, st)

			app := newActorApp(50, "organizer")
			req := httptest.NewRequest(http.MethodPost, "/api/organizer/orders/2/confirm-payment", nil)
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, expected 200 OK, body = %s", resp.StatusCode, string(b))
			}
			if st.orderUpdated != 1 || st.paymentUpdated != 1 || len(st.insertedTickets) != 5 {
				t.Errorf("unexpected confirm state on upcoming event: ord=%d pay=%d tickets=%d", st.orderUpdated, st.paymentUpdated, len(st.insertedTickets))
			}
		})
	})
}

type stubAutoSeatState struct {
	eventTickets  map[int64]models.EventTicket
	venueAreas    map[int64]models.VenueArea
	seatsByArea   map[int64][]models.VenueSeat
	occupiedByET  map[int64][]int64
	pluckQueries  int
	lockedTickets bool
}

type stubAutoSeatDriver struct {
	state *stubAutoSeatState
}

func (d *stubAutoSeatDriver) Open(_ string) (driver.Conn, error) {
	return &stubAutoSeatConn{state: d.state}, nil
}

type stubAutoSeatConn struct {
	state *stubAutoSeatState
}

func (c *stubAutoSeatConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubAutoSeatConn) Close() error { return nil }
func (c *stubAutoSeatConn) Begin() (driver.Tx, error) {
	return &stubOrderTx{state: &stubOrderDBState{}}, nil
}
func (c *stubAutoSeatConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func collectInt64Args(args []driver.NamedValue) []int64 {
	ids := make([]int64, 0, len(args))
	for _, a := range args {
		if id, ok := extractInt64FromDriverValue(a.Value); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *stubAutoSeatConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) {
		if strings.Contains(qLower, "for update") {
			c.state.lockedTickets = true
		}
		var rows [][]driver.Value
		for _, id := range collectInt64Args(args) {
			if et, ok := c.state.eventTickets[id]; ok {
				rows = append(rows, []driver.Value{int64(et.ID), int64(1), int64(1), et.VenueAreaID, int64(100000), int64(100), int64(0)})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		var rows [][]driver.Value
		for _, id := range collectInt64Args(args) {
			if area, ok := c.state.venueAreas[id]; ok {
				rows = append(rows, []driver.Value{area.ID, area.VenueID, area.NamaArea, area.Tipe, int64(area.Kapasitas)})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "tickets"`) {
		c.state.pluckQueries++
		var etID int64
		if ids := collectInt64Args(args); len(ids) > 0 {
			etID = ids[0]
		}
		var rows [][]driver.Value
		for _, sid := range c.state.occupiedByET[etID] {
			rows = append(rows, []driver.Value{sid})
		}
		return &stubGenericRows{cols: []string{"venue_seat_id"}, rows: rows}, nil
	}
	if strings.Contains(qLower, `from "venue_seats"`) {
		var areaID int64
		if ids := collectInt64Args(args); len(ids) > 0 {
			areaID = ids[0]
		}
		var rows [][]driver.Value
		for _, s := range c.state.seatsByArea[areaID] {
			var barisVal driver.Value
			if s.Baris != nil {
				barisVal = *s.Baris
			}
			rows = append(rows, []driver.Value{s.ID, s.VenueAreaID, s.NomorKursi, barisVal})
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_area_id", "nomor_kursi", "baris"},
			rows: rows,
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func TestAllocateAutoSeatsInTx_NaturalSortingAndFallbacks(t *testing.T) {
	t.Run("compareNaturalStrings orders A1 < A2 < A10 < B1", func(t *testing.T) {
		ordered := []string{"A1", "A2", "A10", "B1", "B2", "B10"}
		for i := 0; i < len(ordered)-1; i++ {
			if compareNaturalStrings(ordered[i], ordered[i+1]) >= 0 {
				t.Errorf("expected %q < %q", ordered[i], ordered[i+1])
			}
			if compareNaturalStrings(ordered[i+1], ordered[i]) <= 0 {
				t.Errorf("expected %q > %q", ordered[i+1], ordered[i])
			}
		}
	})

	rowA := "A"
	rowB := "B"
	state := &stubAutoSeatState{
		eventTickets: map[int64]models.EventTicket{
			41: {ID: 41, VenueAreaID: 4},
			51: {ID: 51, VenueAreaID: 5},
			61: {ID: 61, VenueAreaID: 6},
		},
		venueAreas: map[int64]models.VenueArea{
			4: {ID: 4, VenueID: 1, NamaArea: "CAT 1", Tipe: "seating", Kapasitas: 100},
			5: {ID: 5, VenueID: 1, NamaArea: "Festival", Tipe: "standing", Kapasitas: 300},
			6: {ID: 6, VenueID: 1, NamaArea: "VVIP Small", Tipe: "seating", Kapasitas: 2},
		},
		seatsByArea: map[int64][]models.VenueSeat{
			4: {
				{ID: 1, VenueAreaID: 4, NomorKursi: "A1", Baris: &rowA},
				{ID: 2, VenueAreaID: 4, NomorKursi: "A2", Baris: &rowA},
				{ID: 10, VenueAreaID: 4, NomorKursi: "A10", Baris: &rowA},
				{ID: 11, VenueAreaID: 4, NomorKursi: "B1", Baris: &rowB},
				{ID: 12, VenueAreaID: 4, NomorKursi: "A3", Baris: &rowA},
			},
			6: {
				{ID: 61, VenueAreaID: 6, NomorKursi: "V1"},
			},
		},
		// A1 sudah dipakai tiket non-cancelled pada event ticket 41.
		occupiedByET: map[int64][]int64{41: {1}},
	}

	driverName := fmt.Sprintf("stub_autoseat_%d", stubConfirmPaymentDriverCounter.Add(1))
	sql.Register(driverName, &stubAutoSeatDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("open sql.DB: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	gormDB, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB, PreferSimpleProtocol: true}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open gorm.DB: %v", err)
	}

	items := []models.OrderItem{
		{ID: 101, EventTicketID: 41, Quantity: 3}, // seating: A2, A3, A10 (A1 occupied, natural order)
		{ID: 102, EventTicketID: 51, Quantity: 2}, // standing: no seats
		{ID: 103, EventTicketID: 61, Quantity: 2}, // seating with only 1 seat: V1 then nil fallback
	}

	queues, err := allocateAutoSeatsInTx(gormDB, items)
	if err != nil {
		t.Fatalf("allocateAutoSeatsInTx error: %v", err)
	}
	if !state.lockedTickets {
		t.Errorf("expected event_tickets to be locked with FOR UPDATE")
	}
	if got := queues[41]; len(got) != 3 || got[0] != 2 || got[1] != 12 || got[2] != 10 {
		t.Errorf("event ticket 41 queue = %v, expected [2 12 10]", got)
	}
	if got := queues[51]; len(got) != 0 {
		t.Errorf("standing event ticket 51 must have no seats, got %v", got)
	}
	if got := queues[61]; len(got) != 1 || got[0] != 61 {
		t.Errorf("event ticket 61 queue = %v, expected [61]", got)
	}

	built, err := buildTicketsForOrderItemsWithSeats(items, time.Now().UTC(), queues)
	if err != nil {
		t.Fatalf("buildTicketsForOrderItemsWithSeats error: %v", err)
	}
	if len(built) != 7 {
		t.Fatalf("expected 7 built tickets, got %d", len(built))
	}
	expected := []*int64{ptrInt64(2), ptrInt64(12), ptrInt64(10), nil, nil, ptrInt64(61), nil}
	for i, exp := range expected {
		got := built[i].VenueSeatID
		if (exp == nil) != (got == nil) || (exp != nil && *exp != *got) {
			t.Errorf("ticket[%d] venue_seat_id = %v, expected %v", i, derefInt64(got), derefInt64(exp))
		}
	}
}

func ptrInt64(v int64) *int64 { return &v }

func derefInt64(p *int64) interface{} {
	if p == nil {
		return nil
	}
	return *p
}

func TestGetOrganizerOfflineOrders_AuthorizationAndValidation(t *testing.T) {
	originalDB := config.DB
	t.Cleanup(func() { config.DB = originalDB })

	newApp := func(userID int, role string) *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			if userID > 0 {
				c.Locals("userID", userID)
			}
			if role != "" {
				c.Locals("userRole", role)
			}
			return c.Next()
		})
		app.Get("/api/organizer/orders", GetOrganizerOfflineOrders)
		app.Get("/api/organizer/orders/:id", GetOrganizerOfflineOrderByID)
		return app
	}

	t.Run("missing auth session returns 401", func(t *testing.T) {
		app := newApp(0, "")
		for _, path := range []string{"/api/organizer/orders", "/api/organizer/orders/1"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("app.Test error: %v", err)
			}
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("GET %s status = %d, expected 401", path, resp.StatusCode)
			}
		}
	})

	t.Run("customer role rejected with 403", func(t *testing.T) {
		app := newApp(10, "customer")
		for _, path := range []string{"/api/organizer/orders", "/api/organizer/orders/1"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("app.Test error: %v", err)
			}
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("GET %s status = %d, expected 403", path, resp.StatusCode)
			}
		}
	})

	t.Run("invalid list query params return 400", func(t *testing.T) {
		config.DB = nil
		app := newApp(50, "organizer")
		cases := []string{
			"/api/organizer/orders?page=0",
			"/api/organizer/orders?limit=0",
			"/api/organizer/orders?limit=abc",
			"/api/organizer/orders?status=invalid",
			"/api/organizer/orders?event_id=abc",
			"/api/organizer/orders?event_id=0",
		}
		for _, path := range cases {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("app.Test error: %v", err)
			}
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("GET %s status = %d, expected 400", path, resp.StatusCode)
			}
		}
	})

	t.Run("invalid order id param returns 400", func(t *testing.T) {
		app := newApp(50, "organizer")
		for _, path := range []string{
			"/api/organizer/orders/0",
			"/api/organizer/orders/-5",
			"/api/organizer/orders/notanumber",
		} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("app.Test error: %v", err)
			}
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("GET %s status = %d, expected 400", path, resp.StatusCode)
			}
		}
	})

	t.Run("nil DB returns 500", func(t *testing.T) {
		config.DB = nil
		app := newApp(50, "organizer")
		for _, path := range []string{"/api/organizer/orders", "/api/organizer/orders/1"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("app.Test error: %v", err)
			}
			if resp.StatusCode != fiber.StatusInternalServerError {
				t.Errorf("GET %s status = %d, expected 500", path, resp.StatusCode)
			}
		}
	})
}

type stubOrgReadOrderRow struct {
	id           int64
	kodeOrder    string
	userID       *int64
	namaPemesan  string
	emailPemesan string
	noHP         string
	subtotal     int64
	adminFee     int64
	totalHarga   int64
	status       string
	salesChannel string
	createdBy    *int64
	paidAt       *time.Time
	createdAt    time.Time
	updatedAt    time.Time
}

type stubOrgReadOrderItemRow struct {
	id            int64
	orderID       int64
	eventTicketID int64
	namaTiket     string
	harga         int64
	quantity      int
	subtotal      int64
	createdAt     time.Time
}

type stubOrgReadPaymentRow struct {
	id                int64
	orderID           int64
	metodePembayaran  string
	jumlahBayar       int64
	status            string
	paymentType       string
	transactionStatus string
	createdAt         time.Time
}

type stubOrgReadTicketRow struct {
	id          int64
	orderItemID int64
	kodeTiket   string
	qrToken     string
	status      string
	venueSeatID *int64
	issuedAt    *time.Time
}

type stubOrgReadSeatRow struct {
	id          int64
	venueAreaID int64
	nomorKursi  string
	baris       *string
}

type stubOrgReadDBState struct {
	scopedOrganizerIDs []int64
	memberExists       bool
	memberRole         string
	memberStatus       string
	orgStatus          string
	eventID            int64
	eventOrgID         int64
	eventStatus        string
	eventNama          string
	eventTicketID      int64
	venueAreaID        int64
	venueID            int64
	orders             []stubOrgReadOrderRow
	orderItems         []stubOrgReadOrderItemRow
	payments           []stubOrgReadPaymentRow
	tickets            []stubOrgReadTicketRow
	seats              map[int64]stubOrgReadSeatRow
	lastCountQuery     string
	lastListQuery      string
}

type stubOrgReadDriver struct {
	state *stubOrgReadDBState
}

func (d *stubOrgReadDriver) Open(_ string) (driver.Conn, error) {
	return &stubOrgReadConn{state: d.state}, nil
}

type stubOrgReadConn struct {
	state *stubOrgReadDBState
}

func (c *stubOrgReadConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubOrgReadConn) Close() error { return nil }
func (c *stubOrgReadConn) Begin() (driver.Tx, error) {
	return &stubOfflineOrderTx{state: &stubOfflineOrderDBState{}}, nil
}
func (c *stubOrgReadConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func (c *stubOrgReadConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "organizer_members"`) || strings.Contains(qLower, "from organizer_members") {
		selectPart := strings.SplitN(qLower, "from", 2)[0]
		if !strings.Contains(selectPart, "role") && strings.Contains(qLower, "join organizers") {
			rows := make([][]driver.Value, 0, len(c.state.scopedOrganizerIDs))
			for _, oid := range c.state.scopedOrganizerIDs {
				rows = append(rows, []driver.Value{oid})
			}
			return &stubGenericRows{cols: []string{"organizer_id"}, rows: rows}, nil
		}
		if !c.state.memberExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "organizer_id", "user_id", "role", "status"},
			rows: [][]driver.Value{{int64(1), c.state.eventOrgID, int64(50), c.state.memberRole, c.state.memberStatus}},
		}, nil
	}
	if strings.Contains(qLower, `from "organizers"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama_organizer", "status"},
			rows: [][]driver.Value{{c.state.eventOrgID, "FastTix Org", c.state.orgStatus}},
		}, nil
	}
	if strings.Contains(qLower, `from "events"`) {
		if c.state.eventID == 0 {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		idArgs := args
		if strings.Contains(qLower, "limit") && len(args) >= 2 {
			idArgs = args[:len(args)-1]
		}
		matched := len(idArgs) == 0
		for _, a := range idArgs {
			if id, ok := extractInt64FromDriverValue(a.Value); ok && id == c.state.eventID {
				matched = true
				break
			}
		}
		if !matched {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		evStatus := c.state.eventStatus
		if evStatus == "" {
			evStatus = "ongoing"
		}
		return &stubGenericRows{
			cols: []string{"id", "organizer_id", "nama_konser", "foto", "tanggal_mulai", "tanggal_selesai", "status", "penjualan_dibuka", "venue_id"},
			rows: [][]driver.Value{{c.state.eventID, c.state.eventOrgID, c.state.eventNama, "", time.Now().UTC(), nil, evStatus, true, c.state.venueID}},
		}, nil
	}
	if strings.Contains(qLower, `from "venues"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama", "kota"},
			rows: [][]driver.Value{{c.state.venueID, "Indonesia Arena", "Jakarta"}},
		}, nil
	}
	if strings.Contains(qLower, `from "venue_areas"`) {
		return &stubGenericRows{
			cols: []string{"id", "venue_id", "nama_area", "tipe", "kapasitas", "created_at"},
			rows: [][]driver.Value{{c.state.venueAreaID, c.state.venueID, "CAT 1", "seating", int64(500), time.Now().UTC()}},
		}, nil
	}
	if strings.Contains(qLower, `from "ticket_categories"`) {
		return &stubGenericRows{
			cols: []string{"id", "nama_kategori", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(1), "Regular", time.Now().UTC(), time.Now().UTC()}},
		}, nil
	}
	if strings.Contains(qLower, `from "event_tickets"`) {
		etID := c.state.eventTicketID
		if etID == 0 {
			etID = 7
		}
		return &stubGenericRows{
			cols: []string{"id", "event_id", "kategori_id", "venue_area_id", "harga", "kuota", "terjual", "created_at", "updated_at"},
			rows: [][]driver.Value{{etID, c.state.eventID, int64(1), c.state.venueAreaID, int64(250000), int64(100), int64(2), time.Now().UTC(), time.Now().UTC()}},
		}, nil
	}
	if strings.Contains(qLower, `from "orders"`) {
		if strings.Contains(qLower, "count(") {
			c.state.lastCountQuery = query
			var cnt int64
			for _, o := range c.state.orders {
				if strings.EqualFold(strings.TrimSpace(o.salesChannel), "offline") {
					cnt++
				}
			}
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{cnt}}}, nil
		}
		c.state.lastListQuery = query
		var filterOrderID *int64
		if strings.Contains(qLower, "where id =") && len(args) >= 1 {
			if oid, ok := extractInt64FromDriverValue(args[0].Value); ok {
				filterOrderID = &oid
			}
		}
		var rows [][]driver.Value
		for _, o := range c.state.orders {
			if !strings.EqualFold(strings.TrimSpace(o.salesChannel), "offline") {
				continue
			}
			if filterOrderID != nil && o.id != *filterOrderID {
				continue
			}
			var uidVal, paidVal, cbVal driver.Value
			if o.userID != nil {
				uidVal = *o.userID
			}
			if o.paidAt != nil {
				paidVal = *o.paidAt
			}
			if o.createdBy != nil {
				cbVal = *o.createdBy
			}
			rows = append(rows, []driver.Value{
				o.id, o.kodeOrder, uidVal, o.namaPemesan, o.emailPemesan, o.noHP,
				o.subtotal, o.adminFee, o.totalHarga, o.status, o.salesChannel, cbVal, nil, paidVal, o.createdAt, o.updatedAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "kode_order", "user_id", "nama_pemesan", "email_pemesan", "no_hp", "subtotal", "admin_fee", "total_harga", "status", "sales_channel", "created_by", "expired_at", "paid_at", "created_at", "updated_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "order_items"`) {
		orderIDs := make(map[int64]bool)
		for _, id := range collectInt64Args(args) {
			orderIDs[id] = true
		}
		var rows [][]driver.Value
		for _, it := range c.state.orderItems {
			if len(orderIDs) > 0 && !orderIDs[it.orderID] {
				continue
			}
			rows = append(rows, []driver.Value{
				it.id, it.orderID, it.eventTicketID, it.namaTiket, it.harga, it.quantity, it.subtotal, it.createdAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "event_ticket_id", "nama_tiket", "harga", "quantity", "subtotal", "created_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "payments"`) {
		orderIDs := make(map[int64]bool)
		for _, id := range collectInt64Args(args) {
			orderIDs[id] = true
		}
		var rows [][]driver.Value
		for _, p := range c.state.payments {
			if len(orderIDs) > 0 && !orderIDs[p.orderID] {
				continue
			}
			var payTypeVal, trxStatusVal driver.Value
			if p.paymentType != "" {
				payTypeVal = p.paymentType
			}
			if p.transactionStatus != "" {
				trxStatusVal = p.transactionStatus
			}
			rows = append(rows, []driver.Value{
				p.id, p.orderID, p.metodePembayaran, p.jumlahBayar, p.status,
				payTypeVal, trxStatusVal, p.createdAt,
			})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_id", "metode_pembayaran", "jumlah_bayar", "status", "payment_type", "transaction_status", "created_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "tickets"`) {
		itemIDs := make(map[int64]bool)
		for _, id := range collectInt64Args(args) {
			itemIDs[id] = true
		}
		var rows [][]driver.Value
		for _, tk := range c.state.tickets {
			if len(itemIDs) > 0 && !itemIDs[tk.orderItemID] {
				continue
			}
			var seatVal, issuedVal driver.Value
			if tk.venueSeatID != nil {
				seatVal = *tk.venueSeatID
			}
			if tk.issuedAt != nil {
				issuedVal = *tk.issuedAt
			}
			rows = append(rows, []driver.Value{tk.id, tk.orderItemID, tk.kodeTiket, tk.qrToken, tk.status, seatVal, issuedVal, nil})
		}
		return &stubGenericRows{
			cols: []string{"id", "order_item_id", "kode_tiket", "qr_token", "status", "venue_seat_id", "issued_at", "used_at"},
			rows: rows,
		}, nil
	}
	if strings.Contains(qLower, `from "venue_seats"`) {
		var rows [][]driver.Value
		for _, id := range collectInt64Args(args) {
			if seat, ok := c.state.seats[id]; ok {
				var barisVal driver.Value
				if seat.baris != nil {
					barisVal = *seat.baris
				}
				rows = append(rows, []driver.Value{seat.id, seat.venueAreaID, seat.nomorKursi, barisVal})
			}
		}
		return &stubGenericRows{
			cols: []string{"id", "venue_area_id", "nomor_kursi", "baris"},
			rows: rows,
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

var stubOrgReadSeq int64

func setupStubOrgReadDB(t *testing.T, state *stubOrgReadDBState) {
	t.Helper()
	originalDB := config.DB
	t.Cleanup(func() { config.DB = originalDB })

	stubOrgReadSeq++
	driverName := fmt.Sprintf("stub_org_read_pg_%d", stubOrgReadSeq)
	sql.Register(driverName, &stubOrgReadDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("failed opening stub sql DB: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed opening gorm DB: %v", err)
	}
	config.DB = gdb
}

func TestGetOrganizerOfflineOrdersAndDetail_WithStubDB(t *testing.T) {
	now := time.Now().UTC()
	rowA := "A"
	baseState := func() *stubOrgReadDBState {
		return &stubOrgReadDBState{
			scopedOrganizerIDs: []int64{5},
			memberExists:       true,
			memberRole:         "ticketing",
			memberStatus:       "active",
			orgStatus:          "active",
			eventID:            7,
			eventOrgID:         5,
			eventStatus:        "ongoing",
			eventNama:          "Konser Offline FastTix",
			eventTicketID:      7,
			venueAreaID:        4,
			venueID:            10,
			orders: []stubOrgReadOrderRow{
				{
					id:           2,
					kodeOrder:    "FTX-OFF-002",
					namaPemesan:  "Andi Wijaya",
					emailPemesan: "andi@example.com",
					noHP:         "081234567890",
					subtotal:     500000,
					adminFee:     25000,
					totalHarga:   525000,
					status:       "paid",
					salesChannel: "offline",
					createdBy:    ptrInt64(50),
					paidAt:       &now,
					createdAt:    now,
					updatedAt:    now,
				},
			},
			orderItems: []stubOrgReadOrderItemRow{
				{
					id:            21,
					orderID:       2,
					eventTicketID: 7,
					namaTiket:     "Regular - CAT 1",
					harga:         250000,
					quantity:      2,
					subtotal:      500000,
					createdAt:     now,
				},
			},
			payments: []stubOrgReadPaymentRow{
				{
					id:               31,
					orderID:          2,
					metodePembayaran: "cash",
					jumlahBayar:      525000,
					status:           "verified",
					createdAt:        now,
				},
			},
			tickets: []stubOrgReadTicketRow{
				{
					id:          401,
					orderItemID: 21,
					kodeTiket:   "TIX-OFF-1",
					qrToken:     "11111111-1111-4111-8111-111111111111",
					status:      "valid",
					venueSeatID: ptrInt64(88),
					issuedAt:    &now,
				},
			},
			seats: map[int64]stubOrgReadSeatRow{
				88: {id: 88, venueAreaID: 4, nomorKursi: "A1", baris: &rowA},
			},
		}
	}

	newApp := func(userID int, role string) *fiber.App {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", userID)
			c.Locals("userRole", role)
			return c.Next()
		})
		app.Get("/api/organizer/orders", GetOrganizerOfflineOrders)
		app.Get("/api/organizer/orders/:id", GetOrganizerOfflineOrderByID)
		return app
	}

	t.Run("organizer without qualifying membership receives empty offline orders list", func(t *testing.T) {
		st := baseState()
		st.scopedOrganizerIDs = nil
		setupStubOrgReadDB(t, st)

		app := newApp(50, "organizer")
		req := httptest.NewRequest(http.MethodGet, "/api/organizer/orders", nil)
		resp, _ := app.Test(req)
		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(bodyBytes))
		}
		var out struct {
			Data       []interface{} `json:"data"`
			Pagination struct {
				Total int64 `json:"total"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(bodyBytes, &out); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if len(out.Data) != 0 || out.Pagination.Total != 0 {
			t.Errorf("expected empty list & total 0, got len=%d total=%d", len(out.Data), out.Pagination.Total)
		}
	})

	t.Run("organizer lists scoped offline orders with summary fields", func(t *testing.T) {
		st := baseState()
		setupStubOrgReadDB(t, st)

		app := newApp(50, "organizer")
		req := httptest.NewRequest(http.MethodGet, "/api/organizer/orders?status=paid&q=andi", nil)
		resp, _ := app.Test(req)
		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(bodyBytes))
		}
		if !strings.Contains(strings.ToLower(st.lastCountQuery), "sales_channel") {
			t.Errorf("expected sales_channel filter in count query, got %q", st.lastCountQuery)
		}
		var out struct {
			Data []struct {
				ID         int64  `json:"id"`
				KodeOrder  string `json:"kode_order"`
				TotalHarga int64  `json:"total_harga"`
				Status     string `json:"status"`
				Payment    *struct {
					MetodePembayaran string `json:"metode_pembayaran"`
					Status           string `json:"status"`
				} `json:"payment"`
			} `json:"data"`
		}
		if err := json.Unmarshal(bodyBytes, &out); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if len(out.Data) != 1 || out.Data[0].KodeOrder != "FTX-OFF-002" || out.Data[0].TotalHarga != 525000 {
			t.Fatalf("unexpected order list payload: %s", string(bodyBytes))
		}
		if out.Data[0].Payment == nil || out.Data[0].Payment.MetodePembayaran != "cash" || out.Data[0].Payment.Status != "verified" {
			t.Errorf("expected verified cash payment in summary, got %+v", out.Data[0].Payment)
		}
	})

	t.Run("organizer filtering by foreign event_id is forbidden 403", func(t *testing.T) {
		st := baseState()
		st.memberExists = false
		setupStubOrgReadDB(t, st)

		app := newApp(50, "organizer")
		req := httptest.NewRequest(http.MethodGet, "/api/organizer/orders?event_id=7", nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusForbidden {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, expected 403, body = %s", resp.StatusCode, string(b))
		}
	})

	t.Run("detail returns 404 for missing or online order", func(t *testing.T) {
		st := baseState()
		st.orders[0].salesChannel = "online"
		setupStubOrgReadDB(t, st)

		app := newApp(50, "organizer")
		req := httptest.NewRequest(http.MethodGet, "/api/organizer/orders/2", nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusNotFound {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, expected 404, body = %s", resp.StatusCode, string(b))
		}
	})

	t.Run("finance role rejected 403 on offline order detail", func(t *testing.T) {
		st := baseState()
		st.memberRole = "finance"
		setupStubOrgReadDB(t, st)

		app := newApp(50, "organizer")
		req := httptest.NewRequest(http.MethodGet, "/api/organizer/orders/2", nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusForbidden {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, expected 403, body = %s", resp.StatusCode, string(b))
		}
	})

	t.Run("paid offline order detail returns issued QR tickets and seat assignment for ticketing/admin", func(t *testing.T) {
		for _, actor := range []struct {
			id   int
			role string
		}{
			{id: 50, role: "organizer"},
			{id: 1, role: "admin"},
		} {
			st := baseState()
			setupStubOrgReadDB(t, st)

			app := newApp(actor.id, actor.role)
			req := httptest.NewRequest(http.MethodGet, "/api/organizer/orders/2", nil)
			resp, _ := app.Test(req)
			bodyBytes, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != fiber.StatusOK {
				t.Fatalf("[%s] status = %d, expected 200, body = %s", actor.role, resp.StatusCode, string(bodyBytes))
			}
			var out struct {
				Data struct {
					ID      int64  `json:"id"`
					Status  string `json:"status"`
					Tickets []struct {
						KodeTiket  string `json:"kode_tiket"`
						QRToken    string `json:"qr_token"`
						NamaTiket  string `json:"nama_tiket"`
						NomorKursi string `json:"nomor_kursi"`
						BarisKursi string `json:"baris_kursi"`
						TipeArea   string `json:"tipe_area"`
					} `json:"tickets"`
				} `json:"data"`
			}
			if err := json.Unmarshal(bodyBytes, &out); err != nil {
				t.Fatalf("[%s] unmarshal error: %v", actor.role, err)
			}
			if len(out.Data.Tickets) != 1 || out.Data.Tickets[0].KodeTiket != "TIX-OFF-1" || out.Data.Tickets[0].NomorKursi != "A1" || out.Data.Tickets[0].BarisKursi != "A" || out.Data.Tickets[0].TipeArea != "seating" || out.Data.Tickets[0].NamaTiket != "Regular - CAT 1" {
				t.Errorf("[%s] unexpected detail tickets: %s", actor.role, string(bodyBytes))
			}
		}
	})

	t.Run("pending offline order detail returns empty tickets list", func(t *testing.T) {
		st := baseState()
		st.orders[0].status = "pending"
		st.orders[0].paidAt = nil
		st.payments[0].status = "pending"
		setupStubOrgReadDB(t, st)

		app := newApp(50, "organizer")
		req := httptest.NewRequest(http.MethodGet, "/api/organizer/orders/2", nil)
		resp, _ := app.Test(req)
		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(bodyBytes))
		}
		var out struct {
			Data struct {
				Status  string        `json:"status"`
				Tickets []interface{} `json:"tickets"`
			} `json:"data"`
		}
		if err := json.Unmarshal(bodyBytes, &out); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if out.Data.Status != "pending" || len(out.Data.Tickets) != 0 {
			t.Errorf("expected pending status and 0 tickets, got %s", string(bodyBytes))
		}
	})
}
