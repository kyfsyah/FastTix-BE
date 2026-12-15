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
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fasttix-backend/config"
	"fasttix-backend/middleware"
	"fasttix-backend/models"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type stubPasswordUser struct {
	ID        int
	Nama      string
	Email     string
	Password  string
	NoHP      string
	RoleID    int
	RoleName  string
	UpdatedAt time.Time
}

type stubPasswordRefreshToken struct {
	ID        int64
	UserID    int
	TokenHash string
	ExpiresAt time.Time
	RevokedAt *time.Time
}

type stubPasswordDBState struct {
	otpLock sync.Mutex
	mu      sync.Mutex

	users         map[int]*stubPasswordUser
	otps          []*models.PasswordResetOTP
	refreshTokens []*stubPasswordRefreshToken
	nextOTPID     int64
	nextTokenID   int64

	updateUserErr error
	commitCount   atomic.Int64
	rollbackCount atomic.Int64
}

func newStubPasswordDBState() *stubPasswordDBState {
	return &stubPasswordDBState{
		users:       make(map[int]*stubPasswordUser),
		nextOTPID:   1,
		nextTokenID: 1,
	}
}

var (
	stubPasswordDriverCounter atomic.Int64
	reSetAssignment           = regexp.MustCompile(`"([a-z_]+)"\s*=\s*\$(\d+)`)
	reWhereIDArg              = regexp.MustCompile(`\bid\s*=\s*\$(\d+)`)
	reWhereUserIDArg          = regexp.MustCompile(`\buser_id\s*=\s*\$(\d+)`)
)

type stubPasswordDriver struct {
	state *stubPasswordDBState
}

func (d *stubPasswordDriver) Open(_ string) (driver.Conn, error) {
	return &stubPasswordConn{state: d.state}, nil
}

type stubPasswordConn struct {
	state        *stubPasswordDBState
	holdsOTPLock bool
}

func (c *stubPasswordConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *stubPasswordConn) Close() error {
	if c.holdsOTPLock {
		c.holdsOTPLock = false
		c.state.otpLock.Unlock()
	}
	return nil
}

func (c *stubPasswordConn) Begin() (driver.Tx, error) {
	return &stubPasswordTx{conn: c}, nil
}

type stubPasswordTx struct {
	conn *stubPasswordConn
}

func (tx *stubPasswordTx) Commit() error {
	tx.conn.state.commitCount.Add(1)
	if tx.conn.holdsOTPLock {
		tx.conn.holdsOTPLock = false
		tx.conn.state.otpLock.Unlock()
	}
	return nil
}

func (tx *stubPasswordTx) Rollback() error {
	tx.conn.state.rollbackCount.Add(1)
	if tx.conn.holdsOTPLock {
		tx.conn.holdsOTPLock = false
		tx.conn.state.otpLock.Unlock()
	}
	return nil
}

func extractNamedValueByPlaceholder(args []driver.NamedValue, placeholderNum int) (driver.Value, bool) {
	idx := placeholderNum - 1
	if idx < 0 || idx >= len(args) {
		return nil, false
	}
	return args[idx].Value, true
}

func extractIntFromDriverValue(v driver.Value) (int, bool) {
	switch n := v.(type) {
	case int64:
		return int(n), true
	case int32:
		return int(n), true
	case int:
		return n, true
	default:
		return 0, false
	}
}

func extractInt64FromDriverValue(v driver.Value) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int:
		return int64(n), true
	default:
		return 0, false
	}
}

func parseSetColumns(query string, args []driver.NamedValue) map[string]driver.Value {
	qLower := strings.ToLower(query)
	setIdx := strings.Index(qLower, " set ")
	if setIdx < 0 {
		return nil
	}
	rest := qLower[setIdx+5:]
	if whereIdx := strings.Index(rest, " where "); whereIdx >= 0 {
		rest = rest[:whereIdx]
	}

	cols := make(map[string]driver.Value)
	for _, m := range reSetAssignment.FindAllStringSubmatch(rest, -1) {
		pNum, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		if val, ok := extractNamedValueByPlaceholder(args, pNum); ok {
			cols[m[1]] = val
		}
	}
	return cols
}

func parseWhereClauseArg(re *regexp.Regexp, query string, args []driver.NamedValue) (driver.Value, bool) {
	qLower := strings.ToLower(query)
	whereIdx := strings.Index(qLower, " where ")
	if whereIdx < 0 {
		return nil, false
	}
	wherePart := qLower[whereIdx+7:]
	m := re.FindStringSubmatch(wherePart)
	if len(m) < 2 {
		return nil, false
	}
	pNum, err := strconv.Atoi(m[1])
	if err != nil {
		return nil, false
	}
	return extractNamedValueByPlaceholder(args, pNum)
}

func (c *stubPasswordConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	qLower := strings.ToLower(query)
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `update "users"`) {
		if c.state.updateUserErr != nil {
			return nil, c.state.updateUserErr
		}
		cols := parseSetColumns(query, args)
		rawID, ok := parseWhereClauseArg(reWhereIDArg, query, args)
		if !ok {
			return driver.RowsAffected(0), nil
		}
		userID, ok := extractIntFromDriverValue(rawID)
		if !ok {
			return driver.RowsAffected(0), nil
		}
		u, exists := c.state.users[userID]
		if !exists {
			return driver.RowsAffected(0), nil
		}
		if pwd, hasPwd := cols["password"].(string); hasPwd {
			u.Password = pwd
		}
		if updatedAt, hasUpd := cols["updated_at"].(time.Time); hasUpd {
			u.UpdatedAt = updatedAt
		}
		return driver.RowsAffected(1), nil
	}

	if strings.Contains(qLower, `update "password_reset_otps"`) {
		cols := parseSetColumns(query, args)
		requireUnused := strings.Contains(qLower, "used_at is null")
		var affected int64

		if rawID, ok := parseWhereClauseArg(reWhereIDArg, query, args); ok {
			targetID, _ := extractInt64FromDriverValue(rawID)
			for _, rec := range c.state.otps {
				if rec.ID != targetID {
					continue
				}
				if requireUnused && rec.UsedAt != nil {
					continue
				}
				if attemptsVal, hasAttempts := cols["attempts"]; hasAttempts {
					if a, ok := extractIntFromDriverValue(attemptsVal); ok {
						rec.Attempts = a
					}
				}
				if usedAtVal, hasUsedAt := cols["used_at"].(time.Time); hasUsedAt {
					tCopy := usedAtVal
					rec.UsedAt = &tCopy
				}
				affected++
			}
			return driver.RowsAffected(affected), nil
		}

		if rawUserID, ok := parseWhereClauseArg(reWhereUserIDArg, query, args); ok {
			targetUserID, _ := extractIntFromDriverValue(rawUserID)
			for _, rec := range c.state.otps {
				if rec.UserID != targetUserID {
					continue
				}
				if requireUnused && rec.UsedAt != nil {
					continue
				}
				if usedAtVal, hasUsedAt := cols["used_at"].(time.Time); hasUsedAt {
					tCopy := usedAtVal
					rec.UsedAt = &tCopy
				}
				affected++
			}
			return driver.RowsAffected(affected), nil
		}
	}

	if strings.Contains(qLower, `update "refresh_tokens"`) {
		cols := parseSetColumns(query, args)
		rawUserID, ok := parseWhereClauseArg(reWhereUserIDArg, query, args)
		if !ok {
			return driver.RowsAffected(0), nil
		}
		targetUserID, _ := extractIntFromDriverValue(rawUserID)
		requireActive := strings.Contains(qLower, "revoked_at is null")
		revokedAtVal, _ := cols["revoked_at"].(time.Time)

		var affected int64
		for _, tok := range c.state.refreshTokens {
			if tok.UserID != targetUserID {
				continue
			}
			if requireActive && tok.RevokedAt != nil {
				continue
			}
			tCopy := revokedAtVal
			tok.RevokedAt = &tCopy
			affected++
		}
		return driver.RowsAffected(affected), nil
	}

	return driver.RowsAffected(1), nil
}

func (c *stubPasswordConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qLower := strings.ToLower(query)

	if strings.Contains(qLower, "version()") {
		return &stubPasswordRows{cols: []string{"version"}, rows: [][]driver.Value{{"PostgreSQL 15.0"}}}, nil
	}

	if strings.Contains(qLower, `from "password_reset_otps"`) && strings.Contains(qLower, "for update") {
		if !c.holdsOTPLock {
			c.state.otpLock.Lock()
			c.holdsOTPLock = true
		}
	}

	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(qLower, `insert into "password_reset_otps"`) {
		userID, _ := extractIntFromDriverValue(args[0].Value)
		otpHash, _ := args[1].Value.(string)
		expiresAt, _ := args[2].Value.(time.Time)
		attempts, _ := extractIntFromDriverValue(args[3].Value)
		var usedAt *time.Time
		if len(args) > 4 {
			if tVal, ok := args[4].Value.(time.Time); ok {
				tCopy := tVal
				usedAt = &tCopy
			}
		}
		createdAt := time.Now().UTC()
		if len(args) > 5 {
			if tVal, ok := args[5].Value.(time.Time); ok {
				createdAt = tVal
			}
		}
		newID := c.state.nextOTPID
		c.state.nextOTPID++
		c.state.otps = append(c.state.otps, &models.PasswordResetOTP{
			ID:        newID,
			UserID:    userID,
			OTPHash:   otpHash,
			ExpiresAt: expiresAt,
			Attempts:  attempts,
			UsedAt:    usedAt,
			CreatedAt: createdAt,
		})
		return &stubPasswordRows{cols: []string{"id"}, rows: [][]driver.Value{{newID}}}, nil
	}

	if strings.Contains(qLower, `insert into "refresh_tokens"`) {
		userID, _ := extractIntFromDriverValue(args[0].Value)
		tokenHash, _ := args[1].Value.(string)
		expiresAt, _ := args[2].Value.(time.Time)
		var revokedAt *time.Time
		if len(args) > 3 {
			if tVal, ok := args[3].Value.(time.Time); ok {
				tCopy := tVal
				revokedAt = &tCopy
			}
		}
		newID := c.state.nextTokenID
		c.state.nextTokenID++
		c.state.refreshTokens = append(c.state.refreshTokens, &stubPasswordRefreshToken{
			ID:        newID,
			UserID:    userID,
			TokenHash: tokenHash,
			ExpiresAt: expiresAt,
			RevokedAt: revokedAt,
		})
		return &stubPasswordRows{cols: []string{"id"}, rows: [][]driver.Value{{newID}}}, nil
	}

	if strings.Contains(qLower, `from "users"`) || strings.Contains(qLower, `from users`) {
		var matched *stubPasswordUser
		if strings.Contains(qLower, "lower(") && len(args) >= 1 {
			emailArg, _ := args[0].Value.(string)
			for _, u := range c.state.users {
				if strings.EqualFold(u.Email, emailArg) {
					matched = u
					break
				}
			}
		} else if len(args) >= 1 {
			if idArg, ok := extractIntFromDriverValue(args[0].Value); ok {
				matched = c.state.users[idArg]
			}
		}

		if strings.Contains(qLower, "join roles") {
			cols := []string{"id", "nama", "email", "password", "no_hp", "role_id", "role"}
			if matched == nil {
				return &stubPasswordRows{cols: cols}, nil
			}
			return &stubPasswordRows{
				cols: cols,
				rows: [][]driver.Value{{
					int64(matched.ID),
					matched.Nama,
					matched.Email,
					matched.Password,
					matched.NoHP,
					int64(matched.RoleID),
					matched.RoleName,
				}},
			}, nil
		}

		if strings.Contains(qLower, "select id, password") || (strings.Contains(qLower, `"password"`) && !strings.Contains(qLower, `"email"`)) {
			cols := []string{"id", "password"}
			if matched == nil {
				return &stubPasswordRows{cols: cols}, nil
			}
			return &stubPasswordRows{
				cols: cols,
				rows: [][]driver.Value{{int64(matched.ID), matched.Password}},
			}, nil
		}

		if strings.Contains(qLower, "nama") && strings.Contains(qLower, "email") {
			cols := []string{"id", "nama", "email"}
			if matched == nil {
				return &stubPasswordRows{cols: cols}, nil
			}
			return &stubPasswordRows{
				cols: cols,
				rows: [][]driver.Value{{int64(matched.ID), matched.Nama, matched.Email}},
			}, nil
		}

		cols := []string{"id", "email"}
		if matched == nil {
			return &stubPasswordRows{cols: cols}, nil
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{int64(matched.ID), matched.Email}},
		}, nil
	}

	if strings.Contains(qLower, `from "password_reset_otps"`) {
		cols := []string{"id", "user_id", "otp_hash", "expires_at", "attempts", "used_at", "created_at"}
		targetUserID := 0
		if len(args) >= 1 {
			targetUserID, _ = extractIntFromDriverValue(args[0].Value)
		}

		var latest *models.PasswordResetOTP
		for _, rec := range c.state.otps {
			if rec.UserID != targetUserID {
				continue
			}
			if latest == nil ||
				rec.CreatedAt.After(latest.CreatedAt) ||
				(rec.CreatedAt.Equal(latest.CreatedAt) && rec.ID > latest.ID) {
				latest = rec
			}
		}
		if latest == nil {
			return &stubPasswordRows{cols: cols}, nil
		}

		var usedAtVal driver.Value
		if latest.UsedAt != nil {
			usedAtVal = *latest.UsedAt
		}
		return &stubPasswordRows{
			cols: cols,
			rows: [][]driver.Value{{
				latest.ID,
				int64(latest.UserID),
				latest.OTPHash,
				latest.ExpiresAt,
				int64(latest.Attempts),
				usedAtVal,
				latest.CreatedAt,
			}},
		}, nil
	}

	return &stubPasswordRows{cols: []string{"id"}}, nil
}

type stubPasswordRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubPasswordRows) Columns() []string { return r.cols }
func (r *stubPasswordRows) Close() error      { return nil }
func (r *stubPasswordRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func setupStubPasswordDB(t *testing.T, state *stubPasswordDBState) {
	t.Helper()
	driverName := fmt.Sprintf("stub_password_pg_%d", stubPasswordDriverCounter.Add(1))
	sql.Register(driverName, &stubPasswordDriver{state: state})
	sqlDB, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("failed opening stub sql DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(5)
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

func mustHashPassword(t *testing.T, raw string) string {
	t.Helper()
	hashed, err := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("failed hashing fixture password: %v", err)
	}
	return string(hashed)
}

func extractSixDigitOTPFromEmailHTML(t *testing.T, htmlBody string) string {
	t.Helper()
	re := regexp.MustCompile(`>(\d{6})<`)
	m := re.FindStringSubmatch(htmlBody)
	if len(m) < 2 {
		t.Fatalf("expected 6-digit OTP inside email HTML, got: %s", htmlBody)
	}
	return m[1]
}

func validTestSMTPConfig() (*config.SMTPConfig, error) {
	return &config.SMTPConfig{
		Host:        "smtp.example.com",
		Port:        587,
		Username:    "mailer@example.com",
		Password:    "dummy-smtp-password",
		From:        "FastTix <no-reply@example.com>",
		FromAddress: "no-reply@example.com",
		FrontendURL: "https://app.fasttix.example.com",
	}, nil
}

func TestChangePassword(t *testing.T) {
	savedDB := config.DB
	defer func() { config.DB = savedDB }()

	t.Run("user tidak login ditolak dengan 401 oleh middleware Protected", func(t *testing.T) {
		t.Setenv("JWT_SECRET", "test-jwt-secret-key-for-unit-tests")
		config.DB = nil

		app := fiber.New()
		app.Post("/api/change-password", middleware.Protected, ChangePassword)

		req := httptest.NewRequest(http.MethodPost, "/api/change-password", strings.NewReader(`{
			"current_password":"OldPassword123!",
			"new_password":"NewPassword123!",
			"confirm_password":"NewPassword123!"
		}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, -1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("status = %d, expected 401", resp.StatusCode)
		}
	})

	t.Run("password baru dan konfirmasi tidak sama ditolak dengan 400", func(t *testing.T) {
		state := newStubPasswordDBState()
		state.users[10] = &stubPasswordUser{
			ID:       10,
			Email:    "customer@example.com",
			Password: mustHashPassword(t, "OldPassword123!"),
		}
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Post("/api/change-password", ChangePassword)

		req := httptest.NewRequest(http.MethodPost, "/api/change-password", strings.NewReader(`{
			"current_password":"OldPassword123!",
			"new_password":"NewPassword123!",
			"confirm_password":"DifferentPassword123!"
		}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, -1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("status = %d, expected 400", resp.StatusCode)
		}
		if err := bcrypt.CompareHashAndPassword([]byte(state.users[10].Password), []byte("OldPassword123!")); err != nil {
			t.Errorf("password should remain unchanged after mismatch rejection")
		}
	})

	t.Run("password lama salah ditolak dan tidak mengubah password maupun refresh token", func(t *testing.T) {
		state := newStubPasswordDBState()
		state.users[10] = &stubPasswordUser{
			ID:       10,
			Email:    "customer@example.com",
			Password: mustHashPassword(t, "OldPassword123!"),
		}
		state.refreshTokens = append(state.refreshTokens, &stubPasswordRefreshToken{
			ID:        1,
			UserID:    10,
			TokenHash: "active-token-hash",
			ExpiresAt: time.Now().Add(24 * time.Hour),
		})
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Post("/api/change-password", ChangePassword)

		req := httptest.NewRequest(http.MethodPost, "/api/change-password", strings.NewReader(`{
			"current_password":"WrongOldPassword!",
			"new_password":"NewPassword123!",
			"confirm_password":"NewPassword123!"
		}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, -1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("status = %d, expected 400", resp.StatusCode)
		}
		if err := bcrypt.CompareHashAndPassword([]byte(state.users[10].Password), []byte("OldPassword123!")); err != nil {
			t.Errorf("old password should still match when change rejected")
		}
		if state.refreshTokens[0].RevokedAt != nil {
			t.Errorf("active refresh token must not be revoked on failed password change")
		}
	})

	t.Run("password lama benar berhasil memperbarui password user JWT sendiri dan mencabut refresh token", func(t *testing.T) {
		state := newStubPasswordDBState()
		state.users[10] = &stubPasswordUser{
			ID:       10,
			Nama:     "Customer Satu",
			Email:    "customer@example.com",
			Password: mustHashPassword(t, "OldPassword123!"),
			RoleID:   4,
			RoleName: "customer",
		}
		state.users[20] = &stubPasswordUser{
			ID:       20,
			Nama:     "User Lain",
			Email:    "other@example.com",
			Password: mustHashPassword(t, "OtherUserPass123!"),
			RoleID:   4,
			RoleName: "customer",
		}
		state.refreshTokens = append(state.refreshTokens,
			&stubPasswordRefreshToken{
				ID:        1,
				UserID:    10,
				TokenHash: "token-user-10",
				ExpiresAt: time.Now().Add(24 * time.Hour),
			},
			&stubPasswordRefreshToken{
				ID:        2,
				UserID:    20,
				TokenHash: "token-user-20",
				ExpiresAt: time.Now().Add(24 * time.Hour),
			},
		)
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("userID", 10)
			c.Locals("userRole", "customer")
			return c.Next()
		})
		app.Post("/api/change-password", ChangePassword)

		// Sertakan user_id palsu di payload untuk memastikan backend mengabaikannya.
		req := httptest.NewRequest(http.MethodPost, "/api/change-password", strings.NewReader(`{
			"user_id":20,
			"current_password":"OldPassword123!",
			"new_password":"NewPassword123!",
			"confirm_password":"NewPassword123!"
		}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, -1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		bodyStr := string(bodyBytes)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, bodyStr)
		}
		if strings.Contains(bodyStr, "NewPassword123!") || strings.Contains(bodyStr, "OldPassword123!") || strings.Contains(bodyStr, "$2a$") || strings.Contains(bodyStr, "$2b$") {
			t.Errorf("response must never expose plaintext password or hash: %s", bodyStr)
		}

		if err := bcrypt.CompareHashAndPassword([]byte(state.users[10].Password), []byte("NewPassword123!")); err != nil {
			t.Errorf("expected user 10 password to be updated with new bcrypt hash: %v", err)
		}
		if err := bcrypt.CompareHashAndPassword([]byte(state.users[20].Password), []byte("OtherUserPass123!")); err != nil {
			t.Errorf("expected user 20 password to stay untouched")
		}
		if state.refreshTokens[0].RevokedAt == nil {
			t.Errorf("expected active refresh token of user 10 to be revoked")
		}
		if state.refreshTokens[1].RevokedAt != nil {
			t.Errorf("expected refresh token of user 20 to remain active")
		}
	})
}

func TestForgotPasswordAndResetOTP(t *testing.T) {
	savedDB := config.DB
	origLoadSMTP := loadSMTPConfigFunc
	origSendEmail := sendHTMLEmailFunc
	origNow := passwordNowFunc
	defer func() {
		config.DB = savedDB
		loadSMTPConfigFunc = origLoadSMTP
		sendHTMLEmailFunc = origSendEmail
		passwordNowFunc = origNow
		resetOTPEmailLimiter.Reset()
	}()

	t.Run("1. permintaan OTP berhasil menyimpan hash OTP dengan TTL 5 menit dan mengirim email tanpa membocorkan OTP di response", func(t *testing.T) {
		resetOTPEmailLimiter.Reset()
		fixedNow := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Nama:     "Siti Customer",
			Email:    "customer@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		oldTime := fixedNow.Add(-10 * time.Minute)
		state.otps = append(state.otps, &models.PasswordResetOTP{
			ID:        99,
			UserID:    1,
			OTPHash:   hashPasswordResetOTP(1, "111111"),
			ExpiresAt: fixedNow.Add(2 * time.Minute),
			CreatedAt: oldTime,
		})
		state.nextOTPID = 100
		setupStubPasswordDB(t, state)

		var sentTo, sentSubject, sentHTML string
		loadSMTPConfigFunc = validTestSMTPConfig
		sendHTMLEmailFunc = func(to, subject, htmlBody string) error {
			sentTo = to
			sentSubject = subject
			sentHTML = htmlBody
			return nil
		}

		app := fiber.New()
		app.Post("/api/forgot-password", ForgotPassword)

		req := httptest.NewRequest(http.MethodPost, "/api/forgot-password", strings.NewReader(`{"email":"  CUSTOMER@Example.com "}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, -1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		bodyStr := string(bodyBytes)

		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, expected 200, body = %s", resp.StatusCode, bodyStr)
		}
		if sentTo != "customer@example.com" || sentSubject == "" {
			t.Fatalf("unexpected email target=%q subject=%q", sentTo, sentSubject)
		}

		otpCode := extractSixDigitOTPFromEmailHTML(t, sentHTML)
		if strings.Contains(bodyStr, otpCode) {
			t.Errorf("API response must never leak raw OTP code: %s", bodyStr)
		}

		if len(state.otps) != 2 {
			t.Fatalf("expected old OTP + new OTP in store, got %d", len(state.otps))
		}
		if state.otps[0].UsedAt == nil {
			t.Errorf("previous active OTP must be marked used_at when requesting new OTP")
		}
		newOTP := state.otps[1]
		if newOTP.OTPHash == otpCode {
			t.Errorf("OTP must not be stored in plaintext")
		}
		if newOTP.OTPHash != hashPasswordResetOTP(1, otpCode) {
			t.Errorf("stored OTP hash does not match expected SHA-256 hash")
		}
		if !newOTP.ExpiresAt.Equal(fixedNow.Add(5 * time.Minute)) {
			t.Errorf("expires_at = %v, expected %v", newOTP.ExpiresAt, fixedNow.Add(5*time.Minute))
		}
	})

	t.Run("2. email tidak terdaftar tetap mendapatkan response generik identik dan tidak mengirim email", func(t *testing.T) {
		resetOTPEmailLimiter.Reset()
		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Nama:     "Ada",
			Email:    "registered@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		setupStubPasswordDB(t, state)

		emailCount := 0
		loadSMTPConfigFunc = validTestSMTPConfig
		sendHTMLEmailFunc = func(_, _, _ string) error {
			emailCount++
			return nil
		}

		app := fiber.New()
		app.Post("/api/forgot-password", ForgotPassword)

		reqReg := httptest.NewRequest(http.MethodPost, "/api/forgot-password", strings.NewReader(`{"email":"registered@example.com"}`))
		reqReg.Header.Set("Content-Type", "application/json")
		respReg, _ := app.Test(reqReg, -1)
		bodyReg, _ := io.ReadAll(respReg.Body)

		reqUnreg := httptest.NewRequest(http.MethodPost, "/api/forgot-password", strings.NewReader(`{"email":"unknown@example.com"}`))
		reqUnreg.Header.Set("Content-Type", "application/json")
		respUnreg, _ := app.Test(reqUnreg, -1)
		bodyUnreg, _ := io.ReadAll(respUnreg.Body)

		if respReg.StatusCode != fiber.StatusOK || respUnreg.StatusCode != fiber.StatusOK {
			t.Fatalf("expected 200 for both, got reg=%d unreg=%d", respReg.StatusCode, respUnreg.StatusCode)
		}
		if string(bodyReg) != string(bodyUnreg) {
			t.Errorf("generic responses differ! reg=%s unreg=%s", string(bodyReg), string(bodyUnreg))
		}
		if emailCount != 1 {
			t.Errorf("expected exactly 1 email sent (for registered user only), got %d", emailCount)
		}
		if len(state.otps) != 1 {
			t.Errorf("expected no OTP row created for unregistered email, got %d", len(state.otps))
		}
	})

	t.Run("pembatasan permintaan OTP berulang bekerja identik untuk email terdaftar dan tidak terdaftar", func(t *testing.T) {
		resetOTPEmailLimiter.Reset()
		fixedNow := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Email:    "spam@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		setupStubPasswordDB(t, state)
		loadSMTPConfigFunc = validTestSMTPConfig
		sendHTMLEmailFunc = func(_, _, _ string) error { return nil }

		app := fiber.New()
		app.Post("/api/forgot-password", ForgotPassword)

		for _, targetEmail := range []string{"spam@example.com", "nonexistent@example.com"} {
			for i := 1; i <= forgotPasswordOTPEmailMaxReq; i++ {
				req := httptest.NewRequest(http.MethodPost, "/api/forgot-password", strings.NewReader(fmt.Sprintf(`{"email":%q}`, targetEmail)))
				req.Header.Set("Content-Type", "application/json")
				resp, _ := app.Test(req, -1)
				if resp.StatusCode != fiber.StatusOK {
					t.Fatalf("attempt %d for %s: expected 200, got %d", i, targetEmail, resp.StatusCode)
				}
			}
			req4 := httptest.NewRequest(http.MethodPost, "/api/forgot-password", strings.NewReader(fmt.Sprintf(`{"email":%q}`, targetEmail)))
			req4.Header.Set("Content-Type", "application/json")
			resp4, _ := app.Test(req4, -1)
			if resp4.StatusCode != fiber.StatusTooManyRequests {
				t.Errorf("4th request for %s expected 429, got %d", targetEmail, resp4.StatusCode)
			}
		}
	})

	t.Run("3. OTP salah ditolak dan menambah attempts di database", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		oldHash := mustHashPassword(t, "OldPass123!")
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Email:    "customer@example.com",
			Password: oldHash,
		}
		state.otps = append(state.otps, &models.PasswordResetOTP{
			ID:        1,
			UserID:    1,
			OTPHash:   hashPasswordResetOTP(1, "654321"),
			ExpiresAt: fixedNow.Add(5 * time.Minute),
			Attempts:  0,
			CreatedAt: fixedNow,
		})
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Post("/api/reset-password", ResetPassword)

		req := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(`{
			"email":"customer@example.com",
			"otp":"000000",
			"new_password":"NewPassword123!",
			"confirm_password":"NewPassword123!"
		}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req, -1)
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("status = %d, expected 400", resp.StatusCode)
		}
		if state.otps[0].Attempts != 1 {
			t.Errorf("expected attempts incremented to 1, got %d", state.otps[0].Attempts)
		}
		if state.commitCount.Load() != 1 {
			t.Errorf("expected transaction to commit attempts increment, commitCount=%d", state.commitCount.Load())
		}
		if state.users[1].Password != oldHash {
			t.Errorf("password must remain unchanged on wrong OTP")
		}
	})

	t.Run("4. OTP kedaluwarsa ditolak", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 15, 12, 10, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Email:    "customer@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		state.otps = append(state.otps, &models.PasswordResetOTP{
			ID:        1,
			UserID:    1,
			OTPHash:   hashPasswordResetOTP(1, "123456"),
			ExpiresAt: fixedNow.Add(-1 * time.Second),
			CreatedAt: fixedNow.Add(-5 * time.Minute),
		})
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Post("/api/reset-password", ResetPassword)

		req := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(`{
			"email":"customer@example.com",
			"otp":"123456",
			"new_password":"NewPassword123!",
			"confirm_password":"NewPassword123!"
		}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req, -1)
		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("status = %d, expected 400, body = %s", resp.StatusCode, string(bodyBytes))
		}
		if !strings.Contains(strings.ToLower(string(bodyBytes)), "kedaluwarsa") {
			t.Errorf("expected expiry message, got %s", string(bodyBytes))
		}
	})

	t.Run("5. OTP salah berulang mencapai batas percobaan dan mengunci OTP", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 15, 12, 15, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Email:    "customer@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		state.otps = append(state.otps, &models.PasswordResetOTP{
			ID:        1,
			UserID:    1,
			OTPHash:   hashPasswordResetOTP(1, "987654"),
			ExpiresAt: fixedNow.Add(5 * time.Minute),
			CreatedAt: fixedNow,
		})
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Post("/api/reset-password", ResetPassword)

		for attempt := 1; attempt <= maxPasswordResetOTPAttempts; attempt++ {
			req := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(`{
				"email":"customer@example.com",
				"otp":"111111",
				"new_password":"NewPassword123!",
				"confirm_password":"NewPassword123!"
			}`))
			req.Header.Set("Content-Type", "application/json")
			resp, _ := app.Test(req, -1)
			expectedCode := fiber.StatusBadRequest
			if attempt == maxPasswordResetOTPAttempts {
				expectedCode = fiber.StatusTooManyRequests
			}
			if resp.StatusCode != expectedCode {
				t.Fatalf("wrong attempt %d: status = %d, expected %d", attempt, resp.StatusCode, expectedCode)
			}
		}

		// Setelah batas tercapai, OTP yang benar sekalipun wajib ditolak.
		reqValid := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(`{
			"email":"customer@example.com",
			"otp":"987654",
			"new_password":"NewPassword123!",
			"confirm_password":"NewPassword123!"
		}`))
		reqValid.Header.Set("Content-Type", "application/json")
		respValid, _ := app.Test(reqValid, -1)
		if respValid.StatusCode != fiber.StatusTooManyRequests {
			t.Errorf("expected 429 after max attempts even with right OTP, got %d", respValid.StatusCode)
		}
	})

	t.Run("6. OTP yang sudah digunakan tidak dapat digunakan kembali", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 15, 12, 20, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }
		usedTime := fixedNow.Add(-1 * time.Minute)

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Email:    "customer@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		state.otps = append(state.otps, &models.PasswordResetOTP{
			ID:        1,
			UserID:    1,
			OTPHash:   hashPasswordResetOTP(1, "456789"),
			ExpiresAt: fixedNow.Add(4 * time.Minute),
			UsedAt:    &usedTime,
			CreatedAt: fixedNow.Add(-1 * time.Minute),
		})
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Post("/api/reset-password", ResetPassword)

		req := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(`{
			"email":"customer@example.com",
			"otp":"456789",
			"new_password":"NewPassword123!",
			"confirm_password":"NewPassword123!"
		}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req, -1)
		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("status = %d, expected 400, body = %s", resp.StatusCode, string(bodyBytes))
		}
		if !strings.Contains(strings.ToLower(string(bodyBytes)), "sudah digunakan") {
			t.Errorf("expected already used error message, got %s", string(bodyBytes))
		}
	})

	t.Run("7 & 8. reset password berhasil mencabut refresh token, tidak bisa pakai OTP lagi, dan password baru bisa dipakai login", func(t *testing.T) {
		t.Setenv("JWT_SECRET", "test-jwt-secret-key-for-unit-tests")
		fixedNow := time.Date(2026, 12, 15, 12, 30, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Nama:     "Budi Customer",
			Email:    "budi@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
			NoHP:     "081234567890",
			RoleID:   4,
			RoleName: "customer",
		}
		state.otps = append(state.otps, &models.PasswordResetOTP{
			ID:        1,
			UserID:    1,
			OTPHash:   hashPasswordResetOTP(1, "777888"),
			ExpiresAt: fixedNow.Add(5 * time.Minute),
			CreatedAt: fixedNow,
		})
		state.refreshTokens = append(state.refreshTokens, &stubPasswordRefreshToken{
			ID:        1,
			UserID:    1,
			TokenHash: "old-refresh-hash",
			ExpiresAt: fixedNow.Add(24 * time.Hour),
		})
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Post("/api/reset-password", ResetPassword)
		app.Post("/api/login", Login)

		reqReset := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(`{
			"email":"budi@example.com",
			"otp":"777888",
			"new_password":"BrandNewPassword99!",
			"confirm_password":"BrandNewPassword99!"
		}`))
		reqReset.Header.Set("Content-Type", "application/json")
		respReset, _ := app.Test(reqReset, -1)
		if respReset.StatusCode != fiber.StatusOK {
			b, _ := io.ReadAll(respReset.Body)
			t.Fatalf("reset status = %d, expected 200, body = %s", respReset.StatusCode, string(b))
		}
		if state.otps[0].UsedAt == nil {
			t.Errorf("OTP must be marked used_at after successful reset")
		}
		if state.refreshTokens[0].RevokedAt == nil {
			t.Errorf("active refresh token must be revoked after password reset")
		}

		// Uji OTP yang sama langsung ditolak pada penggunaan ulang.
		reqReuse := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(`{
			"email":"budi@example.com",
			"otp":"777888",
			"new_password":"AnotherPassword99!",
			"confirm_password":"AnotherPassword99!"
		}`))
		reqReuse.Header.Set("Content-Type", "application/json")
		respReuse, _ := app.Test(reqReuse, -1)
		if respReuse.StatusCode != fiber.StatusBadRequest {
			t.Errorf("reusing used OTP expected 400, got %d", respReuse.StatusCode)
		}

		// Uji login dengan password lama gagal (401).
		reqOldLogin := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{
			"email":"budi@example.com",
			"password":"OldPass123!"
		}`))
		reqOldLogin.Header.Set("Content-Type", "application/json")
		respOldLogin, _ := app.Test(reqOldLogin, -1)
		if respOldLogin.StatusCode != fiber.StatusUnauthorized {
			t.Errorf("login with old password expected 401, got %d", respOldLogin.StatusCode)
		}

		// Uji login dengan password baru berhasil (200) dan mengembalikan token JWT.
		reqNewLogin := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{
			"email":"budi@example.com",
			"password":"BrandNewPassword99!"
		}`))
		reqNewLogin.Header.Set("Content-Type", "application/json")
		respNewLogin, _ := app.Test(reqNewLogin, -1)
		bodyNewLogin, _ := io.ReadAll(respNewLogin.Body)
		if respNewLogin.StatusCode != fiber.StatusOK {
			t.Fatalf("login with new password expected 200, got %d, body = %s", respNewLogin.StatusCode, string(bodyNewLogin))
		}

		var loginResp models.LoginResponse
		if err := json.Unmarshal(bodyNewLogin, &loginResp); err != nil {
			t.Fatalf("failed decoding login response: %v", err)
		}
		if loginResp.Token == "" || loginResp.RefreshToken == "" {
			t.Errorf("expected valid access token and refresh token after login with new password")
		}
	})

	t.Run("9. email gagal dikirim mengembalikan 500 dan menonaktifkan OTP yang gagal terkirim", func(t *testing.T) {
		resetOTPEmailLimiter.Reset()
		fixedNow := time.Date(2026, 12, 15, 12, 40, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Nama:     "Customer Fail",
			Email:    "fail@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		setupStubPasswordDB(t, state)

		loadSMTPConfigFunc = validTestSMTPConfig
		sendHTMLEmailFunc = func(_, _, _ string) error {
			return errors.New("smtp dial timeout")
		}

		app := fiber.New()
		app.Post("/api/forgot-password", ForgotPassword)

		req := httptest.NewRequest(http.MethodPost, "/api/forgot-password", strings.NewReader(`{"email":"fail@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := app.Test(req, -1)
		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("expected 500 when SMTP fails, got %d", resp.StatusCode)
		}
		if len(state.otps) != 1 || state.otps[0].UsedAt == nil {
			t.Errorf("expected failed-to-send OTP to be invalidated (used_at != nil)")
		}
	})

	t.Run("10. OTP tidak dapat digunakan dua kali secara bersamaan", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 15, 12, 50, 0, 0, time.UTC)
		passwordNowFunc = func() time.Time { return fixedNow }

		state := newStubPasswordDBState()
		state.users[1] = &stubPasswordUser{
			ID:       1,
			Email:    "race@example.com",
			Password: mustHashPassword(t, "OldPass123!"),
		}
		state.otps = append(state.otps, &models.PasswordResetOTP{
			ID:        1,
			UserID:    1,
			OTPHash:   hashPasswordResetOTP(1, "246810"),
			ExpiresAt: fixedNow.Add(5 * time.Minute),
			CreatedAt: fixedNow,
		})
		setupStubPasswordDB(t, state)

		app := fiber.New()
		app.Post("/api/reset-password", ResetPassword)

		const workers = 2
		startGate := make(chan struct{})
		results := make(chan int, workers)
		var wg sync.WaitGroup
		wg.Add(workers)

		for i := 0; i < workers; i++ {
			go func(idx int) {
				defer wg.Done()
				<-startGate
				payload := fmt.Sprintf(`{
					"email":"race@example.com",
					"otp":"246810",
					"new_password":"ConcurrentPass%d!",
					"confirm_password":"ConcurrentPass%d!"
				}`, idx, idx)
				req := httptest.NewRequest(http.MethodPost, "/api/reset-password", strings.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req, -1)
				if err != nil {
					results <- fiber.StatusInternalServerError
					return
				}
				results <- resp.StatusCode
			}(i)
		}

		close(startGate)
		wg.Wait()
		close(results)

		var okCount, rejectedCount int
		for code := range results {
			switch code {
			case fiber.StatusOK:
				okCount++
			case fiber.StatusBadRequest:
				rejectedCount++
			default:
				t.Errorf("unexpected status code during concurrent OTP reset: %d", code)
			}
		}

		if okCount != 1 || rejectedCount != 1 {
			t.Errorf("expected exactly 1 success and 1 rejection under concurrency, got ok=%d rejected=%d", okCount, rejectedCount)
		}
	})

	t.Run("hashPasswordResetOTP and JWT token sanity", func(t *testing.T) {
		h := hashPasswordResetOTP(1, "123456")
		expected := sha256.Sum256([]byte("1:123456"))
		if h != hex.EncodeToString(expected[:]) {
			t.Errorf("hash mismatch")
		}
		// Pastikan helper JWT import tetap terverifikasi dengan secret valid.
		tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": 1})
		if _, err := tok.SignedString([]byte("secret")); err != nil {
			t.Errorf("unexpected jwt sign error: %v", err)
		}
	})
}
