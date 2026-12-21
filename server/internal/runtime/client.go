// Package runtime is the control plane's client to the Python Agent Runtime.
//
// It wraps the generated gRPC stub and turns the server-streaming ExecuteRun
// into a Go channel of *agentruntimev1.RunEvent, so the HTTP layer can
// consume events and persist them without knowing about gRPC details.
package runtime

import (
	"context"
	"fmt"
	"io"
	"log/slog"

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

// ExecuteRun starts a run and returns a channel of events, a cancel function,
// and any immediate dial/stream error. The channel is closed by the sender
// when the stream ends (terminal event or EOF); the caller ranges over it.
//
// The returned cancel function tears down the stream client-side.
func (c *Client) ExecuteRun(ctx context.Context, req *agentruntimev1.RunRequest) (
	<-chan *agentruntimev1.RunEvent,
	func(),
	error,
) {
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := c.client.ExecuteRun(streamCtx, req)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("execute run: %w", err)
	}

	events := make(chan *agentruntimev1.RunEvent)

	go func() {
		defer close(events)
		for {
			ev, err := stream.Recv()
			if err == io.EOF {
				return
			}
			if err != nil {
				slog.Error("runtime event stream ended with error",
					"run_id", req.GetRunId(), "error", err)
				return
			}
			events <- ev
		}
	}()

	return events, cancel, nil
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
