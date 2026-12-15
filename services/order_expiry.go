package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"

	"fasttix-backend/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// DefaultOrderExpiryInterval adalah interval default worker pemeriksaan order kedaluwarsa.
	DefaultOrderExpiryInterval  = 30 * time.Second
	defaultOrderExpiryBatchSize = 100
	defaultOrderExpiryTxTimeout = 10 * time.Second
)

var (
	errExpiryNotEligible     = errors.New("order tidak memenuhi syarat expiry")
	errExpiryNegativeTerjual = errors.New("jumlah terjual tiket tidak mencukupi untuk pengembalian kuota")
)

type ticketReleaseItem struct {
	eventTicketID int64
	quantity      int
}

// OrderExpiryWorker memeriksa order online pending yang sudah melewati expired_at,
// mengubah statusnya menjadi expired, dan mengembalikan kuota event_tickets secara atomik.
type OrderExpiryWorker struct {
	db        *gorm.DB
	interval  time.Duration
	batchSize int
	txTimeout time.Duration
	nowFunc   func() time.Time
	logf      func(format string, v ...interface{})
}

// NewOrderExpiryWorker membuat instance OrderExpiryWorker dengan konfigurasi default yang aman.
func NewOrderExpiryWorker(db *gorm.DB, interval time.Duration) *OrderExpiryWorker {
	if interval <= 0 {
		interval = DefaultOrderExpiryInterval
	}
	return &OrderExpiryWorker{
		db:        db,
		interval:  interval,
		batchSize: defaultOrderExpiryBatchSize,
		txTimeout: defaultOrderExpiryTxTimeout,
		nowFunc: func() time.Time {
			return time.Now().UTC()
		},
		logf: log.Printf,
	}
}

// StartOrderExpiryWorker menjalankan worker expiry otomatis di background hingga ctx dibatalkan.
func StartOrderExpiryWorker(ctx context.Context, db *gorm.DB, interval time.Duration) <-chan struct{} {
	if ctx == nil {
		ctx = context.Background()
	}
	worker := NewOrderExpiryWorker(db, interval)
	return worker.Start(ctx)
}

// Start memulai pemeriksaan awal segera saat startup lalu menjalankan ticker berkala.
func (w *OrderExpiryWorker) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if ctx == nil {
		ctx = context.Background()
	}
	if w == nil {
		close(done)
		return done
	}

	logf := w.logf
	if logf == nil {
		logf = log.Printf
	}

	go func() {
		defer close(done)
		logf("[ORDER EXPIRY] Worker aktif (interval=%s)", w.interval)

		// Pemeriksaan awal segera memproses order yang kedaluwarsa selama server mati.
		if expiredCount, err := w.RunOnce(ctx); err != nil {
			logf("[ORDER EXPIRY ERROR] pemeriksaan awal gagal: %v", err)
		} else if expiredCount > 0 {
			logf("[ORDER EXPIRY] pemeriksaan awal memproses %d order kedaluwarsa", expiredCount)
		}

		interval := w.interval
		if interval <= 0 {
			interval = DefaultOrderExpiryInterval
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				logf("[ORDER EXPIRY] Worker dihentikan")
				return
			case <-ticker.C:
				if expiredCount, err := w.RunOnce(ctx); err != nil {
					logf("[ORDER EXPIRY ERROR] pemeriksaan berkala gagal: %v", err)
				} else if expiredCount > 0 {
					logf("[ORDER EXPIRY] memproses %d order kedaluwarsa", expiredCount)
				}
			}
		}
	}()

	return done
}

// RunOnce mencari seluruh order online pending yang sudah melewati expired_at dalam batch
// dan memproses tiap order dalam transaksi terpisah agar error satu order tidak menghentikan order lain.
func (w *OrderExpiryWorker) RunOnce(ctx context.Context) (int, error) {
	if w == nil || w.db == nil {
		return 0, errors.New("koneksi database tidak tersedia")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}

	nowUTC := w.currentUTC()
	batchSize := w.batchSize
	if batchSize <= 0 {
		batchSize = defaultOrderExpiryBatchSize
	}
	logf := w.logf
	if logf == nil {
		logf = log.Printf
	}

	var lastSeenID int64
	totalExpired := 0

	for {
		if ctx.Err() != nil {
			return totalExpired, ctx.Err()
		}

		var candidateIDs []int64
		if err := w.db.WithContext(ctx).
			Model(&models.Order{}).
			Where("id > ? AND sales_channel = ? AND status = ? AND expired_at IS NOT NULL AND expired_at <= ?", lastSeenID, "online", "pending", nowUTC).
			Order("id ASC").
			Limit(batchSize).
			Pluck("id", &candidateIDs).Error; err != nil {
			return totalExpired, err
		}

		if len(candidateIDs) == 0 {
			break
		}

		for _, orderID := range candidateIDs {
			if ctx.Err() != nil {
				return totalExpired, ctx.Err()
			}
			if orderID > lastSeenID {
				lastSeenID = orderID
			}

			expired, err := w.ExpireOrder(ctx, orderID)
			if err != nil {
				logf("[ORDER EXPIRY ERROR] gagal memproses order_id=%d: %v", orderID, err)
				continue
			}
			if expired {
				totalExpired++
			}
		}

		if len(candidateIDs) < batchSize {
			break
		}
	}

	return totalExpired, nil
}

// ExpireOrder memproses expiry satu order secara atomik dengan row-level lock SELECT FOR UPDATE.
// Mengembalikan (true, nil) jika order berhasil di-expire dan kuota dikembalikan,
// (false, nil) jika order tidak memenuhi syarat (sudah paid/expired/cancelled/offline/belum expired),
// atau (false, err) jika terjadi kegagalan database/konsistensi data (seluruh transaksi di-rollback).
func (w *OrderExpiryWorker) ExpireOrder(ctx context.Context, orderID int64) (bool, error) {
	if w == nil || w.db == nil {
		return false, errors.New("koneksi database tidak tersedia")
	}
	if orderID <= 0 {
		return false, fmt.Errorf("id order tidak valid: %d", orderID)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	txCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && w.txTimeout > 0 {
		var cancel context.CancelFunc
		txCtx, cancel = context.WithTimeout(ctx, w.txTimeout)
		defer cancel()
	}

	err := w.db.WithContext(txCtx).Transaction(func(tx *gorm.DB) error {
		// Kunci baris order agar worker bersamaan atau proses pembayaran tidak mengalami race condition.
		var lockedOrder models.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", orderID).
			First(&lockedOrder).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errExpiryNotEligible
			}
			return err
		}

		nowUTC := w.currentUTC()
		if !isOrderEligibleForExpiry(&lockedOrder, nowUTC) {
			return errExpiryNotEligible
		}

		var orderItems []models.OrderItem
		if err := tx.Where("order_id = ?", lockedOrder.ID).
			Order("event_ticket_id ASC, id ASC").
			Find(&orderItems).Error; err != nil {
			return err
		}

		releaseItems, err := aggregateOrderTicketReleases(orderItems)
		if err != nil {
			return err
		}

		orderRes := tx.Model(&models.Order{}).
			Where("id = ? AND sales_channel = ? AND status = ? AND expired_at IS NOT NULL AND expired_at <= ?",
				lockedOrder.ID, "online", "pending", nowUTC).
			Updates(map[string]interface{}{
				"status":     "expired",
				"updated_at": nowUTC,
			})
		if orderRes.Error != nil {
			return orderRes.Error
		}
		if orderRes.RowsAffected != 1 {
			return errExpiryNotEligible
		}

		// Sinkronkan payment pending milik order yang sama agar status payment ikut tercatat rejected/expire.
		paymentRes := tx.Model(&models.Payment{}).
			Where("order_id = ? AND status = ?", lockedOrder.ID, "pending").
			Updates(map[string]interface{}{
				"status":             "rejected",
				"transaction_status": "expire",
				"updated_at":         nowUTC,
			})
		if paymentRes.Error != nil {
			return paymentRes.Error
		}

		// Kunci event_tickets dalam urutan ID ascending yang sama dengan CreateOrder untuk mencegah deadlock.
		for _, rel := range releaseItems {
			var et models.EventTicket
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ?", rel.eventTicketID).
				First(&et).Error; err != nil {
				return fmt.Errorf("gagal mengunci event_ticket_id=%d: %w", rel.eventTicketID, err)
			}

			if et.Terjual < rel.quantity {
				return fmt.Errorf("%w: event_ticket_id=%d terjual=%d < release=%d", errExpiryNegativeTerjual, rel.eventTicketID, et.Terjual, rel.quantity)
			}

			ticketRes := tx.Model(&models.EventTicket{}).
				Where("id = ? AND terjual >= ?", rel.eventTicketID, rel.quantity).
				Updates(map[string]interface{}{
					"terjual":    gorm.Expr("terjual - ?", rel.quantity),
					"updated_at": nowUTC,
				})
			if ticketRes.Error != nil {
				return ticketRes.Error
			}
			if ticketRes.RowsAffected != 1 {
				return fmt.Errorf("%w: gagal mengembalikan kuota event_ticket_id=%d", errExpiryNegativeTerjual, rel.eventTicketID)
			}
		}

		return nil
	})

	if err != nil {
		if errors.Is(err, errExpiryNotEligible) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (w *OrderExpiryWorker) currentUTC() time.Time {
	if w != nil && w.nowFunc != nil {
		return w.nowFunc().UTC()
	}
	return time.Now().UTC()
}

func isOrderEligibleForExpiry(order *models.Order, nowUTC time.Time) bool {
	if order == nil {
		return false
	}
	if strings.ToLower(strings.TrimSpace(order.SalesChannel)) != "online" {
		return false
	}
	if strings.ToLower(strings.TrimSpace(order.Status)) != "pending" {
		return false
	}
	if order.ExpiredAt == nil {
		return false
	}
	return !order.ExpiredAt.UTC().After(nowUTC.UTC())
}

func aggregateOrderTicketReleases(items []models.OrderItem) ([]ticketReleaseItem, error) {
	if len(items) == 0 {
		return nil, nil
	}

	qtyByTicket := make(map[int64]int, len(items))
	ticketIDs := make([]int64, 0, len(items))

	for _, item := range items {
		if item.EventTicketID <= 0 {
			return nil, fmt.Errorf("event_ticket_id tidak valid (%d) pada order_item_id=%d", item.EventTicketID, item.ID)
		}
		if item.Quantity <= 0 {
			return nil, fmt.Errorf("quantity tidak valid (%d) pada order_item_id=%d", item.Quantity, item.ID)
		}
		if _, exists := qtyByTicket[item.EventTicketID]; !exists {
			ticketIDs = append(ticketIDs, item.EventTicketID)
		}
		if qtyByTicket[item.EventTicketID] > math.MaxInt-item.Quantity {
			return nil, fmt.Errorf("akumulasi quantity melebihi batas untuk event_ticket_id=%d", item.EventTicketID)
		}
		qtyByTicket[item.EventTicketID] += item.Quantity
	}

	sort.Slice(ticketIDs, func(i, j int) bool {
		return ticketIDs[i] < ticketIDs[j]
	})

	result := make([]ticketReleaseItem, 0, len(ticketIDs))
	for _, ticketID := range ticketIDs {
		result = append(result, ticketReleaseItem{
			eventTicketID: ticketID,
			quantity:      qtyByTicket[ticketID],
		})
	}
	return result, nil
}
