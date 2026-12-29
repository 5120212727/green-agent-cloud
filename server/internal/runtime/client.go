// Package runtime is the control plane's client to the Python Agent Runtime.
//
// It wraps the generated gRPC stub and turns the guarded execution stream
// into a callback, so the HTTP layer can
// consume events and persist them without knowing about gRPC details.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	agentruntimev1 "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
)

// Client is a thin wrapper over the AgentRuntime gRPC client.
type Client struct {
	conn   *grpc.ClientConn
	client agentruntimev1.AgentRuntimeClient
}

// NewClient dials the Runtime's gRPC endpoint. Callers must Close the client.
func NewClient(ctx context.Context, addr string) (*Client, error) {
	conn, err := grpc.NewClient(
		addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, fmt.Errorf("dial runtime: %w", err)
	}
	return &Client{
		conn:   conn,
		client: agentruntimev1.NewAgentRuntimeClient(conn),
	}, nil
}

// Close releases the underlying connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// ExecuteRun serializes durable event handling and replies while monitoring transport errors.
func (c *Client) ExecuteRun(ctx context.Context, req *agentruntimev1.RunRequest, admit func() error, decide func(context.Context, string) (string, error), consume func(*agentruntimev1.RunEvent) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.client.ExecuteGuarded(ctx)
	if err != nil {
		return err
	}
	if err = stream.Send(req); err != nil {
		return err
	}
	headers, err := stream.Header()
	if err != nil {
		return err
	}
	if ids := headers.Get("registered"); len(ids) != 1 || ids[0] != req.RunId {
		if _, err := stream.Recv(); err != nil {
			return err
		}
		return fmt.Errorf("missing runtime registration")
	}
	if ack := headers.Get("tool-ack"); len(ack) != 1 || ack[0] != "v1" {
		return fmt.Errorf("runtime lacks tool admission support")
	}
	if bridge := headers.Get("approval-bridge"); len(bridge) != 1 || bridge[0] != "v1" {
		return fmt.Errorf("runtime lacks approval bridge support")
	}
	if err = admit(); err != nil {
		return err
	}
	if err = stream.Send(&agentruntimev1.RunRequest{RunId: req.RunId}); err != nil {
		return err
	}
	// Keep one reader active even during a human wait. The unbuffered
	// handoff bounds read-ahead; only this caller persists events and sends.
	incoming := make(chan received)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			ev, err := stream.Recv()
			select {
			case incoming <- received{ev, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var waits sync.WaitGroup
	defer func() { cancel(); <-stopped; waits.Wait() }()
	var pending string
	var decision <-chan outcome
	var sentTool bool
	handled := make(map[string]bool)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-decision:
			if result.err != nil {
				return result.err
			}
			if err := admit(); err != nil {
				return err
			}
			if err := stream.Send(&agentruntimev1.RunRequest{RunId: req.RunId, ApprovalEventId: pending, ApprovalDecision: result.value}); err != nil {
				return err
			}
			pending, decision = "", nil
		case msg := <-incoming:
			if msg.err != nil {
				return msg.err
			}
			ev := msg.event
			if pending != "" && !handled[ev.EventId] {
				return fmt.Errorf("unexpected event while awaiting approval")
			}
			// Validate every replay, including private arguments, before suppressing replies.
			if err := consume(ev); err != nil {
				return err
			}
			switch ev.EventType {
			case "approval.required", "tool.called":
				if handled[ev.EventId] {
					continue
				}
				handled[ev.EventId] = true
				if ev.EventType == "approval.required" {
					pending = ev.EventId
					ch := make(chan outcome, 1)
					decision = ch
					waits.Add(1)
					go func(id string) {
						defer waits.Done()
						value, err := decide(ctx, id)
						ch <- outcome{value, err}
					}(pending)
					continue
				}
				if err := admit(); err != nil {
					if !sentTool && errors.Is(err, context.Canceled) && ctx.Err() == nil {
						return ErrCancelledBeforeTool
					}
					return err
				}
				// Even a failed Send can leave delivery ambiguous.
				sentTool = true
				if err := stream.Send(&agentruntimev1.RunRequest{RunId: req.RunId, ToolEventId: ev.EventId}); err != nil {
					return err
				}
			case "run.completed", "run.failed", "run.cancelled", "run.timeout":
				return nil
			}
		}
	}
}

// ErrCancelledBeforeTool means persistent cancellation fenced the first tool ACK.
var ErrCancelledBeforeTool = errors.New("cancelled before first tool admission")

type received struct {
	event *agentruntimev1.RunEvent
	err   error
}
type outcome struct {
	value string
	err   error
}

// CancelRun asks the Runtime to cancel an in-flight run. It returns whether
// the runtime accepted the cancellation request.
func (c *Client) CancelRun(ctx context.Context, runID, reason string) (bool, error) {
	resp, err := c.client.CancelRun(ctx, &agentruntimev1.CancelRunRequest{
		RunId:  runID,
		Reason: reason,
	})
	if err != nil {
		return false, fmt.Errorf("cancel run: %w", err)
	}
	return resp.GetAccepted(), nil
}
