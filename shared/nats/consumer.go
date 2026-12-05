package nats

import (
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// DefaultMaxDeliver is the maximum number of delivery attempts before JetStream drops a message.
const DefaultMaxDeliver = 4

// defaultAckWait is how long JetStream waits for a consumer acknowledgment before redelivering.
const defaultAckWait = 30 * time.Second

// retryBackoff defines the redelivery delays applied by NakWithBackoff for each failed attempt.
var retryBackoff = []time.Duration{
	1 * time.Second,
	5 * time.Second,
	15 * time.Second,
}

// DefaultConsumerConfig returns a durable JetStream consumer configuration with bounded deliveries.
func DefaultConsumerConfig(durable string, filterSubjects []string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:        durable,
		FilterSubjects: filterSubjects,
		MaxDeliver:     DefaultMaxDeliver,
		AckWait:        defaultAckWait,
	}
}

// NakWithBackoff negatively acknowledges msg with an escalating redelivery delay
// based on its delivery attempt, falling back to the initial delay if metadata is unavailable.
func NakWithBackoff(msg jetstream.Msg) error {
	delay := retryBackoff[0]
	if meta, err := msg.Metadata(); err == nil && meta != nil && meta.NumDelivered > 0 {
		idx := min(meta.NumDelivered-1, uint64(len(retryBackoff)-1))
		delay = retryBackoff[idx]
	}
	if err := msg.NakWithDelay(delay); err != nil {
		return fmt.Errorf("nats: nak with delay %s: %w", delay, err)
	}
	return nil
}
