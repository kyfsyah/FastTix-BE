package controllers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"github.com/gofiber/fiber/v2"
)

func TestTicketCategoryControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Get("/ticket-categories", GetAllTicketCategories)
	app.Get("/ticket-categories/:id", GetTicketCategoryByID)
	app.Post("/ticket-categories", CreateTicketCategory)
	app.Put("/ticket-categories/:id", UpdateTicketCategory)
	app.Patch("/ticket-categories/:id", UpdateTicketCategory)
	app.Delete("/ticket-categories/:id", DeleteTicketCategory)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		{
			name:         "GetAllTicketCategories returns 500 when DB is nil",
			method:       "GET",
			path:         "/ticket-categories",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetTicketCategoryByID invalid ID returns 400",
			method:       "GET",
			path:         "/ticket-categories/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetTicketCategoryByID zero ID returns 400",
			method:       "GET",
			path:         "/ticket-categories/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetTicketCategoryByID negative ID returns 400",
			method:       "GET",
			path:         "/ticket-categories/-3",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetTicketCategoryByID returns 500 when DB is nil",
			method:       "GET",
			path:         "/ticket-categories/1",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "CreateTicketCategory invalid JSON returns 400",
			method:       "POST",
			path:         "/ticket-categories",
			body:         "{invalid",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateTicketCategory blank nama_kategori returns 400",
			method:       "POST",
			path:         "/ticket-categories",
			body:         `{"nama_kategori":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateTicketCategory nama_kategori > 100 chars returns 400",
			method:       "POST",
			path:         "/ticket-categories",
			body:         `{"nama_kategori":"` + strings.Repeat("a", 101) + `"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateTicketCategory returns 500 when DB is nil",
			method:       "POST",
			path:         "/ticket-categories",
			body:         `{"nama_kategori":"Platinum","deskripsi":"Akses khusus"}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "UpdateTicketCategory PUT invalid ID returns 400",
			method:       "PUT",
			path:         "/ticket-categories/abc",
			body:         `{"nama_kategori":"Updated"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateTicketCategory PATCH empty body returns 400",
			method:       "PATCH",
			path:         "/ticket-categories/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateTicketCategory PUT returns 500 when DB is nil",
			method:       "PUT",
			path:         "/ticket-categories/1",
			body:         `{"deskripsi":"Deskripsi baru"}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "UpdateTicketCategory PATCH returns 500 when DB is nil",
			method:       "PATCH",
			path:         "/ticket-categories/1",
			body:         `{"nama_kategori":"VIP Gold"}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "DeleteTicketCategory zero ID returns 400",
			method:       "DELETE",
			path:         "/ticket-categories/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteTicketCategory returns 500 when DB is nil",
			method:       "DELETE",
			path:         "/ticket-categories/1",
			expectedCode: fiber.StatusInternalServerError,
		},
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

func TestTicketCategoryRoutes_Authorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	tests := []struct {
		name         string
		role         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		{
			name:         "Unauthenticated POST rejected 401",
			role:         "",
			method:       "POST",
			path:         "/ticket-categories",
			body:         `{"nama_kategori":"Platinum"}`,
			expectedCode: fiber.StatusUnauthorized,
		},
		{
			name:         "Customer POST forbidden 403",
			role:         "customer",
			method:       "POST",
			path:         "/ticket-categories",
			body:         `{"nama_kategori":"Platinum"}`,
			expectedCode: fiber.StatusForbidden,
		},
		{
			name:         "Organizer PUT forbidden 403",
			role:         "organizer",
			method:       "PUT",
			path:         "/ticket-categories/1",
			body:         `{"nama_kategori":"Platinum"}`,
			expectedCode: fiber.StatusForbidden,
		},
		{
			name:         "Customer DELETE forbidden 403",
			role:         "customer",
			method:       "DELETE",
			path:         "/ticket-categories/1",
			expectedCode: fiber.StatusForbidden,
		},
		{
			name:         "Admin POST passes AdminOnly and hits validation 400",
			role:         "admin",
			method:       "POST",
			path:         "/ticket-categories",
			body:         `{"nama_kategori":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "Superadmin PATCH passes AdminOnly and hits validation 400",
			role:         "superadmin",
			method:       "PATCH",
			path:         "/ticket-categories/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				if tc.role != "" {
					c.Locals("userRole", tc.role)
				}
				return c.Next()
			})
			app.Post("/ticket-categories", middleware.AdminOnly, CreateTicketCategory)
			app.Put("/ticket-categories/:id", middleware.AdminOnly, UpdateTicketCategory)
			app.Patch("/ticket-categories/:id", middleware.AdminOnly, UpdateTicketCategory)
			app.Delete("/ticket-categories/:id", middleware.AdminOnly, DeleteTicketCategory)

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
