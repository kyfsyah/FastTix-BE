package config

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strconv"
	"strings"
)

type SMTPConfig struct {
	Host        string
	Port        int
	Username    string
	Password    string
	From        string
	FromAddress string
	FrontendURL string
}

var smtpSendMail = smtp.SendMail

// LoadSMTPConfig membaca dan memvalidasi konfigurasi SMTP dari environment variables.
func LoadSMTPConfig() (*SMTPConfig, error) {
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	portRaw := strings.TrimSpace(os.Getenv("SMTP_PORT"))
	username := strings.TrimSpace(os.Getenv("SMTP_USERNAME"))
	password := os.Getenv("SMTP_PASSWORD")
	from := strings.TrimSpace(os.Getenv("SMTP_FROM"))
	frontendURL := strings.TrimRight(strings.TrimSpace(os.Getenv("FRONTEND_URL")), "/")

	var missing []string
	if host == "" {
		missing = append(missing, "SMTP_HOST")
	}
	if portRaw == "" {
		missing = append(missing, "SMTP_PORT")
	}
	if username == "" {
		missing = append(missing, "SMTP_USERNAME")
	}
	if strings.TrimSpace(password) == "" {
		missing = append(missing, "SMTP_PASSWORD")
	}
	if from == "" {
		missing = append(missing, "SMTP_FROM")
	}
	if frontendURL == "" {
		missing = append(missing, "FRONTEND_URL")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("konfigurasi SMTP belum lengkap: %s wajib diatur", strings.Join(missing, ", "))
	}

	port, err := strconv.Atoi(portRaw)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("SMTP_PORT harus berupa angka port yang valid (1-65535)")
	}

	if strings.ContainsAny(from, "\r\n") {
		return nil, errors.New("SMTP_FROM tidak boleh mengandung karakter newline")
	}
	parsedFrom, err := mail.ParseAddress(from)
	if err != nil || strings.TrimSpace(parsedFrom.Address) == "" {
		return nil, errors.New("format SMTP_FROM tidak valid")
	}

	lowerFrontend := strings.ToLower(frontendURL)
	if !strings.HasPrefix(lowerFrontend, "http://") && !strings.HasPrefix(lowerFrontend, "https://") {
		return nil, errors.New("FRONTEND_URL harus diawali http:// atau https://")
	}

	return &SMTPConfig{
		Host:        host,
		Port:        port,
		Username:    username,
		Password:    password,
		From:        from,
		FromAddress: parsedFrom.Address,
		FrontendURL: frontendURL,
	}, nil
}

func buildHTMLEmailMessage(fromHeader, to, subject, htmlBody string) ([]byte, string, error) {
	cleanTo := strings.TrimSpace(to)
	if cleanTo == "" || strings.ContainsAny(cleanTo, "\r\n") {
		return nil, "", errors.New("alamat email penerima tidak valid")
	}
	parsedTo, err := mail.ParseAddress(cleanTo)
	if err != nil || strings.TrimSpace(parsedTo.Address) == "" {
		return nil, "", errors.New("format alamat email penerima tidak valid")
	}

	cleanSubject := strings.TrimSpace(subject)
	if cleanSubject == "" || strings.ContainsAny(cleanSubject, "\r\n") {
		return nil, "", errors.New("subject email tidak valid")
	}

	if strings.TrimSpace(htmlBody) == "" {
		return nil, "", errors.New("isi email HTML tidak boleh kosong")
	}

	var b strings.Builder
	b.WriteString("From: ")
	b.WriteString(fromHeader)
	b.WriteString("\r\n")
	b.WriteString("To: ")
	b.WriteString(parsedTo.Address)
	b.WriteString("\r\n")
	b.WriteString("Subject: ")
	b.WriteString(cleanSubject)
	b.WriteString("\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
	b.WriteString("\r\n")
	b.WriteString(htmlBody)

	return []byte(b.String()), parsedTo.Address, nil
}

// SendHTMLEmail mengirim email HTML menggunakan konfigurasi SMTP dari environment variables.
func SendHTMLEmail(to, subject, htmlBody string) error {
	cfg, err := LoadSMTPConfig()
	if err != nil {
		return err
	}

	msg, toAddress, err := buildHTMLEmailMessage(cfg.From, to, subject, htmlBody)
	if err != nil {
		return err
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
	return smtpSendMail(addr, auth, cfg.FromAddress, []string{toAddress}, msg)
}
