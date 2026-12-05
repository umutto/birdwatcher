package nats_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	bwnats "github.com/umutto/birdwatcher/shared/nats"
)

type mockMsg struct {
	jetstream.Msg
	meta     *jetstream.MsgMetadata
	metaErr  error
	nakDelay time.Duration
	nakErr   error
}

func (m *mockMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return m.meta, m.metaErr
}

func (m *mockMsg) NakWithDelay(delay time.Duration) error {
	m.nakDelay = delay
	return m.nakErr
}

func TestDefaultConsumerConfig(t *testing.T) {
	t.Parallel()

	const wantAckWait = 30 * time.Second

	t.Run("returns expected defaults", func(t *testing.T) {
		t.Parallel()

		subjects := []string{bwnats.SubjectPageFetchRequested}
		cfg := bwnats.DefaultConsumerConfig("scraper-consumer", subjects)

		if cfg.Durable != "scraper-consumer" {
			t.Errorf("Durable = %q, want %q", cfg.Durable, "scraper-consumer")
		}
		if !slices.Equal(cfg.FilterSubjects, subjects) {
			t.Errorf("FilterSubjects = %v, want %v", cfg.FilterSubjects, subjects)
		}
		if cfg.MaxDeliver != bwnats.DefaultMaxDeliver {
			t.Errorf("MaxDeliver = %d, want %d", cfg.MaxDeliver, bwnats.DefaultMaxDeliver)
		}
		if len(cfg.BackOff) != 0 {
			t.Errorf("BackOff = %v, want empty", cfg.BackOff)
		}
		if cfg.AckWait != wantAckWait {
			t.Errorf("AckWait = %v, want %v", cfg.AckWait, wantAckWait)
		}
	})

	t.Run("creates and updates consumer on JetStream server", func(t *testing.T) {
		t.Parallel()

		client := createTestClient(t)
		ctx := context.Background()

		if _, err := client.CreateOrUpdateStream(ctx, bwnats.DefaultStreamConfig()); err != nil {
			t.Fatalf("CreateOrUpdateStream() unexpected error: %v", err)
		}

		subjects := []string{bwnats.SubjectPageFetchRequested, bwnats.SubjectPageFetchFailed}
		cfg := bwnats.DefaultConsumerConfig("test-consumer", subjects)

		_, err := client.JS.CreateOrUpdateConsumer(ctx, bwnats.DefaultStreamName, cfg)
		if err != nil {
			t.Fatalf("CreateOrUpdateConsumer() unexpected error: %v", err)
		}

		// Calling CreateOrUpdateConsumer again must be idempotent across service restarts.
		cons, err := client.JS.CreateOrUpdateConsumer(ctx, bwnats.DefaultStreamName, cfg)
		if err != nil {
			t.Fatalf("CreateOrUpdateConsumer() second call unexpected error: %v", err)
		}

		info, err := cons.Info(ctx)
		if err != nil {
			t.Fatalf("Info() unexpected error: %v", err)
		}

		if info.Config.Durable != cfg.Durable {
			t.Errorf("Durable = %q, want %q", info.Config.Durable, cfg.Durable)
		}
		if !slices.Equal(info.Config.FilterSubjects, subjects) {
			t.Errorf("FilterSubjects = %v, want %v", info.Config.FilterSubjects, subjects)
		}
		if info.Config.MaxDeliver != bwnats.DefaultMaxDeliver {
			t.Errorf("MaxDeliver = %d, want %d", info.Config.MaxDeliver, bwnats.DefaultMaxDeliver)
		}
		if len(info.Config.BackOff) != 0 {
			t.Errorf("BackOff = %v, want empty", info.Config.BackOff)
		}
		if info.Config.AckWait != wantAckWait {
			t.Errorf("AckWait = %v, want %v", info.Config.AckWait, wantAckWait)
		}
	})
}

func TestNakWithBackoff(t *testing.T) {
	t.Parallel()

	nakErr := errors.New("connection closed")

	tests := []struct {
		name      string
		meta      *jetstream.MsgMetadata
		metaErr   error
		nakErr    error
		wantDelay time.Duration
		wantErr   error
	}{
		{
			name:      "first delivery uses 1s delay",
			meta:      &jetstream.MsgMetadata{NumDelivered: 1},
			wantDelay: 1 * time.Second,
		},
		{
			name:      "second delivery uses 5s delay",
			meta:      &jetstream.MsgMetadata{NumDelivered: 2},
			wantDelay: 5 * time.Second,
		},
		{
			name:      "third delivery uses 15s delay",
			meta:      &jetstream.MsgMetadata{NumDelivered: 3},
			wantDelay: 15 * time.Second,
		},
		{
			name:      "delivery beyond schedule clamps to last delay",
			meta:      &jetstream.MsgMetadata{NumDelivered: 4},
			wantDelay: 15 * time.Second,
		},
		{
			name:      "zero delivery count falls back to initial delay",
			meta:      &jetstream.MsgMetadata{NumDelivered: 0},
			wantDelay: 1 * time.Second,
		},
		{
			name:      "metadata error falls back to initial delay",
			metaErr:   errors.New("invalid reply subject"),
			wantDelay: 1 * time.Second,
		},
		{
			name:      "nil metadata falls back to initial delay",
			wantDelay: 1 * time.Second,
		},
		{
			name:      "propagates NakWithDelay error",
			meta:      &jetstream.MsgMetadata{NumDelivered: 1},
			nakErr:    nakErr,
			wantDelay: 1 * time.Second,
			wantErr:   nakErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			msg := &mockMsg{meta: tt.meta, metaErr: tt.metaErr, nakErr: tt.nakErr}
			err := bwnats.NakWithBackoff(msg)

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("NakWithBackoff() error = %v, want %v", err, tt.wantErr)
			}
			if msg.nakDelay != tt.wantDelay {
				t.Errorf("nakDelay = %v, want %v", msg.nakDelay, tt.wantDelay)
			}
		})
	}
}
