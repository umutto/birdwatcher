// Package consumer provides NATS JetStream event handlers for the frontier service.
package consumer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	birdwatcherv1 "github.com/umutto/birdwatcher/gen/go/birdwatcher/v1"
	"github.com/umutto/birdwatcher/services/frontier/internal/engine"
	"github.com/umutto/birdwatcher/shared/nats"
)

const (
	defaultConsumerName = "frontier-consumer"
)

var filterSubjects = []string{
	nats.SubjectUrlDiscovered,
	nats.SubjectPageFetchFailed,
}

// EventHandler processes crawl discovery and fetch failure events for active jobs.
type EventHandler interface {
	HandleDiscoveredURLs(ctx context.Context, jobID, parentURL string, parentDepth int32, discoveredURLs []string) error
	HandlePageFetchFailed(ctx context.Context, jobID, failedURL string, depth int32, reason string) error
}

// Consumer processes UrlDiscovered and PageFetchFailed events from NATS JetStream.
type Consumer struct {
	log     *slog.Logger
	handler EventHandler
	js      jetstream.JetStream
}

// New creates a new JetStream event consumer.
func New(log *slog.Logger, handler EventHandler, js jetstream.JetStream) *Consumer {
	return &Consumer{
		log:     log,
		handler: handler,
		js:      js,
	}
}

// Start provisions the durable JetStream consumer, begins processing pipeline events,
// and blocks until the context is canceled.
func (c *Consumer) Start(ctx context.Context) error {
	c.log.InfoContext(ctx, "starting jetstream consumer", slog.String("consumer", defaultConsumerName))
	cons, err := c.js.CreateOrUpdateConsumer(
		ctx,
		nats.DefaultStreamName,
		nats.DefaultConsumerConfig(defaultConsumerName, filterSubjects),
	)
	if err != nil {
		return fmt.Errorf("create or update consumer: %w", err)
	}

	cc, err := cons.Consume(func(msg jetstream.Msg) { c.handleMessage(ctx, msg) })
	if err != nil {
		return fmt.Errorf("consume: %w", err)
	}

	<-ctx.Done()
	c.log.InfoContext(ctx, "shutting down jetstream consumer", slog.String("consumer", defaultConsumerName))
	cc.Stop()
	<-cc.Closed()

	return nil
}

// handleMessage routes incoming JetStream messages to their respective event handlers.
func (c *Consumer) handleMessage(ctx context.Context, msg jetstream.Msg) {
	switch msg.Subject() {
	case nats.SubjectUrlDiscovered:
		if err := c.handleURLDiscovered(ctx, msg); err != nil {
			c.log.ErrorContext(ctx, "handle url discovered", slog.Any("error", err))
		}
	case nats.SubjectPageFetchFailed:
		if err := c.handlePageFetchFailed(ctx, msg); err != nil {
			c.log.ErrorContext(ctx, "handle page fetch failed", slog.Any("error", err))
		}
	default:
		c.log.WarnContext(ctx, "unknown subject", slog.String("subject", msg.Subject()))
		_ = msg.Term()
	}
}

// handleURLDiscovered forwards discovered page links to the crawl engine.
func (c *Consumer) handleURLDiscovered(ctx context.Context, msg jetstream.Msg) error {
	var evt birdwatcherv1.UrlDiscovered
	if err := proto.Unmarshal(msg.Data(), &evt); err != nil {
		_ = msg.Term()
		return fmt.Errorf("unmarshal: %w", err)
	}

	jobID, err := uuid.Parse(evt.GetMeta().GetJobId())
	if err != nil {
		_ = msg.Term()
		return fmt.Errorf("parse job_id: %w", err)
	}

	if err := c.handler.HandleDiscoveredURLs(ctx, jobID.String(), evt.GetParentUrl(), evt.GetDepth(), evt.GetNewUrls()); err != nil {
		if errors.Is(err, engine.ErrJobNotFound) {
			_ = msg.Term()
		} else {
			_ = nats.NakWithBackoff(msg)
		}
		return fmt.Errorf("handle discovered urls: %w", err)
	}

	if err := msg.Ack(); err != nil {
		return fmt.Errorf("ack: %w", err)
	}
	return nil
}

// handlePageFetchFailed notifies the crawl engine that a page fetch failed permanently.
func (c *Consumer) handlePageFetchFailed(ctx context.Context, msg jetstream.Msg) error {
	var evt birdwatcherv1.PageFetchFailed
	if err := proto.Unmarshal(msg.Data(), &evt); err != nil {
		_ = msg.Term()
		return fmt.Errorf("unmarshal: %w", err)
	}

	jobID, err := uuid.Parse(evt.GetMeta().GetJobId())
	if err != nil {
		_ = msg.Term()
		return fmt.Errorf("parse job_id: %w", err)
	}

	if err := c.handler.HandlePageFetchFailed(ctx, jobID.String(), evt.GetUrl(), evt.GetDepth(), evt.GetReason()); err != nil {
		if errors.Is(err, engine.ErrJobNotFound) {
			_ = msg.Term()
		} else {
			_ = nats.NakWithBackoff(msg)
		}
		return fmt.Errorf("handle page fetch failed: %w", err)
	}

	if err := msg.Ack(); err != nil {
		return fmt.Errorf("ack: %w", err)
	}
	return nil
}
