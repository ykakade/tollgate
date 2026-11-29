// Package alert sends the spend alerts of Tollgate to webhooks (ADR 0037).
//
// A Sender has a bounded queue and a small number of workers. Send never
// blocks: if the queue is full, the alert goes to the log only. Each
// delivery has a short timeout and a bounded number of attempts, so a slow
// or failed webhook never slows or fails a request.
package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// Headers of a webhook request.
const (
	// TimestampHeader holds the Unix time of the attempt, in seconds.
	TimestampHeader = "X-Tollgate-Timestamp"
	// SignatureHeader holds "sha256=" and the hex HMAC-SHA256 of the
	// timestamp, ".", and the body, with the secret of the webhook.
	SignatureHeader = "X-Tollgate-Signature"
)

// Defaults of a Sender.
const (
	DefaultTimeout   = 5 * time.Second
	DefaultAttempts  = 3
	DefaultBackoff   = time.Second
	DefaultQueueSize = 256
	DefaultWorkers   = 4
)

// maxResponseBytes is the most that a Sender reads of a webhook response.
const maxResponseBytes = 4 << 10

// Results of a delivery, for the metrics.
const (
	ResultSent    = "sent"
	ResultFailed  = "failed"
	ResultDropped = "dropped"
)

// Event is one spend alert: the spend of a budget reached a part of its
// limit in one window. It is the JSON body of a webhook request.
type Event struct {
	// ID is the same for each delivery of one alert, so that a receiver
	// can drop a second delivery.
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	// TenantID is the tenant of the budget, and KeyID is the key of a key
	// budget, or "".
	TenantID string `json:"tenant_id"`
	KeyID    string `json:"key_id,omitempty"`
	// Budget is "tenant" or "key".
	Budget string `json:"budget"`
	// Window is "month" or "session", and Period names the window: the
	// month in the form 2026-11, or the session ID.
	Window string `json:"window"`
	Period string `json:"period"`
	// Mode is "hard" or "soft".
	Mode string `json:"mode"`
	// Threshold is the ratio of the alert, for example 0.8.
	Threshold     float64 `json:"threshold"`
	SpendMicroUSD int64   `json:"spend_micro_usd"`
	LimitMicroUSD int64   `json:"limit_micro_usd"`
	// SpendUSD and LimitUSD are the same amounts in USD, as text.
	SpendUSD string `json:"spend_usd"`
	LimitUSD string `json:"limit_usd"`
}

// Webhook is an endpoint that receives alerts.
type Webhook struct {
	URL    string
	Secret []byte
}

// Sign returns the value of SignatureHeader for a body that is sent at
// the Unix time timestamp.
func Sign(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify reports whether signature is the signature of body at timestamp.
// Receivers in Go can use it. It does not check the age of timestamp.
func Verify(secret []byte, timestamp string, body []byte, signature string) bool {
	return hmac.Equal([]byte(Sign(secret, timestamp, body)), []byte(signature))
}

// Options are the settings of a Sender. A zero value uses the defaults.
type Options struct {
	// Client sends the requests. If nil, the Sender uses a client that
	// does not follow redirects.
	Client *http.Client
	// Timeout is the longest time of one attempt.
	Timeout time.Duration
	// Attempts is the largest number of attempts for one alert.
	Attempts int
	// Backoff is the wait before the second attempt. It doubles for each
	// later attempt.
	Backoff time.Duration
	// QueueSize is the largest number of alerts that wait for a worker.
	QueueSize int
	// Workers is the number of deliveries at the same time.
	Workers int
	// Logger receives a warning for each alert that was not delivered.
	Logger *slog.Logger
	// OnResult, if not nil, gets ResultSent, ResultFailed or ResultDropped
	// for each alert.
	OnResult func(result string)
	// Now returns the current time. If nil, the Sender uses time.Now.
	Now func() time.Time
}

type job struct {
	hook  *Webhook
	event Event
}

// Sender delivers alerts to webhooks in the background. Use NewSender to
// make one, and Close to stop it.
type Sender struct {
	opts   Options
	queue  chan job
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
}

// NewSender returns a Sender and starts its workers.
func NewSender(opts Options) *Sender {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.Attempts <= 0 {
		opts.Attempts = DefaultAttempts
	}
	if opts.Backoff <= 0 {
		opts.Backoff = DefaultBackoff
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = DefaultQueueSize
	}
	if opts.Workers <= 0 {
		opts.Workers = DefaultWorkers
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Client == nil {
		opts.Client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Sender{opts: opts, queue: make(chan job, opts.QueueSize), ctx: ctx, cancel: cancel}
	for range opts.Workers {
		s.wg.Go(s.work)
	}
	return s
}

// Send queues the delivery of e to hook. It never blocks. It returns false
// if the queue is full or the Sender is closed.
func (s *Sender) Send(hook *Webhook, e Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		select {
		case s.queue <- job{hook, e}:
			return true
		default:
		}
	}
	s.result(ResultDropped)
	s.opts.Logger.Warn("alert webhook dropped", "alert_id", e.ID, "tenant_id", e.TenantID, "reason", "the queue is full or the server stops")
	return false
}

// Close stops the Sender. It waits for the queued alerts until ctx ends,
// and then cancels the open deliveries. A second call does nothing.
func (s *Sender) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.queue)
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		s.cancel()
		return nil
	case <-ctx.Done():
		s.cancel()
		<-done
		return fmt.Errorf("alert webhooks not sent at shutdown: %w", ctx.Err())
	}
}

func (s *Sender) work() {
	for j := range s.queue {
		s.deliver(j)
	}
}

func (s *Sender) result(r string) {
	if s.opts.OnResult != nil {
		s.opts.OnResult(r)
	}
}

// deliver sends one alert, with retries.
func (s *Sender) deliver(j job) {
	body, err := json.Marshal(j.event)
	if err != nil {
		s.result(ResultFailed)
		s.opts.Logger.Warn("alert webhook failed", "alert_id", j.event.ID, "error", err.Error())
		return
	}
	last := s.attempts(j.hook, body)
	if last == nil {
		s.result(ResultSent)
		return
	}
	s.opts.Logger.Warn("alert webhook failed",
		"alert_id", j.event.ID,
		"tenant_id", j.event.TenantID,
		"error", last.Error(),
	)
	s.result(ResultFailed)
}

// attempts sends body to hook until an attempt succeeds, an attempt fails
// with an error that a new attempt cannot fix, or the attempts are used.
// It returns the error of the last attempt, or nil.
func (s *Sender) attempts(hook *Webhook, body []byte) error {
	wait := s.opts.Backoff
	var err error
	for attempt := range s.opts.Attempts {
		if attempt > 0 {
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-s.ctx.Done():
				t.Stop()
				return err
			}
			wait *= 2
		}
		var retry bool
		if retry, err = s.post(hook, body); err == nil || !retry {
			return err
		}
	}
	return err
}

// errStatus is a webhook response with a status that is not 2xx.
var errStatus = errors.New("the webhook returned an error status")

// post makes one attempt. It reports whether a new attempt can help.
func (s *Sender) post(hook *Webhook, body []byte) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(s.ctx, s.opts.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.URL, bytes.NewReader(body))
	if err != nil {
		// Do not wrap err: the URL can have a token.
		return false, errors.New("the webhook URL is not valid")
	}
	ts := strconv.FormatInt(s.opts.Now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Tollgate")
	req.Header.Set(TimestampHeader, ts)
	req.Header.Set(SignatureHeader, Sign(hook.Secret, ts, body))
	resp, err := s.opts.Client.Do(req)
	if err != nil {
		// A url.Error has the URL, which can have a token. Keep only
		// the cause.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return true, fmt.Errorf("send: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	retry = resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests
	return retry, fmt.Errorf("%w: %d", errStatus, resp.StatusCode)
}
