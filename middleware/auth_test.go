package middleware

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fasttix-backend/config"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestIsGlobalAdmin(t *testing.T) {
	tests := []struct {
		role     string
		expected bool
	}{
		{"admin", true},
		{"Admin", true},
		{"ADMIN", true},
		{"superadmin", true},
		{"SuperAdmin", true},
		{"SUPERADMIN", true},
		{"super_admin", false}, // Bukan alias resmi
		{"SUPER_ADMIN", false},
		{"organizer", false},
		{"customer", false},
		{"user", false},
		{"", false},
		{"   ", false},
	}

	for _, tc := range tests {
		t.Run(tc.role, func(t *testing.T) {
			got := IsGlobalAdmin(tc.role)
			if got != tc.expected {
				t.Errorf("IsGlobalAdmin(%q) = %v, expected %v", tc.role, got, tc.expected)
			}
		})
	}
}

func TestExtractUserIDFromClaims(t *testing.T) {
	tests := []struct {
		name       string
		claims     jwt.MapClaims
		expectedID int
		expectedOK bool
	}{
		{"float64 valid", jwt.MapClaims{"user_id": float64(10)}, 10, true},
		{"float64 zero", jwt.MapClaims{"user_id": float64(0)}, 0, false},
		{"float64 negative", jwt.MapClaims{"user_id": float64(-5)}, 0, false},
		{"float64 non-integer", jwt.MapClaims{"user_id": float64(10.5)}, 0, false},
		{"float64 overflow", jwt.MapClaims{"user_id": float64(1e30)}, 0, false},
		{"float64 max int64 boundary overflow", jwt.MapClaims{"user_id": float64(uint64(1) << 63)}, 0, false},
		{"float64 +Inf", jwt.MapClaims{"user_id": math.Inf(1)}, 0, false},
		{"float64 NaN", jwt.MapClaims{"user_id": math.NaN()}, 0, false},
		{"int valid", jwt.MapClaims{"user_id": 20}, 20, true},
		{"int zero", jwt.MapClaims{"user_id": 0}, 0, false},
		{"int negative", jwt.MapClaims{"user_id": -20}, 0, false},
		{"int64 valid", jwt.MapClaims{"user_id": int64(30)}, 30, true},
		{"int64 zero", jwt.MapClaims{"user_id": int64(0)}, 0, false},
		{"int64 negative", jwt.MapClaims{"user_id": int64(-30)}, 0, false},
		{"string valid", jwt.MapClaims{"user_id": "40"}, 40, true},
		{"string zero", jwt.MapClaims{"user_id": "0"}, 0, false},
		{"string negative", jwt.MapClaims{"user_id": "-40"}, 0, false},
		{"string invalid", jwt.MapClaims{"user_id": "abc"}, 0, false},
		{"string overflow", jwt.MapClaims{"user_id": "99999999999999999999999999999"}, 0, false},
		{"nil", jwt.MapClaims{"user_id": nil}, 0, false},
		{"missing", jwt.MapClaims{}, 0, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, ok := ExtractUserIDFromClaims(tc.claims)
			if ok != tc.expectedOK || id != tc.expectedID {
				t.Errorf("[%s] ExtractUserIDFromClaims() = (%d, %v), expected (%d, %v)",
					tc.name, id, ok, tc.expectedID, tc.expectedOK)
			}
		})
	}
}

func TestAdminOnlyMiddleware(t *testing.T) {
	tests := []struct {
		name         string
		setupContext func(c *fiber.Ctx)
		expectedCode int
	}{
		{
			name: "Admin role passes",
			setupContext: func(c *fiber.Ctx) {
				c.Locals("userRole", "admin")
			},
			expectedCode: fiber.StatusOK,
		},
		{
			name: "Superadmin role passes",
			setupContext: func(c *fiber.Ctx) {
				c.Locals("userRole", "superadmin")
			},
			expectedCode: fiber.StatusOK,
		},
		{
			name: "Customer role forbidden",
			setupContext: func(c *fiber.Ctx) {
				c.Locals("userRole", "customer")
			},
			expectedCode: fiber.StatusForbidden,
		},
		{
			name: "Organizer role forbidden from AdminOnly",
			setupContext: func(c *fiber.Ctx) {
				c.Locals("userRole", "organizer")
			},
			expectedCode: fiber.StatusForbidden,
		},
		{
			name: "super_admin role rejected because it is not official",
			setupContext: func(c *fiber.Ctx) {
				c.Locals("userRole", "super_admin")
			},
			expectedCode: fiber.StatusForbidden,
		},
		{
			name:         "No auth context unauthorized",
			setupContext: func(c *fiber.Ctx) {},
			expectedCode: fiber.StatusUnauthorized,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			subApp := fiber.New()
			subApp.Use(func(c *fiber.Ctx) error {
				tc.setupContext(c)
				return c.Next()
			})
			subApp.Get("/test", AdminOnly, func(c *fiber.Ctx) error {
				return c.SendStatus(fiber.StatusOK)
			})

			req := httptest.NewRequest("GET", "/test", nil)
			resp, err := subApp.Test(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != tc.expectedCode {
				t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
			}
		})
	}
}

func TestAdminOrOrganizerMiddleware(t *testing.T) {
	tests := []struct {
		name         string
		role         string
		hasContext   bool
		expectedCode int
	}{
		{"Admin passes", "admin", true, fiber.StatusOK},
		{"Superadmin passes", "superadmin", true, fiber.StatusOK},
		{"Organizer passes", "organizer", true, fiber.StatusOK},
		{"Customer forbidden", "customer", true, fiber.StatusForbidden},
		{"Random role forbidden", "random_role", true, fiber.StatusForbidden},
		{"super_admin alias forbidden", "super_admin", true, fiber.StatusForbidden},
		{"No auth context unauthorized", "", false, fiber.StatusUnauthorized},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				if tc.hasContext {
					c.Locals("userRole", tc.role)
				}
				return c.Next()
			})
			app.Get("/test", AdminOrOrganizer, func(c *fiber.Ctx) error {
				return c.SendStatus(fiber.StatusOK)
			})

			req := httptest.NewRequest("GET", "/test", nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != tc.expectedCode {
				t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
			}
		})
	}
}

func TestProtectedMiddleware_EdgeCases(t *testing.T) {
	secret := "test-secret-key-for-jwt-testing-123456"
	t.Setenv("JWT_SECRET", secret)

	app := fiber.New()
	app.Get("/protected", Protected, func(c *fiber.Ctx) error {
		return c.SendStatus(fiber.StatusOK)
	})

	// 1. Missing Authorization header -> 401
	req := httptest.NewRequest("GET", "/protected", nil)
	resp, _ := app.Test(req)
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("expected 401 for missing token, got %d", resp.StatusCode)
	}

	// 2. Invalid Authorization format -> 401
	invalidAuthHeaders := []string{
		"InvalidHeaderFormat",
		"Basic some-token",
		"Bearer   ",
		"Bearer token extra",
	}
	for _, header := range invalidAuthHeaders {
		req = httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", header)
		resp, _ = app.Test(req)
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("expected 401 for invalid format %q, got %d", header, resp.StatusCode)
		}
	}

	// 3. Token malformed -> 401
	req = httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("Authorization", "Bearer not.a.valid.jwt.token")
	resp, _ = app.Test(req)
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("expected 401 for malformed token, got %d", resp.StatusCode)
	}

	// 4. Token expired -> 401
	expiredToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    1,
		"token_type": "access",
		"exp":        time.Now().Add(-1 * time.Hour).Unix(),
	})
	expiredStr, _ := expiredToken.SignedString([]byte(secret))
	req = httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+expiredStr)
	resp, _ = app.Test(req)
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("expected 401 for expired token, got %d", resp.StatusCode)
	}

	// 5. Token without exp claim -> 401
	noExpToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    1,
		"token_type": "access",
	})
	noExpStr, _ := noExpToken.SignedString([]byte(secret))
	req = httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+noExpStr)
	resp, _ = app.Test(req)
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("expected 401 for token without exp claim, got %d", resp.StatusCode)
	}

	// 6. Refresh token used on protected route -> 401
	refreshToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    1,
		"token_type": "refresh",
		"exp":        time.Now().Add(time.Hour).Unix(),
	})
	refreshStr, _ := refreshToken.SignedString([]byte(secret))
	req = httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+refreshStr)
	resp, _ = app.Test(req)
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("expected 401 for refresh token on protected route, got %d", resp.StatusCode)
	}

	// 7. Non-HS256 algorithm (None / RS256 signing attempt) -> 401
	noneToken := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"user_id":    1,
		"token_type": "access",
		"exp":        time.Now().Add(time.Hour).Unix(),
	})
	noneStr, _ := noneToken.SignedString(jwt.UnsafeAllowNoneSignatureType)
	req = httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+noneStr)
	resp, _ = app.Test(req)
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("expected 401 for non-HS256 token, got %d", resp.StatusCode)
	}

	// 8. HS256 token signed with wrong secret -> 401
	wrongSecretToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    1,
		"token_type": "access",
		"exp":        time.Now().Add(time.Hour).Unix(),
	})
	wrongSecretStr, _ := wrongSecretToken.SignedString([]byte("wrong-secret-key-for-jwt-testing-999999"))
	req = httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+wrongSecretStr)
	resp, _ = app.Test(req)
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("expected 401 for HS256 token with wrong secret, got %d", resp.StatusCode)
	}

	// 8. Database is nil when verifying user -> 500
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	validToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    1,
		"token_type": "access",
		"exp":        time.Now().Add(time.Hour).Unix(),
	})
	validStr, _ := validToken.SignedString([]byte(secret))
	req = httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+validStr)
	resp, _ = app.Test(req)
	if resp.StatusCode != fiber.StatusInternalServerError {
		t.Errorf("expected 500 when database is nil, got %d", resp.StatusCode)
	}
}

type mockUserRow struct {
	ID     int64
	Nama   string
	Email  string
	NoHP   string
	RoleID int64
	Role   string
}

type mockAuthDBState struct {
	user       *mockUserRow
	queryErr   error
	queryCount int64
}

var mockDriverCounter atomic.Int64

type mockAuthDriver struct {
	state *mockAuthDBState
}

func (d *mockAuthDriver) Open(name string) (driver.Conn, error) {
	return &mockAuthConn{state: d.state}, nil
}

type mockAuthConn struct {
	state *mockAuthDBState
}

func (c *mockAuthConn) Prepare(query string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *mockAuthConn) Close() error              { return nil }
func (c *mockAuthConn) Begin() (driver.Tx, error) { return nil, errors.New("not implemented") }

func (c *mockAuthConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &mockStringRows{cols: []string{"version"}, val: "PostgreSQL 15.0"}, nil
	}

	atomic.AddInt64(&c.state.queryCount, 1)
	if c.state.queryErr != nil {
		return nil, c.state.queryErr
	}
	return &mockUserRows{user: c.state.user}, nil
}

type mockStringRows struct {
	cols []string
	val  string
	done bool
}

func (r *mockStringRows) Columns() []string { return r.cols }
func (r *mockStringRows) Close() error      { return nil }
func (r *mockStringRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

type mockUserRows struct {
	user *mockUserRow
	done bool
}

func (r *mockUserRows) Columns() []string {
	return []string{"id", "nama", "email", "no_hp", "role_id", "role"}
}
func (r *mockUserRows) Close() error { return nil }
func (r *mockUserRows) Next(dest []driver.Value) error {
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

func setupMockAuthDB(t *testing.T, state *mockAuthDBState) {
	t.Helper()
	driverName := fmt.Sprintf("mock_auth_pg_%d", mockDriverCounter.Add(1))
	sql.Register(driverName, &mockAuthDriver{state: state})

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

func TestProtectedAndVerifyAccessToken_WithDatabase(t *testing.T) {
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

	t.Run("Valid access token with fresh DB role and user", func(t *testing.T) {
		state := &mockAuthDBState{
			user: &mockUserRow{ID: 7, Nama: "Budi", Email: "budi@fasttix.id", NoHP: "081234567890", RoleID: 2, Role: "admin"},
		}
		setupMockAuthDB(t, state)

		var gotRole string
		var gotUserID int
		app := fiber.New()
		app.Get("/protected", Protected, func(c *fiber.Ctx) error {
			gotRole, _ = c.Locals("userRole").(string)
			gotUserID, _ = c.Locals("userID").(int)
			return c.SendStatus(fiber.StatusOK)
		})

		tokenStr := signHS256(jwt.MapClaims{
			"user_id":    7,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		req := httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+tokenStr)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		if gotUserID != 7 || gotRole != "admin" {
			t.Errorf("expected (7, admin), got (%d, %q)", gotUserID, gotRole)
		}
	})

	t.Run("Role changed in DB overrides JWT claim", func(t *testing.T) {
		state := &mockAuthDBState{
			user: &mockUserRow{ID: 8, Nama: "ExAdmin", Email: "ex@fasttix.id", NoHP: "081234567890", RoleID: 3, Role: "customer"},
		}
		setupMockAuthDB(t, state)

		var gotRole string
		app := fiber.New()
		app.Get("/protected", Protected, AdminOnly, func(c *fiber.Ctx) error {
			gotRole, _ = c.Locals("userRole").(string)
			return c.SendStatus(fiber.StatusOK)
		})

		// JWT claim masih 'admin', tapi DB sudah turun ke 'customer'
		tokenStr := signHS256(jwt.MapClaims{
			"user_id":    8,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		req := httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+tokenStr)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusForbidden {
			t.Fatalf("expected 403 Forbidden after role demotion in DB, got %d (gotRole=%q)", resp.StatusCode, gotRole)
		}

		// VerifyAccessToken langsung juga mengembalikan role 'customer'
		authUser, authErr := VerifyAccessToken(context.Background(), "Bearer "+tokenStr)
		if authErr != nil {
			t.Fatalf("unexpected authErr: %v", authErr)
		}
		if authUser.Role != "customer" {
			t.Errorf("expected DB role 'customer', got %q", authUser.Role)
		}
	})

	t.Run("User not found in DB returns 401", func(t *testing.T) {
		state := &mockAuthDBState{user: nil}
		setupMockAuthDB(t, state)

		app := fiber.New()
		app.Get("/protected", Protected, func(c *fiber.Ctx) error {
			return c.SendStatus(fiber.StatusOK)
		})

		tokenStr := signHS256(jwt.MapClaims{
			"user_id":    999,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		req := httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+tokenStr)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("expected 401 when user not found in DB, got %d", resp.StatusCode)
		}
	})

	t.Run("Database query failure returns 500", func(t *testing.T) {
		state := &mockAuthDBState{queryErr: errors.New("connection refused")}
		setupMockAuthDB(t, state)

		app := fiber.New()
		app.Get("/protected", Protected, func(c *fiber.Ctx) error {
			return c.SendStatus(fiber.StatusOK)
		})

		tokenStr := signHS256(jwt.MapClaims{
			"user_id":    1,
			"role":       "admin",
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		req := httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+tokenStr)
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("expected 500 when DB query fails, got %d", resp.StatusCode)
		}
	})

	t.Run("Invalid user_id in claims returns 401", func(t *testing.T) {
		state := &mockAuthDBState{
			user: &mockUserRow{ID: 1, Nama: "Admin", Email: "a@fasttix.id", RoleID: 1, Role: "admin"},
		}
		setupMockAuthDB(t, state)

		invalidClaims := []jwt.MapClaims{
			{"user_id": 0, "role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
			{"user_id": -5, "role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
			{"user_id": "abc", "role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
			{"role": "admin", "token_type": "access", "exp": time.Now().Add(time.Hour).Unix()},
		}
		for i, cl := range invalidClaims {
			tokenStr := signHS256(cl)
			_, authErr := VerifyAccessToken(context.Background(), "Bearer "+tokenStr)
			if authErr == nil || authErr.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("case %d: expected 401 for invalid user_id, got %+v", i, authErr)
			}
		}
	})

	t.Run("Non-HS256 HS384 rejected", func(t *testing.T) {
		tok := jwt.NewWithClaims(jwt.SigningMethodHS384, jwt.MapClaims{
			"user_id":    1,
			"token_type": "access",
			"exp":        time.Now().Add(time.Hour).Unix(),
		})
		str, _ := tok.SignedString([]byte(secret))
		_, authErr := VerifyAccessToken(context.Background(), "Bearer "+str)
		if authErr == nil || authErr.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("expected 401 for HS384 token, got %+v", authErr)
		}
	})
}
