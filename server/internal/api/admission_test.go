package api

import (
	"context"
	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	rt "github.com/5120212727/green-agent-cloud/server/internal/runtime"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"net"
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
	if err := stream.SendHeader(metadata.Pairs("registered", req.RunId, "tool-ack", "v1")); err != nil {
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
