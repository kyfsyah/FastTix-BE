package controllers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type mockEventUserRow struct {
	ID     int64
	Nama   string
	Email  string
	NoHP   string
	RoleID int64
	Role   string
}

type mockEventAuthDBState struct {
	user       *mockEventUserRow
	queryErr   error
	queryCount atomic.Int64
}

var eventMockDriverCounter atomic.Int64

type mockEventAuthDriver struct {
	state *mockEventAuthDBState
}

func (d *mockEventAuthDriver) Open(name string) (driver.Conn, error) {
	return &mockEventAuthConn{state: d.state}, nil
}

type mockEventAuthConn struct {
	state *mockEventAuthDBState
}

func (c *mockEventAuthConn) Prepare(query string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *mockEventAuthConn) Close() error              { return nil }
func (c *mockEventAuthConn) Begin() (driver.Tx, error) { return nil, errors.New("not implemented") }

func (c *mockEventAuthConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &mockEventStringRows{cols: []string{"version"}, val: "PostgreSQL 15.0"}, nil
	}

	c.state.queryCount.Add(1)
	if c.state.queryErr != nil {
		return nil, c.state.queryErr
	}
	return &mockEventUserRows{user: c.state.user}, nil
}

type mockEventStringRows struct {
	cols []string
	val  string
	done bool
}

func (r *mockEventStringRows) Columns() []string { return r.cols }
func (r *mockEventStringRows) Close() error      { return nil }
func (r *mockEventStringRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

type mockEventUserRows struct {
	user *mockEventUserRow
	done bool
}

func (r *mockEventUserRows) Columns() []string {
	return []string{"id", "nama", "email", "no_hp", "role_id", "role"}
}
func (r *mockEventUserRows) Close() error { return nil }
func (r *mockEventUserRows) Next(dest []driver.Value) error {
	if r.done || r.user == nil {
		return io.EOF
	}
	r.done = true
	dest[0] = r.user.ID
	dest[1] = r.user.Nama
	dest[2] = r.user.Email
	dest[3] = r.user.NoHP
	dest[4] = r.user.RoleID
	dest[5] = r.user.Role
	return nil
}

func setupMockEventAuthDB(t *testing.T, state *mockEventAuthDBState) {
	t.Helper()
	driverName := fmt.Sprintf("mock_event_auth_pg_%d", eventMockDriverCounter.Add(1))
	sql.Register(driverName, &mockEventAuthDriver{state: state})

	sqlDB, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("failed to open mock sql.DB: %v", err)
	}

	gormDB, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("failed to open mock gorm.DB: %v", err)
	}

	prevDB := config.DB
	config.DB = gormDB
	t.Cleanup(func() {
		config.DB = prevDB
		_ = sqlDB.Close()
	})
}

func TestTryGetAuthUser_Security(t *testing.T) {
	secret := "test-secret-key-for-jwt-testing-123456"
	t.Setenv("JWT_SECRET", secret)

	signHS256 := func(claims jwt.MapClaims) string {
		tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		s, err := tok.SignedString([]byte(secret))
		if err != nil {
			t.Fatalf("failed to sign token: %v", err)
		}
		return s
	}

	runTryGetAuthUser := func(authHeader string) (int, string) {
		var gotID int
		var gotRole string
		app := fiber.New()
		app.Get("/events", func(c *fiber.Ctx) error {
			gotID, gotRole = tryGetAuthUser(c)
			return c.SendStatus(fiber.StatusOK)
		})
		req := httptest.NewRequest("GET", "/events", nil)
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		_, err := app.Test(req)
		if err != nil {
			t.Fatalf("app.Test error: %v", err)
		}
		return gotID, gotRole
	}

	t.Run("Public visitor without Authorization does not query DB", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockEventAuthDB(t, state)

		id, role := runTryGetAuthUser("")
		if id != 0 || role != "" {
			t.Errorf("expected (0, ''), got (%d, %q)", id, role)
		}
		if state.queryCount.Load() != 0 {
			t.Errorf("expected 0 DB queries for public visitor, got %d", state.queryCount.Load())
		}
	})

	t.Run("Expired token returns (0, '')", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockEventAuthDB(t, state)

		tok := signHS256(jwt.MapClaims{
			"user_id":    1,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(-10 * time.Minute).Unix(),
		})
		id, role := runTryGetAuthUser("Bearer " + tok)
		if id != 0 || role != "" {
			t.Errorf("expected (0, '') for expired token, got (%d, %q)", id, role)
		}
	})

	t.Run("Token without exp returns (0, '')", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockEventAuthDB(t, state)

		tok := signHS256(jwt.MapClaims{
			"user_id":    1,
			"role":       "admin",
			"token_type": "access",
		})
		id, role := runTryGetAuthUser("Bearer " + tok)
		if id != 0 || role != "" {
			t.Errorf("expected (0, '') for token without exp, got (%d, %q)", id, role)
		}
	})

	t.Run("Non-HS256 algorithm rejected", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockEventAuthDB(t, state)

		noneTok := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
			"user_id":    1,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		noneStr, _ := noneTok.SignedString(jwt.UnsafeAllowNoneSignatureType)
		if id, role := runTryGetAuthUser("Bearer " + noneStr); id != 0 || role != "" {
			t.Errorf("expected (0, '') for alg=none, got (%d, %q)", id, role)
		}

		hs384Tok := jwt.NewWithClaims(jwt.SigningMethodHS384, jwt.MapClaims{
			"user_id":    1,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		hs384Str, _ := hs384Tok.SignedString([]byte(secret))
		if id, role := runTryGetAuthUser("Bearer " + hs384Str); id != 0 || role != "" {
			t.Errorf("expected (0, '') for alg=HS384, got (%d, %q)", id, role)
		}
	})

	t.Run("Wrong signature returns (0, '')", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockEventAuthDB(t, state)

		wrongTok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"user_id":    1,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		wrongStr, _ := wrongTok.SignedString([]byte("completely-wrong-secret-key-987654"))
		id, role := runTryGetAuthUser("Bearer " + wrongStr)
		if id != 0 || role != "" {
			t.Errorf("expected (0, '') for wrong signature, got (%d, %q)", id, role)
		}
	})

	t.Run("Refresh token used as access token returns (0, '')", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockEventAuthDB(t, state)

		tok := signHS256(jwt.MapClaims{
			"user_id":    1,
			"role":       "admin",
			"token_type": "refresh",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		id, role := runTryGetAuthUser("Bearer " + tok)
		if id != 0 || role != "" {
			t.Errorf("expected (0, '') for refresh token, got (%d, %q)", id, role)
		}
	})

	t.Run("Invalid user_id with admin role claim returns (0, '')", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockEventAuthDB(t, state)

		cases := []jwt.MapClaims{
			{"user_id": 0, "role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
			{"user_id": -1, "role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
			{"user_id": "invalid", "role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
			{"role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
		}
		for i, cl := range cases {
			tok := signHS256(cl)
			id, role := runTryGetAuthUser("Bearer " + tok)
			if id != 0 || role != "" {
				t.Errorf("case %d: expected (0, '') for invalid user_id, got (%d, %q)", i, id, role)
			}
		}
	})

	t.Run("User not found in DB returns (0, '')", func(t *testing.T) {
		state := &mockEventAuthDBState{user: nil}
		setupMockEventAuthDB(t, state)

		tok := signHS256(jwt.MapClaims{
			"user_id":    404,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		id, role := runTryGetAuthUser("Bearer " + tok)
		if id != 0 || role != "" {
			t.Errorf("expected (0, '') when user not found in DB, got (%d, %q)", id, role)
		}
	})

	t.Run("Role changed in DB overrides JWT claim", func(t *testing.T) {
		state := &mockEventAuthDBState{
			user: &mockEventUserRow{ID: 12, Nama: "Demoted", Email: "demoted@fasttix.id", RoleID: 3, Role: "customer"},
		}
		setupMockEventAuthDB(t, state)

		tok := signHS256(jwt.MapClaims{
			"user_id":    12,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		id, role := runTryGetAuthUser("Bearer " + tok)
		if id != 12 || role != "customer" {
			t.Errorf("expected (12, 'customer') from DB, got (%d, %q)", id, role)
		}
	})
}

func TestGetAuthUser_NoJWTClaimsFallback(t *testing.T) {
	var gotID int
	var gotRole string

	app := fiber.New()
	app.Get("/test", func(c *fiber.Ctx) error {
		// Simulasikan hanya claims JWT di locals tanpa userID/userRole terverifikasi
		c.Locals("user", jwt.MapClaims{
			"user_id": 99,
			"role":    "admin",
		})
		gotID, gotRole = getAuthUser(c)
		return c.SendStatus(fiber.StatusOK)
	})

	req := httptest.NewRequest("GET", "/test", nil)
	if _, err := app.Test(req); err != nil {
		t.Fatalf("app.Test error: %v", err)
	}

	if gotID != 0 || gotRole != "" {
		t.Errorf("getAuthUser must not fall back to JWT claims; got (%d, %q)", gotID, gotRole)
	}
}

func TestGetOrganizerEvents_AuthorizationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Missing Authorization rejected 401 by Protected", func(t *testing.T) {
		app := fiber.New()
		app.Get("/api/organizer/events", middleware.Protected, middleware.AdminOrOrganizer, GetOrganizerEvents)

		req := httptest.NewRequest("GET", "/api/organizer/events", nil)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("expected 401, got %d", resp.StatusCode)
		}
	})

	t.Run("Direct handler without auth locals returns 401", func(t *testing.T) {
		app := fiber.New()
		app.Get("/api/organizer/events", GetOrganizerEvents)

		req := httptest.NewRequest("GET", "/api/organizer/events", nil)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("expected 401, got %d", resp.StatusCode)
		}
	})

	t.Run("Direct handler with customer role returns 403", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Get("/api/organizer/events", GetOrganizerEvents)

		req := httptest.NewRequest("GET", "/api/organizer/events", nil)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("expected 403, got %d", resp.StatusCode)
		}
	})

	t.Run("AdminOrOrganizer middleware checks and DB nil guard", func(t *testing.T) {
		cases := []struct {
			name         string
			role         string
			expectedCode int
		}{
			{"Customer forbidden 403", "customer", fiber.StatusForbidden},
			{"Admin passes middleware and hits DB nil guard 500", "admin", fiber.StatusInternalServerError},
			{"Superadmin passes middleware and hits DB nil guard 500", "superadmin", fiber.StatusInternalServerError},
			{"Organizer passes middleware and hits DB nil guard 500", "organizer", fiber.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userID", 1)
					c.Locals("userRole", tc.role)
					return c.Next()
				})
				app.Get("/api/organizer/events", middleware.AdminOrOrganizer, GetOrganizerEvents)

				req := httptest.NewRequest("GET", "/api/organizer/events", nil)
				resp, err := app.Test(req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}
