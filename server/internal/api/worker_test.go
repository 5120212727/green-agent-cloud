package api

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/db"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/5120212727/green-agent-cloud/server/internal/queue"
	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
	"gorm.io/gorm"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newJob(t *testing.T) (*Server, model.Run) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	store, err := db.Open(url)
	check(t, err)
	pool, err := store.DB()
	check(t, err)
	t.Cleanup(func() { pool.Close() })
	user := model.User{ID: uuid.New(), Username: "worker", Email: uuid.NewString() + "@example.com"}
	project := model.Project{ID: uuid.New(), OwnerID: user.ID, Name: "worker"}
	task := model.Task{ID: uuid.New(), CreatorID: user.ID, ProjectID: project.ID, AttemptCount: 1, Status: model.StatusPending, Prompt: "test"}
	run := model.Run{ID: uuid.New(), TaskID: task.ID, AttemptCount: 1, Status: model.StatusPending, Prompt: task.Prompt}
	root := t.TempDir()
	run.Workspace = filepath.Join(root, run.ID.String())
	check(t, store.Transaction(func(tx *gorm.DB) error {
		for _, v := range []any{&user, &project, &task} {
			if err := tx.Create(v).Error; err != nil {
				return err
			}
		}
		return enqueue(tx, run, 0)
	}))
	// Fault-injection cases may leave dead letters pending. Do not publish
	// them into another test's broker session.
	t.Cleanup(func() {
		check(t, store.Exec(`DELETE FROM run_outbox WHERE run_id IN (SELECT id FROM runs WHERE task_id=?)`, task.ID).Error)
	})
	return New(store, fakeRuntime{}, slog.Default(), root), run
}

func TestPhaseThreeRecovery(t *testing.T) {
	s, initial := newJob(t)
	ctx := t.Context()
	run, err := s.claim(ctx, initial.ID, "old")
	check(t, err)
	if run.ID != initial.ID || run.LeaseUntil == nil {
		t.Fatal("not leased")
	}
	other, err := s.claim(ctx, run.ID, "other")
	check(t, err)
	if other.ID != uuid.Nil {
		t.Fatal("duplicate claim")
	}
	check(t, s.renew(ctx, run))
	for i, kind := range []string{"run.created", "run.started", "step.started"} {
		event := interrupted(run.ID, kind)
		source := int64(i + 1)
		event.RuntimeSequence = &source
		if i == 2 {
			step := "step-one"
			event.StepID = &step
		}
		check(t, s.record(ctx, "old", event, false))
	}
	check(t, s.db.Exec(`UPDATE runs SET lease_until=now()-interval '1 second' WHERE id=?`, run.ID).Error)
	if !errors.Is(s.renew(ctx, run), errLeaseLost) {
		t.Fatal("renewed expired lease")
	}
	if !errors.Is(s.record(ctx, "old", interrupted(run.ID, "run.completed"), false), errLeaseLost) {
		t.Fatal("accepted stale event")
	}
	check(t, s.RecoverExpired(ctx))
	check(t, s.RecoverExpired(ctx))
	var step string
	check(t, s.db.Raw("SELECT status FROM run_steps WHERE run_id=?", run.ID).Scan(&step).Error)
	if step != "timeout" {
		t.Fatal(step)
	}
	var all []model.Run
	check(t, s.db.Where("task_id=?", run.TaskID).Order("attempt_count").Find(&all).Error)
	if len(all) != 2 || all[0].Status != model.StatusTimeout || all[1].Workspace == initial.Workspace || all[1].AttemptCount != 2 {
		t.Fatal(all)
	}
	check(t, s.db.Exec("UPDATE run_outbox SET available_at=now() WHERE run_id=?", all[1].ID).Error)
	check(t, s.ProcessRun(ctx, all[1].ID, "new"))
	check(t, s.ProcessRun(ctx, all[1].ID, "duplicate"))
	var task model.Task
	check(t, s.db.First(&task, "id=?", run.TaskID).Error)
	if task.Status != model.StatusCompleted || task.AttemptCount != 2 {
		t.Fatal(task)
	}
}

func TestPhaseThreeBroker(t *testing.T) {
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("requires disposable RabbitMQ")
	}
	s, initial := newJob(t)
	conn, err := amqp.Dial(url)
	check(t, err)
	defer conn.Close()
	ch, err := conn.Channel()
	check(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	finished := make(chan struct{})
	var serveErr error
	attempts := make(chan model.Run, 4)
	go func() {
		defer close(finished)
		serveErr = queue.Serve(ctx, url, s.db, func(ctx context.Context, id uuid.UUID) error {
			run, err := s.claim(ctx, id, "worker")
			if err != nil || run.ID == uuid.Nil {
				return err
			}
			if run.TaskID != initial.TaskID {
				return errors.New("unexpected task in test queue")
			}
			if err := s.record(ctx, "worker", interrupted(id, "control.failed"), true); err != nil {
				return err
			}
			attempts <- run
			return nil
		})
	}()
	defer func() { cancel(); <-finished }()
	for attempt, delay := range []int{2, 10, 30, 0} {
		select {
		case run := <-attempts:
			if run.AttemptCount != attempt+1 {
				t.Fatal(run)
			}
			if delay == 0 {
				for ctx.Err() == nil {
					msg, ok, err := ch.Get(queue.Dead, true)
					check(t, err)
					if ok {
						if string(msg.Body) != run.ID.String() {
							t.Fatal("wrong dead letter")
						}
						return
					}
					time.Sleep(50 * time.Millisecond)
				}
				t.Fatal("missing dead letter")
			}
			var seconds float64
			check(t, s.db.Raw(`SELECT extract(epoch FROM o.available_at-r.created_at) FROM run_outbox o JOIN runs r ON o.run_id=r.id WHERE r.task_id=? AND r.attempt_count=?`, run.TaskID, attempt+2).Scan(&seconds).Error)
			if seconds < float64(delay)-1 || seconds > float64(delay)+1 {
				t.Fatalf("backoff got %f expected %d", seconds, delay)
			}
			// Advance the due time without making the suite wait 42 seconds.
			check(t, s.db.Exec(`UPDATE run_outbox SET available_at=now() WHERE run_id IN (SELECT id FROM runs WHERE task_id=?)`, run.TaskID).Error)
		case <-finished:
			t.Fatal(serveErr)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestPhaseThreeCancelDuringRecovery(t *testing.T) {
	s, run := newJob(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	_, err := s.claim(ctx, run.ID, "old")
	check(t, err)
	check(t, s.record(ctx, "old", interrupted(run.ID, "run.started"), false))
	check(t, s.db.Exec(`UPDATE runs SET lease_until=now() WHERE id=?`, run.ID).Error)
	lock := s.db.WithContext(ctx).Begin()
	defer lock.Rollback()
	check(t, lock.Exec(`LOCK TABLE run_events IN SHARE MODE`).Error)
	done := make(chan error, 1)
	go func() { done <- s.RecoverExpired(ctx) }()
	for {
		var blocked bool
		check(t, s.db.WithContext(ctx).Raw(`SELECT EXISTS(SELECT FROM pg_locks WHERE relation='run_events'::regclass AND mode='RowExclusiveLock' AND NOT granted)`).Scan(&blocked).Error)
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ok, err := s.cancelAttempt(ctx, run.TaskID, uuid.Nil)
	check(t, err)
	if !ok {
		t.Fatal("cancel rejected")
	}
	check(t, lock.Commit().Error)
	check(t, <-done)
	assertCancelled(t, s, run, 1)
}

func assertCancelled(t *testing.T, s *Server, run model.Run, attempts int) {
	t.Helper()
	var history []model.Run
	check(t, s.db.Where("task_id=?", run.TaskID).Order("attempt_count").Find(&history).Error)
	var task model.Task
	check(t, s.db.First(&task, "id=?", run.TaskID).Error)
	if len(history) != attempts || history[attempts-1].Status != model.StatusCancelled || task.Status != model.StatusCancelled {
		t.Fatal(task, history)
	}
}

func TestPhaseThreeCancelPendingRetry(t *testing.T) {
	s, run := newJob(t)
	ctx := t.Context()
	_, err := s.claim(ctx, run.ID, "old")
	check(t, err)
	check(t, s.record(ctx, "old", interrupted(run.ID, "control.timeout"), true))
	ok, err := s.cancelAttempt(ctx, run.TaskID, uuid.Nil)
	check(t, err)
	if !ok {
		t.Fatal("cancel rejected")
	}
	assertCancelled(t, s, run, 2)
}

func TestPhaseThreePublisherIsolation(t *testing.T) {
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("requires disposable RabbitMQ")
	}
	s, run := newJob(t)
	ctx, stop := context.WithTimeout(t.Context(), 22*time.Second)
	entered, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	exit := make(chan struct{})
	go func() {
		defer close(exit)
		_ = queue.Serve(ctx, url, s.db, func(worker context.Context, id uuid.UUID) error {
			if id != run.ID {
				return nil
			}
			claimed, err := s.claim(worker, id, "isolation")
			if err != nil || claimed.ID == uuid.Nil {
				return err
			}
			if err := s.record(worker, "isolation", interrupted(id, "run.started"), false); err != nil {
				return err
			}
			close(entered)
			select {
			case <-worker.Done():
				finished <- worker.Err()
				return worker.Err()
			case <-release:
			}
			err = s.record(worker, "isolation", interrupted(id, "run.completed"), false)
			finished <- err
			return err
		})
	}()
	defer func() { stop(); <-exit }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	lock := s.db.WithContext(ctx).Begin()
	defer lock.Rollback()
	check(t, lock.Exec(`LOCK TABLE run_outbox IN ACCESS EXCLUSIVE MODE`).Error)
	// Hold until the publisher's first query has timed out and released its lock request.
	wait := func(query string, want bool) {
		t.Helper()
		for {
			var value bool
			check(t, s.db.WithContext(ctx).Raw(query).Scan(&value).Error)
			if value == want {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	const waiting = `SELECT EXISTS(SELECT FROM pg_locks WHERE relation='run_outbox'::regclass AND NOT granted)`
	wait(waiting, true)
	wait(waiting, false)
	check(t, lock.Exec(`INSERT INTO run_outbox(run_id) VALUES (?)`, run.ID).Error)
	check(t, lock.Commit().Error)
	wait(`SELECT EXISTS(SELECT FROM run_outbox WHERE run_id='`+run.ID.String()+`')`, false)
	close(release)
	select {
	case err := <-finished:
		check(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var task model.Task
	check(t, s.db.First(&task, "id=?", run.TaskID).Error)
	if task.Status != model.StatusCompleted || task.AttemptCount != 1 {
		t.Fatal(task)
	}
}
