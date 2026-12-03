package models

import "time"

type TicketCategory struct {
	ID           int       `gorm:"primaryKey;autoIncrement" json:"id"`
	NamaKategori string    `gorm:"column:nama_kategori;not null" json:"nama_kategori"`
	Deskripsi    *string   `gorm:"column:deskripsi;type:text" json:"deskripsi,omitempty"`
	CreatedAt    time.Time `gorm:"column:created_at;type:timestamptz;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt    time.Time `gorm:"column:updated_at;type:timestamptz;default:CURRENT_TIMESTAMP" json:"updated_at"`
}

func (TicketCategory) TableName() string {
	return "ticket_categories"
}
