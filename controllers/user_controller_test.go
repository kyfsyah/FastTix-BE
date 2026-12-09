package controllers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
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
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestUserControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Get("/users", GetUsers)
	app.Get("/users/:id", GetUserByID)
	app.Post("/users", CreateUser)
	app.Put("/users/:id", UpdateUser)
	app.Delete("/users/:id", DeleteUser)
	app.Get("/roles", GetRoles)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		// GetUsers
		{"GetUsers invalid page 0 returns 400", "GET", "/users?page=0", "", fiber.StatusBadRequest},
		{"GetUsers invalid page abc returns 400", "GET", "/users?page=abc", "", fiber.StatusBadRequest},
		{"GetUsers invalid limit 0 returns 400", "GET", "/users?limit=0", "", fiber.StatusBadRequest},
		{"GetUsers invalid role_id abc returns 400", "GET", "/users?role_id=abc", "", fiber.StatusBadRequest},
		{"GetUsers invalid role_id 0 returns 400", "GET", "/users?role_id=0", "", fiber.StatusBadRequest},
		{"GetUsers valid query reaches DB guard 500", "GET", "/users?page=1&limit=20&search=budi&role_id=2", "", fiber.StatusInternalServerError},

		// GetUserByID
		{"GetUserByID invalid id returns 400", "GET", "/users/abc", "", fiber.StatusBadRequest},
		{"GetUserByID zero id returns 400", "GET", "/users/0", "", fiber.StatusBadRequest},
		{"GetUserByID valid id reaches DB guard 500", "GET", "/users/1", "", fiber.StatusInternalServerError},

		// CreateUser
		{"CreateUser invalid JSON returns 400", "POST", "/users", `{bad`, fiber.StatusBadRequest},
		{"CreateUser empty nama returns 400", "POST", "/users", `{"nama":" ","email":"a@b.com","password":"password123","role_id":1}`, fiber.StatusBadRequest},
		{"CreateUser invalid email returns 400", "POST", "/users", `{"nama":"Budi","email":"invalid","password":"password123","role_id":1}`, fiber.StatusBadRequest},
		{"CreateUser invalid phone returns 400", "POST", "/users", `{"nama":"Budi","email":"budi@test.com","password":"password123","no_hp":"123","role_id":1}`, fiber.StatusBadRequest},
		{"CreateUser short password returns 400", "POST", "/users", `{"nama":"Budi","email":"budi@test.com","password":"short","role_id":1}`, fiber.StatusBadRequest},
		{"CreateUser missing role_id returns 400", "POST", "/users", `{"nama":"Budi","email":"budi@test.com","password":"password123"}`, fiber.StatusBadRequest},
		{"CreateUser zero role_id returns 400", "POST", "/users", `{"nama":"Budi","email":"budi@test.com","password":"password123","role_id":0}`, fiber.StatusBadRequest},
		{"CreateUser valid payload reaches DB guard 500", "POST", "/users", `{"nama":"Budi","email":"budi@test.com","password":"password123","no_hp":"081234567890","role_id":2}`, fiber.StatusInternalServerError},

		// UpdateUser
		{"UpdateUser invalid id returns 400", "PUT", "/users/abc", `{"nama":"Budi","email":"budi@test.com","role_id":2}`, fiber.StatusBadRequest},
		{"UpdateUser empty nama returns 400", "PUT", "/users/1", `{"nama":"","email":"budi@test.com","role_id":2}`, fiber.StatusBadRequest},
		{"UpdateUser invalid email returns 400", "PUT", "/users/1", `{"nama":"Budi","email":"bad","role_id":2}`, fiber.StatusBadRequest},
		{"UpdateUser short optional password returns 400", "PUT", "/users/1", `{"nama":"Budi","email":"budi@test.com","password":"123","role_id":2}`, fiber.StatusBadRequest},
		{"UpdateUser missing role_id returns 400", "PUT", "/users/1", `{"nama":"Budi","email":"budi@test.com"}`, fiber.StatusBadRequest},
		{"UpdateUser without password reaches DB guard 500", "PUT", "/users/1", `{"nama":"Budi","email":"budi@test.com","role_id":2}`, fiber.StatusInternalServerError},

		// DeleteUser
		{"DeleteUser invalid id returns 400", "DELETE", "/users/abc", "", fiber.StatusBadRequest},
		{"DeleteUser zero id returns 400", "DELETE", "/users/0", "", fiber.StatusBadRequest},
		{"DeleteUser valid id reaches DB guard 500", "DELETE", "/users/2", "", fiber.StatusInternalServerError},

		// GetRoles
		{"GetRoles reaches DB guard 500", "GET", "/roles", "", fiber.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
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

func TestUserRoutes_Authorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token on all 6 endpoints", func(t *testing.T) {
		app := fiber.New()
		app.Get("/users", middleware.Protected, middleware.AdminOnly, GetUsers)
		app.Get("/users/:id", middleware.Protected, middleware.AdminOnly, GetUserByID)
		app.Post("/users", middleware.Protected, middleware.AdminOnly, CreateUser)
		app.Put("/users/:id", middleware.Protected, middleware.AdminOnly, UpdateUser)
		app.Delete("/users/:id", middleware.Protected, middleware.AdminOnly, DeleteUser)
		app.Get("/roles", middleware.Protected, middleware.AdminOnly, GetRoles)

		reqs := []struct {
			method string
			path   string
			body   string
		}{
			{"GET", "/users", ""},
			{"GET", "/users/1", ""},
			{"POST", "/users", `{}`},
			{"PUT", "/users/1", `{}`},
			{"DELETE", "/users/1", ""},
			{"GET", "/roles", ""},
		}
		for _, r := range reqs {
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			if r.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("%s %s without token = %d, expected 401", r.method, r.path, resp.StatusCode)
			}
		}
	})

	t.Run("AdminOnly rejects customer/organizer and allows admin/superadmin", func(t *testing.T) {
		cases := []struct {
			name         string
			role         string
			method       string
			path         string
			expectedCode int
		}{
			{"Customer GET /users 403", "customer", "GET", "/users", fiber.StatusForbidden},
			{"Organizer GET /users 403", "organizer", "GET", "/users", fiber.StatusForbidden},
			{"Customer GET /roles 403", "customer", "GET", "/roles", fiber.StatusForbidden},
			{"Organizer DELETE /users/2 403", "organizer", "DELETE", "/users/2", fiber.StatusForbidden},
			{"Admin GET /users reaches DB guard 500", "admin", "GET", "/users", fiber.StatusInternalServerError},
			{"Superadmin GET /roles reaches DB guard 500", "superadmin", "GET", "/roles", fiber.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userID", 1)
					c.Locals("userRole", tc.role)
					return c.Next()
				})
				app.Get("/users", middleware.AdminOnly, GetUsers)
				app.Delete("/users/:id", middleware.AdminOnly, DeleteUser)
				app.Get("/roles", middleware.AdminOnly, GetRoles)

				resp, _ := app.Test(httptest.NewRequest(tc.method, tc.path, nil))
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}

type stubUserMgmtDBState struct {
	userExists       bool
	existingUserID   int64
	existingRoleID   int64
	existingRoleName string
	userTotal        int64
	dupEmailCount    int64
	targetRoleExists bool
	targetRoleID     int64
	targetRoleName   string
	orgMemberCount   int64
	deleteErr        error

	queries           []string
	lastUserUpdate    string
	passwordUpdated   bool
	revokedTokenCalls atomic.Int64
	deletedTokenCalls atomic.Int64
	deletedUserCalls  atomic.Int64
}

var stubUserMgmtDriverCounter atomic.Int64

type stubUserMgmtDriver struct {
	state *stubUserMgmtDBState
}

func (d *stubUserMgmtDriver) Open(_ string) (driver.Conn, error) {
	return &stubUserMgmtConn{state: d.state}, nil
}

type stubUserMgmtConn struct {
	state *stubUserMgmtDBState
}

func (c *stubUserMgmtConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubUserMgmtConn) Close() error              { return nil }
func (c *stubUserMgmtConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubUserMgmtConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "users"`) {
		c.state.lastUserUpdate = query
		if strings.Contains(qLower, `"password"`) {
			c.state.passwordUpdated = true
		}
	}
	if strings.Contains(qLower, `update "refresh_tokens"`) {
		c.state.revokedTokenCalls.Add(1)
	}
	if strings.Contains(qLower, `delete from "refresh_tokens"`) {
		c.state.deletedTokenCalls.Add(1)
	}
	if strings.Contains(qLower, `delete from "users"`) {
		if c.state.deleteErr != nil {
			return nil, c.state.deleteErr
		}
		c.state.deletedUserCalls.Add(1)
	}
	return driver.RowsAffected(1), nil
}

func (c *stubUserMgmtConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	c.state.queries = append(c.state.queries, query)

	if strings.Contains(qLower, `insert into "users"`) {
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(10)}}}, nil
	}
	if strings.Contains(qLower, `from "organizer_members"`) && strings.Contains(qLower, "count(") {
		return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.orgMemberCount}}}, nil
	}
	if strings.Contains(qLower, `from "roles"`) {
		if strings.Contains(qLower, "where") {
			if !c.state.targetRoleExists {
				return &stubGenericRows{cols: []string{"id"}}, nil
			}
			roleID := c.state.targetRoleID
			if roleID == 0 {
				roleID = 2
			}
			roleName := c.state.targetRoleName
			if roleName == "" {
				roleName = "customer"
			}
			return &stubGenericRows{
				cols: []string{"id", "nama_role", "created_at", "updated_at"},
				rows: [][]driver.Value{{roleID, roleName, time.Now(), time.Now()}},
			}, nil
		}
		return &stubGenericRows{
			cols: []string{"id", "nama_role", "created_at", "updated_at"},
			rows: [][]driver.Value{
				{int64(1), "superadmin", time.Now(), time.Now()},
				{int64(2), "admin", time.Now(), time.Now()},
				{int64(3), "customer", time.Now(), time.Now()},
			},
		}, nil
	}
	if strings.Contains(qLower, `from "users"`) {
		if strings.Contains(qLower, "count(") {
			if strings.Contains(qLower, "lower(email)") {
				return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.dupEmailCount}}}, nil
			}
			return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.userTotal}}}, nil
		}
		if !c.state.userExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		uid := c.state.existingUserID
		if uid == 0 {
			uid = 2
		}
		rid := c.state.existingRoleID
		if rid == 0 {
			rid = 3
		}
		rname := c.state.existingRoleName
		if rname == "" {
			rname = "customer"
		}
		return &stubGenericRows{
			cols: []string{"id", "nama", "email", "no_hp", "role_id", "role", "created_at", "updated_at"},
			rows: [][]driver.Value{{uid, "Budi Santoso", "budi@test.com", "081234567890", rid, rname, time.Now(), time.Now()}},
		}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubUserMgmtDB(t *testing.T, state *stubUserMgmtDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_user_mgmt_pg_%d", stubUserMgmtDriverCounter.Add(1))
	sql.Register(driverName, &stubUserMgmtDriver{state: state})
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

func TestUserControllers_WithStubDB(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	t.Run("GetUsers pagination, filters, empty result, and no password in JSON", func(t *testing.T) {
		state := &stubUserMgmtDBState{userExists: true, userTotal: 45}
		setupStubUserMgmtDB(t, state)

		app := fiber.New()
		app.Get("/api/users", GetUsers)

		resp, err := app.Test(httptest.NewRequest("GET", "/api/users?page=2&limit=500&search=Budi&role_id=3", nil))
		if err != nil || resp.StatusCode != fiber.StatusOK {
			t.Fatalf("GetUsers status = %d, err = %v", resp.StatusCode, err)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(bodyBytes), `"password"`) {
			t.Errorf("response must never contain password field: %s", string(bodyBytes))
		}
		var parsed userListResponse
		if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if parsed.Pagination.Page != 2 || parsed.Pagination.Limit != 100 || parsed.Pagination.Total != 45 || parsed.Pagination.TotalPages != 1 {
			t.Errorf("unexpected pagination: %+v", parsed.Pagination)
		}

		// Empty result
		emptyState := &stubUserMgmtDBState{userExists: false, userTotal: 0}
		setupStubUserMgmtDB(t, emptyState)
		respEmpty, _ := app.Test(httptest.NewRequest("GET", "/api/users", nil))
		emptyBytes, _ := io.ReadAll(respEmpty.Body)
		var emptyParsed userListResponse
		_ = json.Unmarshal(emptyBytes, &emptyParsed)
		if emptyParsed.Pagination.Limit != 20 || emptyParsed.Pagination.TotalPages != 0 || len(emptyParsed.Data) != 0 {
			t.Errorf("unexpected empty pagination: %+v", emptyParsed)
		}
	})

	t.Run("GetUserByID returns 404 or 200 without password", func(t *testing.T) {
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{userExists: false})
		app := fiber.New()
		app.Get("/api/users/:id", GetUserByID)

		resp404, _ := app.Test(httptest.NewRequest("GET", "/api/users/999", nil))
		if resp404.StatusCode != fiber.StatusNotFound {
			t.Errorf("expected 404, got %d", resp404.StatusCode)
		}

		setupStubUserMgmtDB(t, &stubUserMgmtDBState{userExists: true, existingUserID: 2, existingRoleID: 3, existingRoleName: "Customer"})
		resp200, _ := app.Test(httptest.NewRequest("GET", "/api/users/2", nil))
		if resp200.StatusCode != fiber.StatusOK {
			t.Fatalf("expected 200, got %d", resp200.StatusCode)
		}
		b, _ := io.ReadAll(resp200.Body)
		if strings.Contains(string(b), `"password"`) {
			t.Errorf("GetUserByID must not expose password: %s", string(b))
		}
	})

	t.Run("CreateUser handles duplicate email, role escalation, and success", func(t *testing.T) {
		cases := []struct {
			name         string
			actorRole    string
			body         string
			state        *stubUserMgmtDBState
			expectedCode int
		}{
			{
				name:         "role not found returns 400",
				actorRole:    "admin",
				body:         `{"nama":"Budi","email":"budi@test.com","password":"password123","role_id":99}`,
				state:        &stubUserMgmtDBState{targetRoleExists: false},
				expectedCode: fiber.StatusBadRequest,
			},
			{
				name:         "admin cannot create superadmin returns 403",
				actorRole:    "admin",
				body:         `{"nama":"SA","email":"sa@test.com","password":"password123","role_id":1}`,
				state:        &stubUserMgmtDBState{targetRoleExists: true, targetRoleID: 1, targetRoleName: "superadmin"},
				expectedCode: fiber.StatusForbidden,
			},
			{
				name:         "duplicate email returns 409",
				actorRole:    "admin",
				body:         `{"nama":"Budi","email":"Budi@Test.com","password":"password123","role_id":3}`,
				state:        &stubUserMgmtDBState{targetRoleExists: true, targetRoleID: 3, targetRoleName: "customer", dupEmailCount: 1},
				expectedCode: fiber.StatusConflict,
			},
			{
				name:         "superadmin can create superadmin returns 201",
				actorRole:    "superadmin",
				body:         `{"nama":"SA","email":" SA@Test.com ","password":"password123","role_id":1}`,
				state:        &stubUserMgmtDBState{targetRoleExists: true, targetRoleID: 1, targetRoleName: "superadmin"},
				expectedCode: fiber.StatusCreated,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubUserMgmtDB(t, tc.state)
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userID", 1)
					c.Locals("userRole", tc.actorRole)
					return c.Next()
				})
				app.Post("/api/users", CreateUser)

				req := httptest.NewRequest("POST", "/api/users", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				b, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != tc.expectedCode {
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(b))
				}
				if tc.expectedCode == fiber.StatusCreated && strings.Contains(string(b), `"password"`) {
					t.Errorf("CreateUser response must not contain password: %s", string(b))
				}
			})
		}
	})

	t.Run("UpdateUser optional password, role escalation, self role, and token revocation", func(t *testing.T) {
		// 1. Update without password does not change password and does not revoke refresh tokens
		stateNoPass := &stubUserMgmtDBState{
			userExists:       true,
			existingUserID:   2,
			existingRoleID:   3,
			existingRoleName: "customer",
			targetRoleExists: true,
			targetRoleID:     3,
			targetRoleName:   "customer",
		}
		setupStubUserMgmtDB(t, stateNoPass)
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Put("/api/users/:id", UpdateUser)

		req1 := httptest.NewRequest("PUT", "/api/users/2", strings.NewReader(`{"nama":"Budi Update","email":"budi@test.com","role_id":3}`))
		req1.Header.Set("Content-Type", "application/json")
		resp1, _ := app.Test(req1)
		if resp1.StatusCode != fiber.StatusOK {
			t.Fatalf("UpdateUser without password = %d, expected 200", resp1.StatusCode)
		}
		if stateNoPass.passwordUpdated {
			t.Errorf("password must not be updated when omitted")
		}
		if stateNoPass.revokedTokenCalls.Load() != 0 {
			t.Errorf("refresh tokens must not be revoked when password and role_id unchanged")
		}

		// 2. Update with empty password string does not change password
		stateEmptyPass := &stubUserMgmtDBState{
			userExists: true, existingUserID: 2, existingRoleID: 3, existingRoleName: "customer",
			targetRoleExists: true, targetRoleID: 3, targetRoleName: "customer",
		}
		setupStubUserMgmtDB(t, stateEmptyPass)
		reqEmpty := httptest.NewRequest("PUT", "/api/users/2", strings.NewReader(`{"nama":"Budi Update","email":"budi@test.com","password":"","role_id":3}`))
		reqEmpty.Header.Set("Content-Type", "application/json")
		respEmpty, _ := app.Test(reqEmpty)
		if respEmpty.StatusCode != fiber.StatusOK {
			t.Fatalf("UpdateUser empty password = %d, expected 200", respEmpty.StatusCode)
		}
		if stateEmptyPass.passwordUpdated {
			t.Errorf("password must not be updated when empty string")
		}

		// 3. Update with new password hashes password and revokes refresh tokens
		stateWithPass := &stubUserMgmtDBState{
			userExists: true, existingUserID: 2, existingRoleID: 3, existingRoleName: "customer",
			targetRoleExists: true, targetRoleID: 3, targetRoleName: "customer",
		}
		setupStubUserMgmtDB(t, stateWithPass)
		reqPass := httptest.NewRequest("PUT", "/api/users/2", strings.NewReader(`{"nama":"Budi Update","email":"budi@test.com","password":"newpassword123","role_id":3}`))
		reqPass.Header.Set("Content-Type", "application/json")
		respPass, _ := app.Test(reqPass)
		if respPass.StatusCode != fiber.StatusOK {
			t.Fatalf("UpdateUser with password = %d, expected 200", respPass.StatusCode)
		}
		if !stateWithPass.passwordUpdated || stateWithPass.revokedTokenCalls.Load() != 1 {
			t.Errorf("expected passwordUpdated=true and revokedTokenCalls=1, got %v, %d", stateWithPass.passwordUpdated, stateWithPass.revokedTokenCalls.Load())
		}

		// 4. Role change revokes refresh tokens
		stateRoleChange := &stubUserMgmtDBState{
			userExists: true, existingUserID: 2, existingRoleID: 3, existingRoleName: "customer",
			targetRoleExists: true, targetRoleID: 2, targetRoleName: "admin",
		}
		setupStubUserMgmtDB(t, stateRoleChange)
		reqRole := httptest.NewRequest("PUT", "/api/users/2", strings.NewReader(`{"nama":"Budi","email":"budi@test.com","role_id":2}`))
		reqRole.Header.Set("Content-Type", "application/json")
		respRole, _ := app.Test(reqRole)
		if respRole.StatusCode != fiber.StatusOK || stateRoleChange.revokedTokenCalls.Load() != 1 {
			t.Errorf("expected 200 and revokedTokenCalls=1 on role change, got %d, %d", respRole.StatusCode, stateRoleChange.revokedTokenCalls.Load())
		}

		// 5. Duplicate email returns 409
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{
			userExists: true, existingUserID: 2, existingRoleID: 3, existingRoleName: "customer",
			targetRoleExists: true, targetRoleID: 3, targetRoleName: "customer", dupEmailCount: 1,
		})
		reqDup := httptest.NewRequest("PUT", "/api/users/2", strings.NewReader(`{"nama":"Budi","email":"dup@test.com","role_id":3}`))
		reqDup.Header.Set("Content-Type", "application/json")
		respDup, _ := app.Test(reqDup)
		if respDup.StatusCode != fiber.StatusConflict {
			t.Errorf("expected 409 on duplicate email, got %d", respDup.StatusCode)
		}

		// 6. Admin cannot change own role (403)
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{
			userExists: true, existingUserID: 1, existingRoleID: 2, existingRoleName: "admin",
			targetRoleExists: true, targetRoleID: 3, targetRoleName: "customer",
		})
		reqSelfRole := httptest.NewRequest("PUT", "/api/users/1", strings.NewReader(`{"nama":"Admin","email":"admin@test.com","role_id":3}`))
		reqSelfRole.Header.Set("Content-Type", "application/json")
		respSelfRole, _ := app.Test(reqSelfRole)
		if respSelfRole.StatusCode != fiber.StatusForbidden {
			t.Errorf("expected 403 when changing own role, got %d", respSelfRole.StatusCode)
		}

		// 7. Admin cannot modify superadmin account (403)
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{
			userExists: true, existingUserID: 5, existingRoleID: 1, existingRoleName: "superadmin",
			targetRoleExists: true, targetRoleID: 1, targetRoleName: "superadmin",
		})
		reqModSA := httptest.NewRequest("PUT", "/api/users/5", strings.NewReader(`{"nama":"SA","email":"sa@test.com","role_id":1}`))
		reqModSA.Header.Set("Content-Type", "application/json")
		respModSA, _ := app.Test(reqModSA)
		if respModSA.StatusCode != fiber.StatusForbidden {
			t.Errorf("expected 403 when admin updates superadmin, got %d", respModSA.StatusCode)
		}

		// 8. Admin cannot escalate user to superadmin (403)
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{
			userExists: true, existingUserID: 2, existingRoleID: 3, existingRoleName: "customer",
			targetRoleExists: true, targetRoleID: 1, targetRoleName: "superadmin",
		})
		reqEsc := httptest.NewRequest("PUT", "/api/users/2", strings.NewReader(`{"nama":"Budi","email":"budi@test.com","role_id":1}`))
		reqEsc.Header.Set("Content-Type", "application/json")
		respEsc, _ := app.Test(reqEsc)
		if respEsc.StatusCode != fiber.StatusForbidden {
			t.Errorf("expected 403 when admin escalates to superadmin, got %d", respEsc.StatusCode)
		}
	})

	t.Run("DeleteUser self-delete, superadmin protection, organizer_members, FK, and success", func(t *testing.T) {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Delete("/api/users/:id", DeleteUser)

		// Self-delete -> 400
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{userExists: true, existingUserID: 1})
		respSelf, _ := app.Test(httptest.NewRequest("DELETE", "/api/users/1", nil))
		if respSelf.StatusCode != fiber.StatusBadRequest {
			t.Errorf("self-delete status = %d, expected 400", respSelf.StatusCode)
		}

		// Admin cannot delete superadmin -> 403
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{userExists: true, existingUserID: 5, existingRoleID: 1, existingRoleName: "superadmin"})
		respSA, _ := app.Test(httptest.NewRequest("DELETE", "/api/users/5", nil))
		if respSA.StatusCode != fiber.StatusForbidden {
			t.Errorf("admin delete superadmin = %d, expected 403", respSA.StatusCode)
		}

		// User has organizer_members -> 409
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{userExists: true, existingUserID: 2, existingRoleName: "customer", orgMemberCount: 1})
		respOrg, _ := app.Test(httptest.NewRequest("DELETE", "/api/users/2", nil))
		if respOrg.StatusCode != fiber.StatusConflict {
			t.Errorf("delete organizer member = %d, expected 409", respOrg.StatusCode)
		}

		// FK error on delete -> 409
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{
			userExists: true, existingUserID: 2, existingRoleName: "customer",
			deleteErr: errors.New("ERROR: update or delete on table \"users\" violates foreign key constraint \"organizers_created_by_fkey\" (SQLSTATE 23503)"),
		})
		respFK, _ := app.Test(httptest.NewRequest("DELETE", "/api/users/2", nil))
		if respFK.StatusCode != fiber.StatusConflict {
			t.Errorf("delete FK violation = %d, expected 409", respFK.StatusCode)
		}

		// Clean delete -> 200, deletes refresh_tokens and user
		cleanState := &stubUserMgmtDBState{userExists: true, existingUserID: 2, existingRoleName: "customer"}
		setupStubUserMgmtDB(t, cleanState)
		respOK, _ := app.Test(httptest.NewRequest("DELETE", "/api/users/2", nil))
		if respOK.StatusCode != fiber.StatusOK || cleanState.deletedTokenCalls.Load() != 1 || cleanState.deletedUserCalls.Load() != 1 {
			t.Errorf("clean delete status=%d tokensDeleted=%d userDeleted=%d", respOK.StatusCode, cleanState.deletedTokenCalls.Load(), cleanState.deletedUserCalls.Load())
		}
	})

	t.Run("GetRoles returns ordered roles", func(t *testing.T) {
		setupStubUserMgmtDB(t, &stubUserMgmtDBState{})
		app := fiber.New()
		app.Get("/api/roles", GetRoles)

		resp, err := app.Test(httptest.NewRequest("GET", "/api/roles", nil))
		if err != nil || resp.StatusCode != fiber.StatusOK {
			t.Fatalf("GetRoles status = %d, err = %v", resp.StatusCode, err)
		}
		b, _ := io.ReadAll(resp.Body)
		var parsed roleListResponse
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatalf("unmarshal roles error: %v", err)
		}
		if parsed.Total != 3 || len(parsed.Data) != 3 || parsed.Data[0].NamaRole != "superadmin" {
			t.Errorf("unexpected roles response: %+v", parsed)
		}
	})
}
