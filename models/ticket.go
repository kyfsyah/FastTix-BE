package models

import "time"

// Ticket merepresentasikan e-tiket yang diterbitkan per unit quantity pada order_items.
type Ticket struct {
	ID          int64      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	OrderItemID int64      `gorm:"column:order_item_id;not null" json:"order_item_id"`
	VenueSeatID *int64     `gorm:"column:venue_seat_id" json:"venue_seat_id,omitempty"`
	KodeTiket   string     `gorm:"column:kode_tiket;type:varchar(100);not null;uniqueIndex:tickets_kode_tiket_key" json:"kode_tiket"`
	QRToken     string     `gorm:"column:qr_token;type:uuid;not null;uniqueIndex:tickets_qr_token_key" json:"qr_token"`
	Status      string     `gorm:"column:status;type:varchar(20);not null;default:'valid'" json:"status"` // valid, used, cancelled
	IssuedAt    *time.Time `gorm:"column:issued_at;type:timestamp" json:"issued_at,omitempty"`
	UsedAt      *time.Time `gorm:"column:used_at;type:timestamp" json:"used_at,omitempty"`
	CreatedAt   *time.Time `gorm:"column:created_at;type:timestamp;default:CURRENT_TIMESTAMP" json:"created_at,omitempty"`
	UpdatedAt   *time.Time `gorm:"column:updated_at;type:timestamp;default:CURRENT_TIMESTAMP" json:"updated_at,omitempty"`

	OrderItem *OrderItem `gorm:"foreignKey:OrderItemID;references:ID" json:"order_item,omitempty"`
	VenueSeat *VenueSeat `gorm:"foreignKey:VenueSeatID;references:ID" json:"venue_seat,omitempty"`
}

func (Ticket) TableName() string {
	return "tickets"
}
