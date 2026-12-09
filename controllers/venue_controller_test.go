package controllers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"github.com/gofiber/fiber/v2"
)

func TestVenueControllers_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Get("/venues", GetVenues)
	app.Get("/venues/:id", GetVenueByID)
	app.Post("/venues", CreateVenue)
	app.Put("/venues/:id", UpdateVenue)
	app.Patch("/venues/:id", PatchVenue)
	app.Delete("/venues/:id", DeleteVenue)

	tests := []struct {
		name         string
		method       string
		path         string
		body         string
		expectedCode int
	}{
		// GET
		{
			name:         "GetVenues returns 500 when DB is nil",
			method:       "GET",
			path:         "/venues",
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "GetVenueByID invalid id returns 400",
			method:       "GET",
			path:         "/venues/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueByID zero id returns 400",
			method:       "GET",
			path:         "/venues/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueByID negative id returns 400",
			method:       "GET",
			path:         "/venues/-1",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "GetVenueByID valid id reaches DB guard 500",
			method:       "GET",
			path:         "/venues/1",
			expectedCode: fiber.StatusInternalServerError,
		},

		// POST
		{
			name:         "CreateVenue invalid JSON returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{invalid`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue blank nama returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"   ","alamat":"Jl. Sudirman","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue blank alamat returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":" ","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue blank kota returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue missing kapasitas_total returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue negative kapasitas_total returns 400",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":-1}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "CreateVenue zero kapasitas_total reaches DB guard 500",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":0}`,
			expectedCode: fiber.StatusInternalServerError,
		},
		{
			name:         "CreateVenue valid payload reaches DB guard 500",
			method:       "POST",
			path:         "/venues",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","provinsi":"DKI Jakarta","negara":"Indonesia","kapasitas_total":77000}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PUT
		{
			name:         "UpdateVenue invalid id returns 400",
			method:       "PUT",
			path:         "/venues/abc",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenue blank nama returns 400",
			method:       "PUT",
			path:         "/venues/1",
			body:         `{"nama":"  ","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenue negative kapasitas_total returns 400",
			method:       "PUT",
			path:         "/venues/1",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":-10}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "UpdateVenue valid payload reaches DB guard 500",
			method:       "PUT",
			path:         "/venues/1",
			body:         `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":77000}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// PATCH
		{
			name:         "PatchVenue invalid id returns 400",
			method:       "PATCH",
			path:         "/venues/0",
			body:         `{"kota":"Bandung"}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue empty body returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue blank nama returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"nama":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue blank alamat returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"alamat":""}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue blank kota returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"kota":"   "}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue negative kapasitas_total returns 400",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"kapasitas_total":-5}`,
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "PatchVenue single field kota reaches DB guard 500",
			method:       "PATCH",
			path:         "/venues/1",
			body:         `{"kota":"Bandung"}`,
			expectedCode: fiber.StatusInternalServerError,
		},

		// DELETE
		{
			name:         "DeleteVenue invalid id returns 400",
			method:       "DELETE",
			path:         "/venues/abc",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenue zero id returns 400",
			method:       "DELETE",
			path:         "/venues/0",
			expectedCode: fiber.StatusBadRequest,
		},
		{
			name:         "DeleteVenue valid id reaches DB guard 500",
			method:       "DELETE",
			path:         "/venues/1",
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

func TestVenueRoutes_Authorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected middleware rejects missing token on write routes", func(t *testing.T) {
		app := fiber.New()
		app.Post("/venues", middleware.Protected, middleware.AdminOnly, CreateVenue)
		app.Put("/venues/:id", middleware.Protected, middleware.AdminOnly, UpdateVenue)
		app.Patch("/venues/:id", middleware.Protected, middleware.AdminOnly, PatchVenue)
		app.Delete("/venues/:id", middleware.Protected, middleware.AdminOnly, DeleteVenue)

		reqs := []struct {
			method string
			path   string
			body   string
		}{
			{"POST", "/venues", `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`},
			{"PUT", "/venues/1", `{"nama":"GBK","alamat":"Jl. Pintu Satu","kota":"Jakarta","kapasitas_total":5000}`},
			{"PATCH", "/venues/1", `{"kota":"Bandung"}`},
			{"DELETE", "/venues/1", ""},
		}

		for _, r := range reqs {
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			if r.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("%s %s without token = %d, expected 401", r.method, r.path, resp.StatusCode)
			}
		}
	})

	t.Run("AdminOnly enforces global admin roles", func(t *testing.T) {
		cases := []struct {
			name         string
			role         string
			method       string
			path         string
			body         string
			expectedCode int
		}{
			{"Customer POST forbidden 403", "customer", "POST", "/venues", `{}`, fiber.StatusForbidden},
			{"Organizer POST forbidden 403", "organizer", "POST", "/venues", `{}`, fiber.StatusForbidden},
			{"Organizer PATCH forbidden 403", "organizer", "PATCH", "/venues/1", `{}`, fiber.StatusForbidden},
			{"Customer DELETE forbidden 403", "customer", "DELETE", "/venues/1", "", fiber.StatusForbidden},
			{"Admin POST passes AdminOnly and hits validation 400", "admin", "POST", "/venues", `{}`, fiber.StatusBadRequest},
			{"Superadmin PATCH passes AdminOnly and hits validation 400", "superadmin", "PATCH", "/venues/1", `{}`, fiber.StatusBadRequest},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userRole", tc.role)
					return c.Next()
				})
				app.Post("/venues", middleware.AdminOnly, CreateVenue)
				app.Put("/venues/:id", middleware.AdminOnly, UpdateVenue)
				app.Patch("/venues/:id", middleware.AdminOnly, PatchVenue)
				app.Delete("/venues/:id", middleware.AdminOnly, DeleteVenue)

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
	})
}
