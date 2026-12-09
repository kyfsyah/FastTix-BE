package controllers

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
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

func TestOrganizerRegistrationInvitation_ValidationAndDBGuards(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("userID", 1)
		c.Locals("userRole", "admin")
		return c.Next()
	})
	app.Post("/organizer-registration-invitations", CreateOrganizerRegistrationInvitation)

	tests := []struct {
		name         string
		body         string
		expectedCode int
	}{
		{"invalid JSON returns 400", `{bad`, fiber.StatusBadRequest},
		{"empty email returns 400", `{"email":""}`, fiber.StatusBadRequest},
		{"whitespace email returns 400", `{"email":"   "}`, fiber.StatusBadRequest},
		{"invalid email format returns 400", `{"email":"not-an-email"}`, fiber.StatusBadRequest},
		{"valid email reaches DB guard 500", `{"email":"Organizer@Example.com"}`, fiber.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/organizer-registration-invitations", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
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

func TestOrganizerRegistrationInvitation_Authorization(t *testing.T) {
	savedDB := config.DB
	config.DB = nil
	defer func() { config.DB = savedDB }()

	t.Run("Protected rejects missing token", func(t *testing.T) {
		app := fiber.New()
		app.Post("/organizer-registration-invitations", middleware.Protected, middleware.AdminOnly, CreateOrganizerRegistrationInvitation)

		req := httptest.NewRequest("POST", "/organizer-registration-invitations", strings.NewReader(`{"email":"org@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("status = %d, expected 401", resp.StatusCode)
		}
	})

	t.Run("AdminOnly rejects customer/organizer and allows admin/superadmin", func(t *testing.T) {
		cases := []struct {
			name         string
			role         string
			expectedCode int
		}{
			{"Customer returns 403", "customer", fiber.StatusForbidden},
			{"Organizer returns 403", "organizer", fiber.StatusForbidden},
			{"Admin passes middleware and reaches DB guard 500", "admin", fiber.StatusInternalServerError},
			{"Superadmin passes middleware and reaches DB guard 500", "superadmin", fiber.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				app := fiber.New()
				app.Use(func(c *fiber.Ctx) error {
					c.Locals("userID", 1)
					c.Locals("userRole", tc.role)
					return c.Next()
				})
				app.Post("/organizer-registration-invitations", middleware.AdminOnly, CreateOrganizerRegistrationInvitation)

				req := httptest.NewRequest("POST", "/organizer-registration-invitations", strings.NewReader(`{"email":"org@example.com"}`))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req)
				if resp.StatusCode != tc.expectedCode {
					t.Errorf("[%s] status = %d, expected %d", tc.name, resp.StatusCode, tc.expectedCode)
				}
			})
		}
	})
}

type stubOrgInviteDBState struct {
	existingUserCount  int64
	pendingInviteCount int64
	insertErr          error
	storedTokenHash    string
	storedEmail        string
	revokedAfterFail   atomic.Bool

	inviteExists     bool
	inviteEmail      string
	inviteStatus     string
	inviteExpiresAt  time.Time
	queriedTokenHash string
}

var stubOrgInviteDriverCounter atomic.Int64

type stubOrgInviteDriver struct {
	state *stubOrgInviteDBState
}

func (d *stubOrgInviteDriver) Open(_ string) (driver.Conn, error) {
	return &stubOrgInviteConn{state: d.state}, nil
}

type stubOrgInviteConn struct {
	state *stubOrgInviteDBState
}

func (c *stubOrgInviteConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubOrgInviteConn) Close() error              { return nil }
func (c *stubOrgInviteConn) Begin() (driver.Tx, error) { return &stubVenueAreaTx{}, nil }

func (c *stubOrgInviteConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, `update "organizer_registration_invitations"`) {
		for _, a := range args {
			if s, ok := a.Value.(string); ok && s == "revoked" {
				c.state.revokedAfterFail.Store(true)
			}
		}
	}
	return driver.RowsAffected(1), nil
}

func (c *stubOrgInviteConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)
	if strings.Contains(qLower, "version()") {
		return &stubGenericRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}
	if strings.Contains(qLower, `from "users"`) && strings.Contains(qLower, "count(") {
		return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.existingUserCount}}}, nil
	}
	if strings.Contains(qLower, `from "organizer_registration_invitations"`) && strings.Contains(qLower, "count(") {
		return &stubGenericRows{cols: []string{"count"}, rows: [][]driver.Value{{c.state.pendingInviteCount}}}, nil
	}
	if strings.Contains(qLower, `from "organizer_registration_invitations"`) {
		if len(args) >= 1 {
			if h, ok := args[0].Value.(string); ok {
				c.state.queriedTokenHash = h
			}
		}
		if !c.state.inviteExists {
			return &stubGenericRows{cols: []string{"id"}}, nil
		}
		email := c.state.inviteEmail
		if email == "" {
			email = "organizer@example.com"
		}
		status := c.state.inviteStatus
		if status == "" {
			status = "pending"
		}
		expiresAt := c.state.inviteExpiresAt
		if expiresAt.IsZero() {
			expiresAt = time.Now().Add(24 * time.Hour)
		}
		return &stubGenericRows{
			cols: []string{"id", "email", "invited_by", "token_hash", "status", "expires_at", "created_at", "updated_at"},
			rows: [][]driver.Value{{int64(7), email, int64(1), c.state.queriedTokenHash, status, expiresAt, time.Now(), time.Now()}},
		}, nil
	}
	if strings.Contains(qLower, `insert into "organizer_registration_invitations"`) {
		if c.state.insertErr != nil {
			return nil, c.state.insertErr
		}
		if len(args) >= 3 {
			if email, ok := args[0].Value.(string); ok {
				c.state.storedEmail = email
			}
			if hash, ok := args[2].Value.(string); ok {
				c.state.storedTokenHash = hash
			}
		}
		return &stubGenericRows{cols: []string{"id"}, rows: [][]driver.Value{{int64(7)}}}, nil
	}
	return &stubGenericRows{cols: []string{"id"}}, nil
}

func setupStubOrgInviteDB(t *testing.T, state *stubOrgInviteDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_org_invite_pg_%d", stubOrgInviteDriverCounter.Add(1))
	sql.Register(driverName, &stubOrgInviteDriver{state: state})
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

func TestOrganizerRegistrationInvitation_WithStubDB(t *testing.T) {
	savedDB := config.DB
	origLoadSMTP := loadSMTPConfigFunc
	origSendEmail := sendHTMLEmailFunc
	defer func() {
		config.DB = savedDB
		loadSMTPConfigFunc = origLoadSMTP
		sendHTMLEmailFunc = origSendEmail
	}()

	validSMTP := func() (*config.SMTPConfig, error) {
		return &config.SMTPConfig{
			Host:        "smtp.example.com",
			Port:        587,
			Username:    "mailer@example.com",
			Password:    "super-secret-smtp-password",
			From:        "FastTix <no-reply@example.com>",
			FromAddress: "no-reply@example.com",
			FrontendURL: "https://app.fasttix.example.com",
		}, nil
	}

	t.Run("email already registered returns 409 and does not send email", func(t *testing.T) {
		setupStubOrgInviteDB(t, &stubOrgInviteDBState{existingUserCount: 1})
		emailCalled := false
		loadSMTPConfigFunc = validSMTP
		sendHTMLEmailFunc = func(_, _, _ string) error {
			emailCalled = true
			return nil
		}

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Post("/api/organizer-registration-invitations", CreateOrganizerRegistrationInvitation)

		req := httptest.NewRequest("POST", "/api/organizer-registration-invitations", strings.NewReader(`{"email":"existing@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusConflict {
			t.Errorf("status = %d, expected 409", resp.StatusCode)
		}
		if emailCalled {
			t.Errorf("email must not be sent when user email already exists")
		}
	})

	t.Run("duplicate pending invitation returns 409 and does not send email", func(t *testing.T) {
		setupStubOrgInviteDB(t, &stubOrgInviteDBState{pendingInviteCount: 1})
		emailCalled := false
		loadSMTPConfigFunc = validSMTP
		sendHTMLEmailFunc = func(_, _, _ string) error {
			emailCalled = true
			return nil
		}

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "superadmin")
			return c.Next()
		})
		app.Post("/api/organizer-registration-invitations", CreateOrganizerRegistrationInvitation)

		req := httptest.NewRequest("POST", "/api/organizer-registration-invitations", strings.NewReader(`{"email":"pending@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusConflict {
			t.Errorf("status = %d, expected 409", resp.StatusCode)
		}
		if emailCalled {
			t.Errorf("email must not be sent when pending invitation already exists")
		}
	})

	t.Run("database insert failure returns 500 and does not send email", func(t *testing.T) {
		setupStubOrgInviteDB(t, &stubOrgInviteDBState{insertErr: errors.New("connection reset")})
		emailCalled := false
		loadSMTPConfigFunc = validSMTP
		sendHTMLEmailFunc = func(_, _, _ string) error {
			emailCalled = true
			return nil
		}

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Post("/api/organizer-registration-invitations", CreateOrganizerRegistrationInvitation)

		req := httptest.NewRequest("POST", "/api/organizer-registration-invitations", strings.NewReader(`{"email":"neworg@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("status = %d, expected 500", resp.StatusCode)
		}
		if emailCalled {
			t.Errorf("email must not be sent when database insert fails")
		}
	})

	t.Run("email send failure returns 500 without leaking SMTP credentials and revokes pending invite", func(t *testing.T) {
		state := &stubOrgInviteDBState{}
		setupStubOrgInviteDB(t, state)
		loadSMTPConfigFunc = validSMTP
		sendHTMLEmailFunc = func(_, _, _ string) error {
			return errors.New("535 authentication failed for password super-secret-smtp-password")
		}

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 1)
			c.Locals("userRole", "admin")
			return c.Next()
		})
		app.Post("/api/organizer-registration-invitations", CreateOrganizerRegistrationInvitation)

		req := httptest.NewRequest("POST", "/api/organizer-registration-invitations", strings.NewReader(`{"email":"neworg@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req)
		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("status = %d, expected 500", resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(b), "super-secret-smtp-password") || strings.Contains(string(b), "535") {
			t.Errorf("response must not leak SMTP error/credentials: %s", string(b))
		}
		if !state.revokedAfterFail.Load() {
			t.Errorf("expected pending invitation to be revoked after email send failure")
		}
	})

	t.Run("success stores SHA-256 token hash, sends raw token in email, and hides token from JSON", func(t *testing.T) {
		state := &stubOrgInviteDBState{}
		setupStubOrgInviteDB(t, state)
		loadSMTPConfigFunc = validSMTP

		var sentTo, sentSubject, sentHTML string
		sendHTMLEmailFunc = func(to, subject, htmlBody string) error {
			sentTo = to
			sentSubject = subject
			sentHTML = htmlBody
			return nil
		}

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 42)
			c.Locals("userRole", "superadmin")
			return c.Next()
		})
		app.Post("/api/organizer-registration-invitations", CreateOrganizerRegistrationInvitation)

		req := httptest.NewRequest("POST", "/api/organizer-registration-invitations", strings.NewReader(`{"email":"  Organizer@Example.COM "}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusCreated {
			t.Fatalf("status = %d, expected 201, body = %s", resp.StatusCode, string(b))
		}

		if sentTo != "organizer@example.com" {
			t.Errorf("sentTo = %q, expected organizer@example.com", sentTo)
		}
		if sentSubject != organizerRegistrationInvitationSubject {
			t.Errorf("sentSubject = %q, expected %q", sentSubject, organizerRegistrationInvitationSubject)
		}

		tokenRegex := regexp.MustCompile(`https://app\.fasttix\.example\.com/organizer/register\?token=([a-f0-9]+)`)
		matches := tokenRegex.FindStringSubmatch(sentHTML)
		if len(matches) != 2 {
			t.Fatalf("expected invite link with hex token in HTML, got:\n%s", sentHTML)
		}
		rawToken, _ := url.QueryUnescape(matches[1])
		sum := sha256.Sum256([]byte(rawToken))
		expectedHash := hex.EncodeToString(sum[:])

		if state.storedEmail != "organizer@example.com" {
			t.Errorf("storedEmail = %q, expected organizer@example.com", state.storedEmail)
		}
		if state.storedTokenHash == "" || state.storedTokenHash == rawToken {
			t.Fatalf("storedTokenHash must be a non-empty hash, not raw token")
		}
		if state.storedTokenHash != expectedHash {
			t.Errorf("storedTokenHash = %q, expected SHA-256(%s) = %q", state.storedTokenHash, rawToken, expectedHash)
		}

		bodyStr := string(b)
		if strings.Contains(bodyStr, rawToken) || strings.Contains(bodyStr, expectedHash) || strings.Contains(bodyStr, "token_hash") {
			t.Errorf("JSON response must not expose raw token or token_hash: %s", bodyStr)
		}

		var parsed struct {
			Message string                                 `json:"message"`
			Data    models.OrganizerRegistrationInvitation `json:"data"`
		}
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatalf("failed unmarshaling response: %v", err)
		}
		if parsed.Data.Status != "pending" || parsed.Data.InvitedBy == nil || *parsed.Data.InvitedBy != 42 {
			t.Errorf("unexpected invitation data: %+v", parsed.Data)
		}
	})
}

func TestValidateOrganizerRegistrationInvitation(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	validToken := strings.Repeat("a1", 32) // 64 hex chars
	sum := sha256.Sum256([]byte(validToken))
	expectedHash := hex.EncodeToString(sum[:])

	t.Run("empty and invalid token format return 400", func(t *testing.T) {
		config.DB = nil
		app := fiber.New()
		app.Get("/api/organizer-registration-invitations/validate", ValidateOrganizerRegistrationInvitation)

		badPaths := []string{
			"/api/organizer-registration-invitations/validate",
			"/api/organizer-registration-invitations/validate?token=",
			"/api/organizer-registration-invitations/validate?token=short",
			"/api/organizer-registration-invitations/validate?token=" + strings.Repeat("z1", 32), // non-hex
		}
		for _, p := range badPaths {
			resp, err := app.Test(httptest.NewRequest("GET", p, nil))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("GET %s = %d, expected 400", p, resp.StatusCode)
			}
		}
	})

	t.Run("token lookup states and hash matching", func(t *testing.T) {
		cases := []struct {
			name            string
			state           *stubOrgInviteDBState
			expectedCode    int
			expectedMsgPart string
		}{
			{
				name:            "token not found returns 404",
				state:           &stubOrgInviteDBState{inviteExists: false},
				expectedCode:    fiber.StatusNotFound,
				expectedMsgPart: "tidak ditemukan",
			},
			{
				name: "valid pending non-expired token returns 200",
				state: &stubOrgInviteDBState{
					inviteExists:    true,
					inviteEmail:     "neworg@example.com",
					inviteStatus:    "pending",
					inviteExpiresAt: time.Now().Add(2 * time.Hour),
				},
				expectedCode:    fiber.StatusOK,
				expectedMsgPart: "Undangan valid",
			},
			{
				name: "pending token with past expires_at returns 410",
				state: &stubOrgInviteDBState{
					inviteExists:    true,
					inviteEmail:     "neworg@example.com",
					inviteStatus:    "pending",
					inviteExpiresAt: time.Now().Add(-1 * time.Minute),
				},
				expectedCode:    fiber.StatusGone,
				expectedMsgPart: "kedaluwarsa",
			},
			{
				name: "expired status returns 410",
				state: &stubOrgInviteDBState{
					inviteExists:    true,
					inviteStatus:    "expired",
					inviteExpiresAt: time.Now().Add(2 * time.Hour),
				},
				expectedCode:    fiber.StatusGone,
				expectedMsgPart: "kedaluwarsa",
			},
			{
				name: "accepted invitation returns 409",
				state: &stubOrgInviteDBState{
					inviteExists:    true,
					inviteStatus:    "accepted",
					inviteExpiresAt: time.Now().Add(2 * time.Hour),
				},
				expectedCode:    fiber.StatusConflict,
				expectedMsgPart: "sudah digunakan",
			},
			{
				name: "revoked invitation returns 410",
				state: &stubOrgInviteDBState{
					inviteExists:    true,
					inviteStatus:    "revoked",
					inviteExpiresAt: time.Now().Add(2 * time.Hour),
				},
				expectedCode:    fiber.StatusGone,
				expectedMsgPart: "dicabut",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupStubOrgInviteDB(t, tc.state)

				app := fiber.New()
				// Public route: no auth middleware or Authorization header
				app.Get("/api/organizer-registration-invitations/validate", ValidateOrganizerRegistrationInvitation)

				resp, err := app.Test(httptest.NewRequest("GET", "/api/organizer-registration-invitations/validate?token="+validToken, nil))
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				bodyBytes, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != tc.expectedCode {
					t.Fatalf("status = %d, expected %d, body = %s", resp.StatusCode, tc.expectedCode, string(bodyBytes))
				}

				if tc.state.queriedTokenHash != expectedHash {
					t.Errorf("queriedTokenHash = %q, expected SHA-256 = %q", tc.state.queriedTokenHash, expectedHash)
				}

				bodyStr := string(bodyBytes)
				if strings.Contains(bodyStr, validToken) || strings.Contains(bodyStr, expectedHash) || strings.Contains(bodyStr, "token_hash") {
					t.Errorf("response must not expose raw token or token_hash: %s", bodyStr)
				}
				if !strings.Contains(bodyStr, tc.expectedMsgPart) {
					t.Errorf("expected response body to contain %q, got %s", tc.expectedMsgPart, bodyStr)
				}

				if tc.expectedCode == fiber.StatusOK {
					var parsed validateOrganizerInvitationResponse
					if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
						t.Fatalf("unmarshal error: %v", err)
					}
					if parsed.Data == nil || parsed.Data.Email != "neworg@example.com" || parsed.Data.Status != "pending" {
						t.Errorf("unexpected validate data: %+v", parsed.Data)
					}
				}
			})
		}
	})
}
