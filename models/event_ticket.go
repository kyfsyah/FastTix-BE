package models

import "time"

type EventTicket struct {
	ID          int       `gorm:"primaryKey;autoIncrement" json:"id"`
	EventID     int       `gorm:"column:event_id;not null;uniqueIndex:idx_event_tickets_event_kategori;uniqueIndex:idx_event_tickets_event_venue_area" json:"event_id"`
	KategoriID  int       `gorm:"column:kategori_id;not null;uniqueIndex:idx_event_tickets_event_kategori" json:"kategori_id"`
	VenueAreaID int64     `gorm:"column:venue_area_id;not null;uniqueIndex:idx_event_tickets_event_venue_area;index:idx_event_tickets_venue_area_id" json:"venue_area_id"`
	Harga       int64     `gorm:"column:harga;not null" json:"harga"` // Nilai bilangan bulat Rupiah (>= 0)
	Kuota       int       `gorm:"column:kuota;not null" json:"kuota"`
	Terjual     int       `gorm:"column:terjual;not null;default:0" json:"terjual"`
	CreatedAt   time.Time `gorm:"column:created_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP" json:"updated_at"`

	Event     *Event          `gorm:"foreignKey:EventID;references:ID" json:"event,omitempty"`
	Kategori  *TicketCategory `gorm:"foreignKey:KategoriID;references:ID" json:"kategori,omitempty"`
	VenueArea *VenueArea      `gorm:"foreignKey:VenueAreaID;references:ID;constraint:OnDelete:RESTRICT" json:"venue_area,omitempty"`
}

func (EventTicket) TableName() string {
	return "event_tickets"
}
