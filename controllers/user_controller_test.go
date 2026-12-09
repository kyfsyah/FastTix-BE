package controllers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"github.com/gofiber/fiber/v2"
)

func TestUserAndRoleControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("userID", 99)
		c.Locals("userRole", "admin")
		return c.Next()
	})
	app.Get("/roles", GetAllRoles)
	app.Get("/users", GetAllUsers)
	app.Get("/users/:id", GetUserByID)
	app.Post("/users", CreateUser)
	app.Put("/users/:id", UpdateUser)
	app.Patch("/users/:id", UpdateUser)
	app.Delete("/users/:id", DeleteUser)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		{
			name:         "GetAllRoles returns 500 when DB is nil",
			method:       "GET",
			path:         "/roles",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetAllUsers returns 500 when DB is nil",
			method:       "GET",
			path:         "/users",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetUserByID invalid ID returns 400",
			method:       "GET",
			path:         "/users/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetUserByID zero ID returns 400",
			method:       "GET",
			path:         "/users/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetUserByID returns 500 when DB is nil",
			method:       "GET",
			path:         "/users/1",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "CreateUser invalid JSON returns 400",
			method:       "POST",
			path:         "/users",
			body:         "{invalid",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateUser missing nama returns 400",
			method:       "POST",
			path:         "/users",
			body:         `{"nama":"  ","email":"a@b.com","password":"password123","role_id":1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateUser invalid email returns 400",
			method:       "POST",
			path:         "/users",
			body:         `{"nama":"Rizky","email":"not-an-email","password":"password123","role_id":1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateUser short password returns 400",
			method:       "POST",
			path:         "/users",
			body:         `{"nama":"Rizky","email":"rizky@example.com","password":"123","role_id":1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateUser missing role_id returns 400",
			method:       "POST",
			path:         "/users",
			body:         `{"nama":"Rizky","email":"rizky@example.com","password":"password123"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateUser invalid phone returns 400",
			method:       "POST",
			path:         "/users",
			body:         `{"nama":"Rizky","email":"rizky@example.com","password":"password123","no_hp":"123","role_id":1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateUser valid payload returns 500 when DB is nil",
			method:       "POST",
			path:         "/users",
			body:         `{"nama":"Rizky","email":"rizky@example.com","password":"password123","no_hp":"081234567890","role_id":1}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "UpdateUser invalid ID returns 400",
			method:       "PUT",
			path:         "/users/abc",
			body:         `{"nama":"Updated"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateUser empty body returns 400",
			method:       "PATCH",
			path:         "/users/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateUser blank nama returns 400",
			method:       "PUT",
			path:         "/users/1",
			body:         `{"nama":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateUser invalid role_id returns 400",
			method:       "PUT",
			path:         "/users/1",
			body:         `{"role_id":0}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateUser valid payload returns 500 when DB is nil",
			method:       "PUT",
			path:         "/users/1",
			body:         `{"nama":"Updated Name"}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "DeleteUser invalid ID returns 400",
			method:       "DELETE",
			path:         "/users/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteUser self-delete returns 403",
			method:       "DELETE",
			path:         "/users/99",
			expectedCode: fiber.StatusForbidden,
		},
		{
			name:         "DeleteUser valid ID returns 500 when DB is nil",
			method:       "DELETE",
			path:         "/users/2",
			expectedCode: fiber.StatusInternalServerError,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")

			resp, err := app.Test(req, -1)
			if err != nil {
				t.Fatalf("unexpected error executing request: %v", err)
			}
			if resp.StatusCode != tc.expectedCode {
				t.Errorf("expected status %d, got %d", tc.expectedCode, resp.StatusCode)
			}
		})
	}
}

func TestUserManagementRoutes_RequireAdminOnly(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	rolesToBlock := []string{"customer", "organizer"}

	for _, role := range rolesToBlock {
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 5)
			c.Locals("userRole", role)
			return c.Next()
		})
		app.Get("/roles", middleware.AdminOnly, GetAllRoles)
		app.Get("/users", middleware.AdminOnly, GetAllUsers)
		app.Post("/users", middleware.AdminOnly, CreateUser)
		app.Put("/users/:id", middleware.AdminOnly, UpdateUser)
		app.Delete("/users/:id", middleware.AdminOnly, DeleteUser)

		endpoints := []struct {
			method string
			path   string
		}{
			{"GET", "/roles"},
			{"GET", "/users"},
			{"POST", "/users"},
			{"PUT", "/users/1"},
			{"DELETE", "/users/1"},
		}

		for _, ep := range endpoints {
			t.Run(role+"_"+ep.method+"_"+ep.path, func(t *testing.T) {
				req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(`{}`))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req, -1)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp.StatusCode != fiber.StatusForbidden {
					t.Errorf("role %q on %s %s: expected 403, got %d", role, ep.method, ep.path, resp.StatusCode)
				}
			})
		}
	}
}
