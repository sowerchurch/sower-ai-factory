package factory

import (
	"context"

	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
)

// Runtime is the narrow execution boundary, also exercised by deterministic workflow tests.
type Runtime interface {
	Health(context.Context) (opencode.Info, error)
	Create(context.Context, opencode.SessionOptions) (string, error)
	Send(context.Context, opencode.Request, func(opencode.Event) error) (opencode.Reply, error)
	Interrupt(context.Context, string) error
}
