package models

import (
	"database/sql/driver"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Rupiah merepresentasikan nilai uang Rupiah bulat yang dipetakan ke kolom PostgreSQL NUMERIC
// tanpa risiko floating-point rounding error.
type Rupiah int64

func (r Rupiah) Value() (driver.Value, error) {
	return int64(r), nil
}

func (r *Rupiah) Scan(src interface{}) error {
	if src == nil {
		*r = 0
		return nil
	}

	switch v := src.(type) {
	case int64:
		*r = Rupiah(v)
		return nil
	case int32:
		*r = Rupiah(v)
		return nil
	case int:
		*r = Rupiah(v)
		return nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v || v > float64(math.MaxInt64) || v < float64(math.MinInt64) {
			return fmt.Errorf("nilai numeric %v tidak valid untuk Rupiah bulat", v)
		}
		*r = Rupiah(int64(v))
		return nil
	case []byte:
		parsed, err := parseRupiahString(string(v))
		if err != nil {
			return err
		}
		*r = parsed
		return nil
	case string:
		parsed, err := parseRupiahString(v)
		if err != nil {
			return err
		}
		*r = parsed
		return nil
	default:
		return fmt.Errorf("tipe %T tidak didukung untuk Rupiah", src)
	}
}

func parseRupiahString(raw string) (Rupiah, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("nilai numeric kosong")
	}

	if dotIdx := strings.IndexByte(s, '.'); dotIdx >= 0 {
		intPart := s[:dotIdx]
		fracPart := s[dotIdx+1:]
		if fracPart == "" {
			return 0, fmt.Errorf("format numeric tidak valid: %q", raw)
		}
		for i := 0; i < len(fracPart); i++ {
			if fracPart[i] != '0' {
				return 0, fmt.Errorf("nilai numeric %q memiliki pecahan non-nol", raw)
			}
		}
		s = intPart
		if s == "" || s == "-" || s == "+" {
			s += "0"
		}
	}

	parsed, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("gagal mengonversi nilai numeric %q ke int64: %w", raw, err)
	}
	return Rupiah(parsed), nil
}

type Order struct {
	ID           int64      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	KodeOrder    string     `gorm:"column:kode_order;type:varchar(50);not null;uniqueIndex:orders_kode_order_key" json:"kode_order"`
	UserID       *int64     `gorm:"column:user_id" json:"user_id,omitempty"`
	NamaPemesan  string     `gorm:"column:nama_pemesan;type:varchar(150);not null" json:"nama_pemesan"`
	EmailPemesan string     `gorm:"column:email_pemesan;type:varchar(150);not null" json:"email_pemesan"`
	NoHP         string     `gorm:"column:no_hp;type:varchar(20);not null" json:"no_hp"`
	Subtotal     Rupiah     `gorm:"column:subtotal;type:numeric;not null;default:0" json:"subtotal"`
	AdminFee     Rupiah     `gorm:"column:admin_fee;type:numeric;not null;default:0" json:"admin_fee"`
	TotalHarga   Rupiah     `gorm:"column:total_harga;type:numeric;not null" json:"total_harga"`
	Status       string     `gorm:"column:status;type:varchar(20);not null;default:'pending'" json:"status"` // pending, paid, cancelled, expired
	SalesChannel string     `gorm:"column:sales_channel;type:varchar(20);not null;default:'online'" json:"sales_channel"`
	CreatedBy    *int64     `gorm:"column:created_by" json:"created_by,omitempty"`
	ExpiredAt    *time.Time `gorm:"column:expired_at;type:timestamp" json:"expired_at,omitempty"`
	PaidAt       *time.Time `gorm:"column:paid_at;type:timestamp" json:"paid_at,omitempty"`
	CreatedAt    time.Time  `gorm:"column:created_at;type:timestamp;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt    time.Time  `gorm:"column:updated_at;type:timestamp;default:CURRENT_TIMESTAMP" json:"updated_at"`

	User       *User       `gorm:"foreignKey:UserID;references:ID" json:"user,omitempty"`
	Creator    *User       `gorm:"foreignKey:CreatedBy;references:ID" json:"creator,omitempty"`
	Payment    *Payment    `gorm:"foreignKey:OrderID;references:ID" json:"payment,omitempty"`
	OrderItems []OrderItem `gorm:"foreignKey:OrderID;references:ID" json:"order_items,omitempty"`
}

func (Order) TableName() string {
	return "orders"
}

type OrderItem struct {
	ID            int64     `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	OrderID       int64     `gorm:"column:order_id;not null" json:"order_id"`
	EventTicketID int64     `gorm:"column:event_ticket_id;not null" json:"event_ticket_id"`
	NamaTiket     string    `gorm:"column:nama_tiket;type:varchar(100);not null" json:"nama_tiket"`
	Harga         Rupiah    `gorm:"column:harga;type:numeric;not null" json:"harga"`
	Quantity      int       `gorm:"column:quantity;not null" json:"quantity"`
	Subtotal      Rupiah    `gorm:"column:subtotal;type:numeric;not null" json:"subtotal"`
	CreatedAt     time.Time `gorm:"column:created_at;type:timestamp;default:CURRENT_TIMESTAMP" json:"created_at"`

	Order       *Order       `gorm:"foreignKey:OrderID;references:ID" json:"order,omitempty"`
	EventTicket *EventTicket `gorm:"foreignKey:EventTicketID;references:ID" json:"event_ticket,omitempty"`
	Tickets     []Ticket     `gorm:"foreignKey:OrderItemID;references:ID" json:"tickets,omitempty"`
}

func (OrderItem) TableName() string {
	return "order_items"
}
