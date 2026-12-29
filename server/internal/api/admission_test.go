package api

import (
	"context"
	"fmt"
	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	rt "github.com/5120212727/green-agent-cloud/server/internal/runtime"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type delayedRuntime struct {
	pb.UnimplementedAgentRuntimeServer
	waiting, register chan struct{}
	admitted          chan bool
}

func (r *delayedRuntime) ExecuteGuarded(stream grpc.BidiStreamingServer[pb.RunRequest, pb.RunEvent]) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	close(r.waiting)
	select {
	case <-r.register:
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
	if err := stream.SendHeader(metadata.Pairs("registered", req.RunId, "tool-ack", "v1", "approval-bridge", "v1")); err != nil {
		return err
	}
	_, err = stream.Recv()
	r.admitted <- err == nil
	return err
}
func (r *delayedRuntime) CancelRun(context.Context, *pb.CancelRunRequest) (*pb.CancelRunResponse, error) {
	return &pb.CancelRunResponse{Accepted: false}, nil
}
func TestPhaseThreeCancelBeforeRegistration(t *testing.T) {
	s, run := newJob(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	server := grpc.NewServer()
	defer server.Stop()
	runtime := &delayedRuntime{waiting: make(chan struct{}), register: make(chan struct{}), admitted: make(chan bool, 1)}
	pb.RegisterAgentRuntimeServer(server, runtime)
	go server.Serve(listener)
	client, err := rt.NewClient(ctx, listener.Addr().String())
	check(t, err)
	defer client.Close()
	s.rt = client
	done := make(chan error, 1)
	go func() { done <- s.ProcessRun(ctx, run.ID, "worker") }()
	select {
	case <-runtime.waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	accepted, err := s.cancelAttempt(ctx, run.TaskID, uuid.Nil)
	check(t, err)
	if !accepted {
		t.Fatal("cancel rejected")
	}
	close(runtime.register)
	check(t, <-done)
	select {
	case started := <-runtime.admitted:
		if started {
			t.Fatal("admitted cancelled run")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertCancelled(t, s, run, 1)
}

type unavailableCancel struct {
	fakeRuntime
	attempts           atomic.Int32
	entered, cancelled chan struct{}
}

func (r *unavailableCancel) CancelRun(ctx context.Context, id, reason string) (bool, error) {
	if r.attempts.Add(1) <= 2 {
		return false, status.Error(codes.Unavailable, "temporary outage")
	}
	close(r.cancelled)
	return true, nil
}
func (r *unavailableCancel) ExecuteRun(ctx context.Context, req *pb.RunRequest, admit func() error, _ func(context.Context, string) (string, error), emit func(*pb.RunEvent) error) error {
	if err := admit(); err != nil {
		return err
	}
	for i, kind := range []string{"run.started", "tool.called", "tool.completed", "run.cancelled"} {
		if kind == "tool.completed" {
			close(r.entered)
			select {
			case <-r.cancelled:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := emit(&pb.RunEvent{RunId: req.RunId, EventId: uuid.NewString(), EventType: kind, Sequence: int64(i + 1), Payload: []byte(`{}`), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
			return err
		}
	}
	return nil
}
func TestPhaseThreeRetryCancellation(t *testing.T) {
	s, run := newJob(t)
	rt := &unavailableCancel{entered: make(chan struct{}), cancelled: make(chan struct{})}
	s.rt = rt
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.ProcessRun(ctx, run.ID, "worker") }()
	select {
	case <-rt.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ok, err := s.cancelAttempt(ctx, run.TaskID, uuid.Nil)
	check(t, err)
	if !ok {
		t.Fatal("not accepted")
	}
	check(t, <-done)
	assertCancelled(t, s, run, 1)
	var count int64
	check(t, s.db.Model(&model.RunEvent{}).Where("run_id=? AND event_type='tool.completed'", run.ID).Count(&count).Error)
	if count != 1 || rt.attempts.Load() != 3 {
		t.Fatal(count, rt.attempts.Load())
	}
}
func TestPhaseThreeLateCancelPreservesCompletion(t *testing.T) {
	s, run := newJob(t)
	ctx := t.Context()
	_, err := s.claim(ctx, run.ID, "worker")
	check(t, err)
	check(t, s.record(ctx, "worker", interrupted(run.ID, "run.started"), false))
	result := interrupted(run.ID, "run.completed")
	result.Payload = []byte(`{"text":"done"}`)
	_, err = s.cancelAttempt(ctx, run.TaskID, uuid.Nil)
	check(t, err)
	check(t, s.record(ctx, "worker", result, false))
	var task model.Task
	check(t, s.db.First(&task, "id=?", run.TaskID).Error)
	var text string
	check(t, s.db.Raw(`SELECT payload->>'text' FROM run_events WHERE id=? AND event_type='run.completed'`, result.ID).Scan(&text).Error)
	if task.Status != model.StatusCompleted || text != "done" {
		t.Fatal(task, text)
	}
}

func TestPhaseThreeAdmissionSerialization(t *testing.T) {
	s, run := newJob(t)
	name := "renew_" + strings.ReplaceAll(run.ID.String(), "-", "")
	check(t, s.db.Exec("CREATE SEQUENCE "+name).Error)
	defer s.db.Exec("DROP SEQUENCE " + name)
	check(t, s.db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF nextval('%s')=1 THEN RAISE EXCEPTION 'once' USING ERRCODE='40001'; END IF; RETURN NEW; END $$`, name, name)).Error)
	defer s.db.Exec("DROP FUNCTION " + name + "() CASCADE")
	check(t, s.db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE OF lease_until ON runs FOR EACH ROW WHEN (NEW.id='%s' AND OLD.worker_id IS NOT NULL AND NEW.lease_until IS NOT NULL) EXECUTE FUNCTION %s()`, name, run.ID, name)).Error)
	check(t, s.ProcessRun(t.Context(), run.ID, "worker"))
	var task model.Task
	check(t, s.db.First(&task, "id=?", run.TaskID).Error)
	var writes int
	check(t, s.db.Raw("SELECT last_value FROM "+name).Scan(&writes).Error)
	if task.Status != model.StatusCompleted || task.AttemptCount != 1 || writes != 2 {
		t.Fatal(task, writes)
	}
}
