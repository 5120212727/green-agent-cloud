package api

import (
	"encoding/json"
	"testing"
	"time"

	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

func TestTransition(t *testing.T) {
	tests := []struct {
		from  model.RunStatus
		event string
		want  model.RunStatus
		valid bool
	}{
		{model.StatusPending, "run.created", model.StatusPending, true},
		{model.StatusPending, "run.started", model.StatusRunning, true},
		{model.StatusRunning, "step.started", model.StatusRunning, true},
		{model.StatusRunning, "run.completed", model.StatusCompleted, true},
		{model.StatusRunning, "control.failed", model.StatusFailed, true},
		{model.StatusRunning, "control.timeout", model.StatusTimeout, true},
		{model.StatusCompleted, "step.completed", model.StatusCompleted, false},
		{model.StatusPending, "step.started", model.StatusPending, false},
	}
	for _, tt := range tests {
		t.Run(tt.event+"-"+string(tt.from), func(t *testing.T) {
			got, err := transition(tt.from, tt.event)
			if (err == nil) != tt.valid {
				t.Fatalf("transition error %v, want valid %t", err, tt.valid)
			}
			if got != tt.want {
				t.Fatalf("got %s want %s", got, tt.want)
			}
		})
	}
}

func TestDecodeEventRejectsWrongRunAndInvalidPayload(t *testing.T) {
	runID := uuid.New()
	base := &pb.RunEvent{EventId: uuid.NewString(), RunId: runID.String(), Sequence: 1, EventType: "run.created", Payload: []byte(`{}`), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if _, err := decodeEvent(runID, base); err != nil {
		t.Fatal(err)
	}
	other := proto.Clone(base).(*pb.RunEvent)
	other.RunId = uuid.NewString()
	if _, err := decodeEvent(runID, other); err == nil {
		t.Fatal("accepted event from another run")
	}
	other = proto.Clone(base).(*pb.RunEvent)
	other.Payload = json.RawMessage(`not-json`)
	if _, err := decodeEvent(runID, other); err == nil {
		t.Fatal("accepted invalid JSON payload")
	}
}
