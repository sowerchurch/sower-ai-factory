package opencode

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"time"
)

type bridgeNetworkError struct{ error }
type observerError struct{ error }
type noNestedRetryKey struct{}

func (e *bridgeNetworkError) Unwrap() error { return e.error }
func (e *observerError) Unwrap() error      { return e.error }

// Transient reports transport failures that may resolve without changing configuration.
func Transient(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var callback *observerError
	if errors.As(err, &callback) {
		return false
	}
	var pathErr *os.PathError
	var execErr *exec.Error
	if errors.As(err, &pathErr) || errors.As(err, &execErr) {
		return false
	}
	var status *statusError
	if errors.As(err, &status) {
		return status.code == 408 || status.code == 429 || status.code >= 500 && status.code <= 599 && status.code != 501 && status.code != 505
	}
	var bridge *bridgeNetworkError
	if errors.As(err, &bridge) {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	var op *net.OpError
	var network net.Error
	return errors.As(err, &op) || errors.As(err, &network) && network.Timeout() || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}

func backoff(attempt int) time.Duration {
	d := time.Second
	for i := 1; i < attempt && d < 30*time.Second; i++ {
		d *= 2
	}
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return d
	}
	return d/2 + time.Duration(binary.LittleEndian.Uint64(b[:])%uint64(d/2+1))
}

func (c *Client) retry(ctx context.Context, call func() error) error {
	var waiting bool
	observer, _ := ctx.Value(connectionObserverKey{}).(func(ConnectionEvent) error)
	for attempt := 1; ; attempt++ {
		err := call()
		if err == nil {
			if waiting && observer != nil {
				if err := observer(ConnectionEvent{Source: "transport", Waiting: false}); err != nil {
					return &observerError{err}
				}
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !Transient(err) {
			return err
		}
		d := backoff(attempt)
		if c.retryDelay != nil {
			d = c.retryDelay(attempt)
		}
		var status *statusError
		if errors.As(err, &status) && status.retryAfter > d {
			d = status.retryAfter
			if d > 30*time.Second {
				d = 30 * time.Second
			}
		}
		waiting = true
		if observer != nil {
			detail := "OpenCode transport unavailable"
			if status != nil {
				detail = fmt.Sprintf("OpenCode API status %d", status.code)
			}
			if err := observer(ConnectionEvent{Source: "transport", Waiting: true, Attempt: attempt, RetryAt: time.Now().Add(d), Error: detail}); err != nil {
				return &observerError{err}
			}
		}
		if err := pause(ctx, d); err != nil {
			return err
		}
	}
}
