// Package consumer provides NATS JetStream event handlers for the scraper service.
package consumer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	birdwatcherv1 "github.com/umutto/birdwatcher/gen/go/birdwatcher/v1"
	"github.com/umutto/birdwatcher/services/scraper/internal/fetcher"
	"github.com/umutto/birdwatcher/services/scraper/internal/parser"
	"github.com/umutto/birdwatcher/shared/nats"
)

const (
	defaultConsumerName = "scraper-consumer"
)

var filterSubjects = []string{
	nats.SubjectPageFetchRequested,
}

// PageFetcher retrieves raw HTML bytes from a target URL.
type PageFetcher interface {
	Fetch(ctx context.Context, targetURL string) ([]byte, error)
}

// EventPublisher dispatches scraped page content, discovered links, and fetch failures to JetStream.
type EventPublisher interface {
	PublishURLDiscovered(ctx context.Context, jobID, parentURL string, depth int32, newURLs []string) error
	PublishPageScraped(ctx context.Context, jobID, pageURL, title, bodyText string, imageURLs []string) error
	PublishPageFetchFailed(ctx context.Context, jobID, pageURL string, depth, statusCode int32, reason string) error
}

// Consumer processes PageFetchRequested events from NATS JetStream.
type Consumer struct {
	log       *slog.Logger
	fetcher   PageFetcher
	publisher EventPublisher
	js        jetstream.JetStream
	workers   int
}

// New creates a JetStream event consumer with the given worker concurrency.
func New(log *slog.Logger, fetcher PageFetcher, publisher EventPublisher, js jetstream.JetStream, workers int) *Consumer {
	return &Consumer{
		log:       log,
		fetcher:   fetcher,
		publisher: publisher,
		js:        js,
		workers:   max(workers, 1),
	}
}

// Start provisions the durable JetStream consumer, begins processing pipeline events,
// and blocks until the context is canceled.
func (c *Consumer) Start(ctx context.Context) error {
	c.log.InfoContext(
		ctx,
		"starting jetstream consumer",
		slog.String("consumer", defaultConsumerName),
		slog.Int("workers", c.workers),
	)
	cons, err := c.js.CreateOrUpdateConsumer(
		ctx,
		nats.DefaultStreamName,
		nats.DefaultConsumerConfig(defaultConsumerName, filterSubjects),
	)
	if err != nil {
		return fmt.Errorf("create or update consumer: %w", err)
	}

	sem := make(chan struct{}, c.workers)
	var wg sync.WaitGroup

	cc, err := cons.Consume(func(msg jetstream.Msg) {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return
		}

		wg.Go(func() {
			defer func() { <-sem }()
			c.handleMessage(ctx, msg)
		})
	})
	if err != nil {
		return fmt.Errorf("consume: %w", err)
	}

	<-ctx.Done()
	c.log.InfoContext(ctx, "shutting down jetstream consumer", slog.String("consumer", defaultConsumerName))
	cc.Stop()
	<-cc.Closed()
	wg.Wait()

	return nil
}

// handleMessage routes incoming JetStream messages to their respective event handlers.
func (c *Consumer) handleMessage(ctx context.Context, msg jetstream.Msg) {
	switch msg.Subject() {
	case nats.SubjectPageFetchRequested:
		if err := c.handlePageFetchRequested(ctx, msg); err != nil {
			c.log.ErrorContext(ctx, "handle page fetch requested", slog.Any("error", err))
		}
	default:
		c.log.WarnContext(ctx, "unknown subject", slog.String("subject", msg.Subject()))
		_ = msg.Term()
	}
}

// handlePageFetchRequested fetches the target URL, parses its HTML, and publishes the results.
func (c *Consumer) handlePageFetchRequested(ctx context.Context, msg jetstream.Msg) error {
	var evt birdwatcherv1.PageFetchRequested
	if err := proto.Unmarshal(msg.Data(), &evt); err != nil {
		_ = msg.Term()
		return fmt.Errorf("unmarshal: %w", err)
	}

	jobID, err := uuid.Parse(evt.GetMeta().GetJobId())
	if err != nil {
		_ = msg.Term()
		return fmt.Errorf("parse job_id: %w", err)
	}

	body, err := c.fetcher.Fetch(ctx, evt.GetUrl())
	if err != nil {
		return c.handleFetchError(ctx, msg, jobID.String(), evt.GetUrl(), evt.GetDepth(), err)
	}

	res, err := parser.Parse(evt.GetUrl(), bytes.NewReader(body))
	if err != nil {
		if pubErr := c.failFetch(ctx, msg, jobID.String(), evt.GetUrl(), evt.GetDepth(), 0, err.Error()); pubErr != nil {
			return pubErr
		}
		return fmt.Errorf("parse: %w", err)
	}

	if err := c.publisher.PublishPageScraped(ctx, jobID.String(), evt.GetUrl(), res.Title, res.BodyText, res.ImageURLs); err != nil {
		_ = nats.NakWithBackoff(msg)
		return fmt.Errorf("publish page scraped: %w", err)
	}

	if err := c.publisher.PublishURLDiscovered(ctx, jobID.String(), evt.GetUrl(), evt.GetDepth(), res.Links); err != nil {
		_ = nats.NakWithBackoff(msg)
		return fmt.Errorf("publish url discovered: %w", err)
	}

	if err := msg.Ack(); err != nil {
		return fmt.Errorf("ack: %w", err)
	}
	return nil
}

// handleFetchError retries transient fetch errors until the final delivery,
// and notifies frontier via PageFetchFailed when giving up permanently.
func (c *Consumer) handleFetchError(
	ctx context.Context,
	msg jetstream.Msg,
	jobID, pageURL string,
	depth int32,
	fetchErr error,
) error {
	if !errors.Is(fetchErr, fetcher.ErrPermanent) {
		meta, metaErr := msg.Metadata()
		isFinalAttempt := metaErr == nil && meta != nil && meta.NumDelivered >= nats.DefaultMaxDeliver
		if !isFinalAttempt {
			_ = nats.NakWithBackoff(msg)
			return fmt.Errorf("fetch: %w", fetchErr)
		}
	}

	var statusCode int32
	if statusErr, ok := errors.AsType[*fetcher.StatusError](fetchErr); ok {
		statusCode = int32(statusErr.StatusCode)
	}

	if pubErr := c.failFetch(ctx, msg, jobID, pageURL, depth, statusCode, fetchErr.Error()); pubErr != nil {
		return pubErr
	}
	return fmt.Errorf("fetch: %w", fetchErr)
}

// failFetch notifies frontier that a URL permanently failed, terminating the message on success.
func (c *Consumer) failFetch(
	ctx context.Context,
	msg jetstream.Msg,
	jobID, pageURL string,
	depth, statusCode int32,
	reason string,
) error {
	if err := c.publisher.PublishPageFetchFailed(ctx, jobID, pageURL, depth, statusCode, reason); err != nil {
		_ = nats.NakWithBackoff(msg)
		return fmt.Errorf("publish page fetch failed: %w", err)
	}
	_ = msg.Term()
	return nil
}
