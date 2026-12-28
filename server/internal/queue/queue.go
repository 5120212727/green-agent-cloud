// Package queue bridges the transactional outbox and RabbitMQ. Messages
// contain only run IDs; the authenticated task parameters stay in Postgres.
package queue

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
	"gorm.io/gorm"
)

const Runs = "green.runs"
const Dead = "green.runs.dead"

type Handler func(context.Context, uuid.UUID) error

func Serve(ctx context.Context, url string, db *gorm.DB, handle Handler) error {
	conn, err := amqp.Dial(url)
	if err != nil {
		return err
	}
	defer conn.Close()
	pub, err := conn.Channel()
	if err != nil {
		return err
	}
	for _, name := range []string{Dead, Runs} {
		if _, err = pub.QueueDeclare(name, true, false, false, false, nil); err != nil {
			return err
		}
	}
	if err = pub.Confirm(false); err != nil {
		return err
	}
	returned := pub.NotifyReturn(make(chan amqp.Return, 1))
	sub, err := conn.Channel()
	if err != nil {
		return err
	}
	if err = sub.Qos(1, 0, false); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	messages, err := sub.ConsumeWithContext(ctx, Runs, "", false, false, false, false, nil)
	if err != nil {
		return err
	}
	stopped := make(chan struct{})
	var consumeErr error
	go func() { defer close(stopped); consumeErr = consume(ctx, messages, handle) }()
	defer func() { cancel(); <-stopped }()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stopped:
			return consumeErr
		case <-ticker.C:
			for i := 0; i < 32; i++ {
				sent, err := publish(ctx, db, pub, returned)
				if err != nil {
					return err
				}
				if !sent {
					break
				}
			}
		}
	}
}

func consume(ctx context.Context, messages <-chan amqp.Delivery, handle Handler) error {
	for msg := range messages {
		id, err := uuid.ParseBytes(msg.Body)
		if err != nil || id == uuid.Nil {
			if err := msg.Reject(false); err != nil {
				return err
			}
			continue
		}
		if err := handle(ctx, id); err != nil {
			return err
		} // connection close requeues unacked work
		if err := msg.Ack(false); err != nil {
			return err
		}
	}
	return errors.New("consumer closed")
}

// Delete only after a positive publisher confirm. A crash between confirm
// and commit may duplicate a message; the conditional claim absorbs it.
func publish(parent context.Context, db *gorm.DB, ch *amqp.Channel, returned <-chan amqp.Return) (bool, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	var row struct {
		RunID uuid.UUID
		Dead  bool
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Raw(`SELECT run_id,dead FROM run_outbox WHERE available_at<=now() ORDER BY available_at LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&row)
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		name := Runs
		if row.Dead {
			name = Dead
		}
		receipt, err := ch.PublishWithDeferredConfirmWithContext(ctx, "", name, true, false, amqp.Publishing{DeliveryMode: amqp.Persistent, MessageId: row.RunID.String(), Body: []byte(row.RunID.String())})
		if err != nil {
			return err
		}
		ok, err := receipt.WaitContext(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("broker rejected message")
		}
		select {
		case <-returned:
			return errors.New("unroutable run")
		default:
		}
		return tx.Exec(`DELETE FROM run_outbox WHERE run_id=? AND dead=?`, row.RunID, row.Dead).Error
	})
	return row.RunID != uuid.Nil, err
}
