package consumer_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	birdwatcherv1 "github.com/umutto/birdwatcher/gen/go/birdwatcher/v1"
	"github.com/umutto/birdwatcher/services/frontier/internal/consumer"
	"github.com/umutto/birdwatcher/services/frontier/internal/engine"
	"github.com/umutto/birdwatcher/shared/nats"
)

// mockEventHandler records call arguments and returns a configured error.
type mockEventHandler struct {
	err error

	jobID          string
	parentURL      string
	parentDepth    int32
	discoveredURLs []string
	failedURL      string
	failedDepth    int32
	failedReason   string
}

// HandleDiscoveredURLs captures arguments and returns the configured mock error.
func (m *mockEventHandler) HandleDiscoveredURLs(
	_ context.Context,
	jobID, parentURL string,
	parentDepth int32,
	discoveredURLs []string,
) error {
	m.jobID = jobID
	m.parentURL = parentURL
	m.parentDepth = parentDepth
	m.discoveredURLs = discoveredURLs
	return m.err
}

// HandlePageFetchFailed captures arguments and returns the configured mock error.
func (m *mockEventHandler) HandlePageFetchFailed(
	_ context.Context,
	jobID, failedURL string,
	depth int32,
	reason string,
) error {
	m.jobID = jobID
	m.failedURL = failedURL
	m.failedDepth = depth
	m.failedReason = reason
	return m.err
}

// mockMsg implements jetstream.Msg for unit testing.
type mockMsg struct {
	jetstream.Msg
	subject string
	data    []byte
	acked   bool
	naked   bool
	termed  bool
}

func (m *mockMsg) Subject() string                  { return m.subject }
func (m *mockMsg) Data() []byte                     { return m.data }
func (m *mockMsg) Ack() error                       { m.acked = true; return nil }
func (m *mockMsg) NakWithDelay(time.Duration) error { m.naked = true; return nil }
func (m *mockMsg) Term() error                      { m.termed = true; return nil }
func (m *mockMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{NumDelivered: 1}, nil
}

func TestConsumer_HandleMessage(t *testing.T) {
	t.Parallel()

	validJobID := uuid.New().String()
	validDiscoveredData, err := proto.Marshal(&birdwatcherv1.UrlDiscovered{
		Meta: &birdwatcherv1.EventMetadata{
			JobId: validJobID,
		},
		ParentUrl: "https://audubon.org/birds",
		NewUrls:   []string{"https://audubon.org/birds/puffin", "https://audubon.org/birds/robin"},
		Depth:     1,
	})
	if err != nil {
		t.Fatalf("marshal url discovered proto: %v", err)
	}

	validFailedData, err := proto.Marshal(&birdwatcherv1.PageFetchFailed{
		Meta: &birdwatcherv1.EventMetadata{
			JobId: validJobID,
		},
		Url:        "https://audubon.org/birds/missing",
		Depth:      2,
		StatusCode: 404,
		Reason:     "unexpected status code: 404",
	})
	if err != nil {
		t.Fatalf("marshal page fetch failed proto: %v", err)
	}

	tests := []struct {
		name       string
		subject    string
		data       []byte
		handlerErr error
		wantAck    bool
		wantNak    bool
		wantTerm   bool
	}{
		{
			name:    "valid url discovered acks and forwards to handler",
			subject: nats.SubjectUrlDiscovered,
			data:    validDiscoveredData,
			wantAck: true,
		},
		{
			name:     "malformed url discovered protobuf terms message",
			subject:  nats.SubjectUrlDiscovered,
			data:     []byte("not-a-valid-proto"),
			wantTerm: true,
		},
		{
			name:    "invalid url discovered job_id terms message",
			subject: nats.SubjectUrlDiscovered,
			data: func() []byte {
				b, _ := proto.Marshal(&birdwatcherv1.UrlDiscovered{
					Meta: &birdwatcherv1.EventMetadata{JobId: "not-a-uuid"},
				})
				return b
			}(),
			wantTerm: true,
		},
		{
			name:       "url discovered job not found terms message",
			subject:    nats.SubjectUrlDiscovered,
			data:       validDiscoveredData,
			handlerErr: engine.ErrJobNotFound,
			wantTerm:   true,
		},
		{
			name:       "url discovered handler error naks message",
			subject:    nats.SubjectUrlDiscovered,
			data:       validDiscoveredData,
			handlerErr: errors.New("valkey timeout"),
			wantNak:    true,
		},
		{
			name:    "valid page fetch failed acks and forwards to handler",
			subject: nats.SubjectPageFetchFailed,
			data:    validFailedData,
			wantAck: true,
		},
		{
			name:     "malformed page fetch failed protobuf terms message",
			subject:  nats.SubjectPageFetchFailed,
			data:     []byte("not-a-valid-proto"),
			wantTerm: true,
		},
		{
			name:       "page fetch failed job not found terms message",
			subject:    nats.SubjectPageFetchFailed,
			data:       validFailedData,
			handlerErr: engine.ErrJobNotFound,
			wantTerm:   true,
		},
		{
			name:       "page fetch failed handler error naks message",
			subject:    nats.SubjectPageFetchFailed,
			data:       validFailedData,
			handlerErr: errors.New("nats timeout"),
			wantNak:    true,
		},
		{
			name:     "unknown subject terms message",
			subject:  "birdwatcher.v1.unknown.subject",
			data:     validDiscoveredData,
			wantTerm: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			handler := &mockEventHandler{err: tt.handlerErr}
			c := consumer.New(
				slog.New(slog.DiscardHandler),
				handler,
				nil,
			)

			msg := &mockMsg{
				subject: tt.subject,
				data:    tt.data,
			}

			c.HandleMessage(context.Background(), msg)

			if msg.acked != tt.wantAck {
				t.Errorf("acked = %v, want %v", msg.acked, tt.wantAck)
			}
			if msg.naked != tt.wantNak {
				t.Errorf("naked = %v, want %v", msg.naked, tt.wantNak)
			}
			if msg.termed != tt.wantTerm {
				t.Errorf("termed = %v, want %v", msg.termed, tt.wantTerm)
			}

			if tt.wantAck && tt.subject == nats.SubjectUrlDiscovered {
				if handler.jobID != validJobID {
					t.Errorf("jobID = %q, want %q", handler.jobID, validJobID)
				}
				if handler.parentURL != "https://audubon.org/birds" {
					t.Errorf("parentURL = %q, want https://audubon.org/birds", handler.parentURL)
				}
				if handler.parentDepth != 1 {
					t.Errorf("parentDepth = %d, want 1", handler.parentDepth)
				}
				if len(handler.discoveredURLs) != 2 {
					t.Errorf("discoveredURLs length = %d, want 2", len(handler.discoveredURLs))
				}
			}

			if tt.wantAck && tt.subject == nats.SubjectPageFetchFailed {
				if handler.jobID != validJobID {
					t.Errorf("jobID = %q, want %q", handler.jobID, validJobID)
				}
				if handler.failedURL != "https://audubon.org/birds/missing" {
					t.Errorf("failedURL = %q, want https://audubon.org/birds/missing", handler.failedURL)
				}
				if handler.failedDepth != 2 {
					t.Errorf("failedDepth = %d, want 2", handler.failedDepth)
				}
				if handler.failedReason != "unexpected status code: 404" {
					t.Errorf("failedReason = %q, want unexpected status code: 404", handler.failedReason)
				}
			}
		})
	}
}
