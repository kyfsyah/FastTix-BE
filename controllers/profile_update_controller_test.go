package controllers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
)

func TestUpdateProfileEndpoint(t *testing.T) {
	setupAppForUser := func(userID int, role string) *fiber.App {
		app := fiber.New()
		injectAuth := func(c *fiber.Ctx) error {
			if userID > 0 {
				c.Locals("userID", userID)
				c.Locals("userRole", role)
			}
			return c.Next()
		}
		app.Put("/api/profile", injectAuth, UpdateProfile)
		app.Patch("/api/profile", injectAuth, UpdateProfile)
		return app
	}

	t.Run("requires authentication", func(t *testing.T) {
		app := fiber.New()
		app.Put("/api/profile", middleware.Protected, UpdateProfile)
		app.Patch("/api/profile", middleware.Protected, UpdateProfile)

		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			req := httptest.NewRequest(method, "/api/profile", strings.NewReader(`{"nama":"Budi"}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("%s /api/profile failed: %v", method, err)
			}
			if resp.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("%s /api/profile without token = %d, expected 401", method, resp.StatusCode)
			}
		}
	})

	t.Run("rejects invalid JSON or blank nama", func(t *testing.T) {
		state := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {id: 10, nama: "Haza Lama", email: "haza@example.com", roleID: 3, roleName: "customer"},
			},
		}
		setupStubAvatarDB(t, state)
		app := setupAppForUser(10, "customer")

		badJSON := httptest.NewRequest(http.MethodPut, "/api/profile", strings.NewReader(`{bad`))
		badJSON.Header.Set("Content-Type", "application/json")
		respBad, _ := app.Test(badJSON)
		if respBad.StatusCode != fiber.StatusBadRequest {
			t.Errorf("invalid json = %d, expected 400", respBad.StatusCode)
		}

		for _, body := range []string{`{}`, `{"nama":"   "}`, `{"nama":""}`} {
			req := httptest.NewRequest(http.MethodPut, "/api/profile", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := app.Test(req)
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("body %s = %d, expected 400", body, resp.StatusCode)
			}
		}

		tooLong := `{"nama":"` + strings.Repeat("a", 151) + `"}`
		reqLong := httptest.NewRequest(http.MethodPut, "/api/profile", strings.NewReader(tooLong))
		reqLong.Header.Set("Content-Type", "application/json")
		respLong, _ := app.Test(reqLong)
		if respLong.StatusCode != fiber.StatusBadRequest {
			t.Errorf("151 chars nama = %d, expected 400", respLong.StatusCode)
		}

		if len(state.updatedUserIDs) != 0 {
			t.Errorf("expected no DB update on invalid input, got %v", state.updatedUserIDs)
		}
	})

	t.Run("updates only authenticated user's nama and ignores email/role/phone tampering", func(t *testing.T) {
		phone := "+628123456789"
		avatar := "https://demo.supabase.co/storage/v1/object/public/avatars/user-10/pic.png"
		state := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {
					id:        10,
					nama:      "Haza Lama",
					email:     "haza@example.com",
					noHP:      &phone,
					avatarURL: &avatar,
					roleID:    3,
					roleName:  "customer",
				},
			},
		}
		setupStubAvatarDB(t, state)

		app := setupAppForUser(10, "customer")
		payload := map[string]interface{}{
			"id":         999,
			"nama":       "  Haza Baru  ",
			"email":      "hacked@example.com",
			"no_hp":      "+628999999999",
			"role_id":    1,
			"role":       "superadmin",
			"avatar_url": "https://evil.example.com/a.png",
		}
		raw, _ := json.Marshal(payload)

		req := httptest.NewRequest(http.MethodPatch, "/api/profile", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("app.Test failed: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, string(b))
		}

		if state.users[10].nama != "Haza Baru" {
			t.Errorf("DB nama = %q, expected %q", state.users[10].nama, "Haza Baru")
		}
		if state.users[10].email != "haza@example.com" {
			t.Errorf("email mutated unexpectedly to %q", state.users[10].email)
		}
		if state.users[10].noHP == nil || *state.users[10].noHP != phone {
			t.Errorf("no_hp mutated unexpectedly to %v", state.users[10].noHP)
		}
		if state.users[10].roleName != "customer" {
			t.Errorf("role mutated unexpectedly to %q", state.users[10].roleName)
		}

		var parsed models.ProfileResponse
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		if parsed.User.Nama != "Haza Baru" {
			t.Errorf("response user.nama = %q, expected %q", parsed.User.Nama, "Haza Baru")
		}
		if parsed.User.Email != "haza@example.com" {
			t.Errorf("response user.email = %q, expected %q", parsed.User.Email, "haza@example.com")
		}
		if parsed.User.AvatarURL == nil || *parsed.User.AvatarURL != avatar {
			t.Errorf("response user.avatar_url = %v, expected %q", parsed.User.AvatarURL, avatar)
		}
	})

	t.Run("returns 404 when user missing and 500 on DB error", func(t *testing.T) {
		stateMissing := &stubAvatarDBState{users: map[int]*stubAvatarUserRow{}}
		setupStubAvatarDB(t, stateMissing)
		appMissing := setupAppForUser(404, "customer")
		reqMissing := httptest.NewRequest(http.MethodPut, "/api/profile", strings.NewReader(`{"nama":"Ada"}`))
		reqMissing.Header.Set("Content-Type", "application/json")
		respMissing, _ := appMissing.Test(reqMissing)
		if respMissing.StatusCode != fiber.StatusNotFound {
			t.Errorf("missing user status = %d, expected 404", respMissing.StatusCode)
		}

		stateErr := &stubAvatarDBState{
			users: map[int]*stubAvatarUserRow{
				10: {id: 10, nama: "Haza", email: "haza@example.com", roleID: 3, roleName: "customer"},
			},
			updateErr: errors.New("db write error"),
		}
		setupStubAvatarDB(t, stateErr)
		appErr := setupAppForUser(10, "customer")
		reqErr := httptest.NewRequest(http.MethodPut, "/api/profile", strings.NewReader(`{"nama":"Baru"}`))
		reqErr.Header.Set("Content-Type", "application/json")
		respErr, _ := appErr.Test(reqErr)
		if respErr.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("db error status = %d, expected 500", respErr.StatusCode)
		}
	})
}
