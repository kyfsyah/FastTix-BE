package config

import (
	"net/smtp"
	"strings"
	"testing"
)

func setValidSMTPEnv(t *testing.T) {
	t.Helper()
	t.Setenv("SMTP_HOST", "smtp.example.com")
	t.Setenv("SMTP_PORT", "587")
	t.Setenv("SMTP_USERNAME", "mailer@example.com")
	t.Setenv("SMTP_PASSWORD", "dummy-secret-password")
	t.Setenv("SMTP_FROM", "FastTix <no-reply@example.com>")
	t.Setenv("FRONTEND_URL", "https://app.fasttix.example.com/")
}

func TestLoadSMTPConfig(t *testing.T) {
	t.Run("missing env vars returns descriptive error without leaking password", func(t *testing.T) {
		t.Setenv("SMTP_HOST", "")
		t.Setenv("SMTP_PORT", "")
		t.Setenv("SMTP_USERNAME", "")
		t.Setenv("SMTP_PASSWORD", "super-secret-value")
		t.Setenv("SMTP_FROM", "")
		t.Setenv("FRONTEND_URL", "")

		_, err := LoadSMTPConfig()
		if err == nil {
			t.Fatal("expected error for missing SMTP env vars")
		}
		if strings.Contains(err.Error(), "super-secret-value") {
			t.Fatalf("error must never expose password")
		}
		for _, key := range []string{"SMTP_HOST", "SMTP_PORT", "SMTP_USERNAME", "SMTP_FROM", "FRONTEND_URL"} {
			if !strings.Contains(err.Error(), key) {
				t.Errorf("expected error to mention %s, got: %v", key, err)
			}
		}
	})

	t.Run("invalid SMTP_PORT returns error", func(t *testing.T) {
		setValidSMTPEnv(t)
		t.Setenv("SMTP_PORT", "99999")
		if _, err := LoadSMTPConfig(); err == nil {
			t.Fatal("expected error for out-of-range SMTP_PORT")
		}
	})

	t.Run("invalid SMTP_FROM returns error", func(t *testing.T) {
		setValidSMTPEnv(t)
		t.Setenv("SMTP_FROM", "not-an-email")
		if _, err := LoadSMTPConfig(); err == nil {
			t.Fatal("expected error for invalid SMTP_FROM")
		}
	})

	t.Run("invalid FRONTEND_URL returns error", func(t *testing.T) {
		setValidSMTPEnv(t)
		t.Setenv("FRONTEND_URL", "ftp://fasttix.example.com")
		if _, err := LoadSMTPConfig(); err == nil {
			t.Fatal("expected error for invalid FRONTEND_URL")
		}
	})

	t.Run("valid SMTP config parses cleanly and trims trailing slash", func(t *testing.T) {
		setValidSMTPEnv(t)
		cfg, err := LoadSMTPConfig()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Host != "smtp.example.com" || cfg.Port != 587 || cfg.FromAddress != "no-reply@example.com" {
			t.Errorf("unexpected SMTPConfig: %+v", cfg)
		}
		if cfg.FrontendURL != "https://app.fasttix.example.com" {
			t.Errorf("expected trimmed FrontendURL, got %q", cfg.FrontendURL)
		}
	})
}

func TestSendHTMLEmail(t *testing.T) {
	origSend := smtpSendMail
	defer func() { smtpSendMail = origSend }()

	t.Run("fails when SMTP config is invalid", func(t *testing.T) {
		t.Setenv("SMTP_HOST", "")
		if err := SendHTMLEmail("user@example.com", "Subject", "<p>Hello</p>"); err == nil {
			t.Fatal("expected error when SMTP config is incomplete")
		}
	})

	t.Run("rejects CRLF injection and empty HTML body", func(t *testing.T) {
		setValidSMTPEnv(t)
		if err := SendHTMLEmail("user@example.com\r\nBcc:evil@example.com", "Test", "<p>Hi</p>"); err == nil {
			t.Fatal("expected error for CRLF in recipient")
		}
		if err := SendHTMLEmail("user@example.com", "Test\r\nBcc:evil@example.com", "<p>Hi</p>"); err == nil {
			t.Fatal("expected error for CRLF in subject")
		}
		if err := SendHTMLEmail("user@example.com", "Test", "   "); err == nil {
			t.Fatal("expected error for empty htmlBody")
		}
	})

	t.Run("sends valid HTML email via smtpSendMail", func(t *testing.T) {
		setValidSMTPEnv(t)

		var gotAddr, gotFrom string
		var gotTo []string
		var gotMsg string

		smtpSendMail = func(addr string, _ smtp.Auth, from string, to []string, msg []byte) error {
			gotAddr = addr
			gotFrom = from
			gotTo = to
			gotMsg = string(msg)
			return nil
		}

		err := SendHTMLEmail("organizer@example.com", "Undangan Organizer FastTix", "<h1>Halo</h1><p>Silakan daftar.</p>")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotAddr != "smtp.example.com:587" {
			t.Errorf("addr = %q, expected smtp.example.com:587", gotAddr)
		}
		if gotFrom != "no-reply@example.com" {
			t.Errorf("from = %q, expected no-reply@example.com", gotFrom)
		}
		if len(gotTo) != 1 || gotTo[0] != "organizer@example.com" {
			t.Errorf("to = %v, expected [organizer@example.com]", gotTo)
		}
		if !strings.Contains(gotMsg, `Content-Type: text/html; charset="UTF-8"`) {
			t.Errorf("expected HTML content-type header, got:\n%s", gotMsg)
		}
		if !strings.Contains(gotMsg, "<h1>Halo</h1><p>Silakan daftar.</p>") {
			t.Errorf("expected HTML body in message, got:\n%s", gotMsg)
		}
	})
}
