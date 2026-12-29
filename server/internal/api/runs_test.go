package api

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestStreamCursor(t *testing.T) {
	cases := []struct {
		name, target, last string
		want               int64
		ok                 bool
	}{
		{"default", "/stream", "", 0, true},
		{"after", "/stream?after=12", "", 12, true},
		{"last event wins", "/stream?after=12", "13", 13, true},
		{"invalid last falls back", "/stream?after=12", "bad", 12, true},
		{"invalid", "/stream?after=-1", "", 0, false},
		{"invalid last without after", "/stream", "bad", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tc.target, nil)
			if tc.last != "" {
				req.Header.Set("Last-Event-ID", tc.last)
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = req
			got, ok := streamCursor(ctx)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("got (%d, %v), want (%d, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}
