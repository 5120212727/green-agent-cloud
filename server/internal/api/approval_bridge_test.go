package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	rt "github.com/5120212727/green-agent-cloud/server/internal/runtime"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type approvalPeer struct {
	pb.UnimplementedAgentRuntimeServer
}

func (approvalPeer) ExecuteGuarded(stream grpc.BidiStreamingServer[pb.RunRequest, pb.RunEvent]) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	if !req.InteractiveApproval {
		return errors.New("bridge disabled")
	}
	if err = stream.SendHeader(metadata.Pairs("registered", req.RunId, "tool-ack", "v1", "approval-bridge", "v1")); err != nil {
		return err
	}
	if _, err = stream.Recv(); err != nil {
		return err
	}
	var seq int64
	send := func(kind string) (string, error) {
		seq++
		ev := &pb.RunEvent{RunId: req.RunId, EventId: uuid.NewString(), Sequence: seq, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), EventType: kind, Payload: []byte(`{}`)}
		if !strings.HasPrefix(kind, "run.") {
			ev.StepId = "edit"
		}
		if kind == "approval.required" {
			ev.Payload = []byte(fmt.Sprintf(`{"approval_id":"%s","tool_name":"write","tool_call_id":"c1","risk_level":"high"}`, ev.EventId))
			ev.ApprovalArguments = []byte(`{"content":"private-marker","path":"proof.txt"}`)
		}
		return ev.EventId, stream.Send(ev)
	}
	for _, kind := range []string{"run.created", "run.started", "step.started"} {
		if _, err = send(kind); err != nil {
			return err
		}
	}
	id, err := send("approval.required")
	if err != nil {
		return err
	}
	d, err := stream.Recv()
	if err != nil {
		return err
	}
	if d.RunId != req.RunId || d.ApprovalEventId != id {
		return errors.New("wrong decision id")
	}
	switch d.ApprovalDecision {
	case "approved":
		tool, err := send("tool.called")
		if err != nil {
			return err
		}
		ack, err := stream.Recv()
		if err != nil {
			return err
		}
		if ack.ToolEventId != tool {
			return errors.New("wrong admission")
		}
		if err = os.WriteFile(filepath.Join(req.Workspace, "proof.txt"), []byte("private-marker"), 0600); err != nil {
			return err
		}
	case "rejected":
	default:
		return errors.New("wrong decision")
	}
	for _, kind := range []string{"tool.completed", "step.completed", "run.completed"} {
		if _, err = send(kind); err != nil {
			return err
		}
	}
	return nil
}
func TestApprovalBridge(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	server := grpc.NewServer()
	defer server.Stop()
	pb.RegisterAgentRuntimeServer(server, approvalPeer{})
	go server.Serve(listener)
	client, err := rt.NewClient(t.Context(), listener.Addr().String())
	check(t, err)
	defer client.Close()
	for _, action := range []string{"approve", "reject", "cancel"} {
		t.Run(action, func(t *testing.T) {
			f := newApprovalFixture(t)
			f.rt = client
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- f.ProcessRun(ctx, f.run.ID, "bridge") }()
			var a model.ApprovalRequest
			for {
				res := f.db.Where("run_id=?", f.run.ID).Limit(1).Find(&a)
				check(t, res.Error)
				if res.RowsAffected == 1 {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("ended before approval: %v %+v", err, f.ledger(t))
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(25 * time.Millisecond):
				}
			}
			proof := filepath.Join(f.run.Workspace, "proof.txt")
			if _, err := os.Stat(proof); !os.IsNotExist(err) || !a.IsPending() || a.StepID == nil || !strings.Contains(string(a.Arguments), "private-marker") {
				t.Fatal("invalid waiting state", a)
			}
			events := f.ledger(t)
			if events[len(events)-1].ID != a.ID {
				t.Fatal(events)
			}
			f.path = "/api/v1/approvals/" + a.ID.String() + "/"
			if action == "cancel" {
				_, err := f.cancelAttempt(ctx, f.task.ID, f.run.ID)
				check(t, err)
			} else if got := f.decide(action, `{}`); got.code != 200 {
				t.Fatal(got)
			}
			check(t, <-done)
			var run model.Run
			check(t, f.db.First(&run, "id=?", f.run.ID).Error)
			check(t, f.db.First(&a, "id=?", a.ID).Error)
			if action == "cancel" {
				if run.Status != model.StatusCancelled || a.Status != model.ApprovalCancelled {
					t.Fatal(run, a)
				}
			} else if run.Status != model.StatusCompleted {
				t.Fatal(run, f.ledger(t))
			}
			content, err := os.ReadFile(proof)
			if action == "approve" {
				if string(content) != "private-marker" {
					t.Fatal(err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("unexpected write")
			}
			called, decisions := 0, 0
			for _, e := range f.ledger(t) {
				if strings.Contains(string(e.Payload), "private-marker") {
					t.Fatal("private arguments leaked")
				}
				if e.EventType == "tool.called" {
					called++
				}
				if e.EventType == "approval.approved" || e.EventType == "approval.rejected" {
					decisions++
				}
			}
			if (action == "approve") != (called == 1) || called > 1 || action != "cancel" && decisions != 1 {
				t.Fatal(called, decisions)
			}
		})
	}
}
