// Package debuglog defines the context plumbing that carries the
// diagnostic debug logger from the CLI layer (which owns the hardened
// sink) down to the app, transaction, and repository layers.
//
// It is a leaf package on purpose: the architecture layering forbids
// lower layers from importing internal/cli, so the context key and the
// logger interface must live somewhere every layer may import. There is
// deliberately no global state and no default logger: when --debug is
// off, no logger is placed in the context and every helper here is a
// cheap no-op that returns before formatting anything.
package debuglog

import (
	"context"
	"fmt"
	"strings"
)

// Logger is the consumer side of the debug sink. Implementations own
// the sink and MUST sanitize and bound every formatted line before it
// reaches disk (the cli sink strips URL credentials/query/fragment and
// control characters and truncates over-long lines).
type Logger interface {
	Debugf(format string, args ...any)
}

type loggerKey struct{}

// WithLogger returns a context carrying logger. A nil logger (or nil
// ctx) yields ctx unchanged, so call sites never need a guard.
func WithLogger(ctx context.Context, logger Logger) context.Context {
	if ctx == nil {
		return ctx
	}
	if logger == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerKey{}, logger)
}

// FromContext returns the logger carried by ctx, or nil when debug
// logging is disabled for this invocation.
func FromContext(ctx context.Context) Logger {
	if ctx == nil {
		return nil
	}
	logger, _ := ctx.Value(loggerKey{}).(Logger)
	return logger
}

// Enabled reports whether ctx carries a debug logger. Callers that
// need to do expensive formatting should check it first; the helpers
// below already do.
func Enabled(ctx context.Context) bool {
	return FromContext(ctx) != nil
}

// Event emits one structured debug line: "event=<name> k=v k=v ...".
// fields are alternating keys and values; a dangling final key gets an
// empty value. When ctx carries no logger this is a no-op and nothing
// is formatted. Event names and keys are caller-controlled constants;
// values are formatted with %v and sanitized by the sink.
func Event(ctx context.Context, name string, fields ...any) {
	logger := FromContext(ctx)
	if logger == nil {
		return
	}
	var b strings.Builder
	b.WriteString("event=")
	b.WriteString(name)
	for i := 0; i < len(fields); i += 2 {
		key := fmt.Sprintf("%v", fields[i])
		value := ""
		if i+1 < len(fields) {
			value = fmt.Sprintf("%v", fields[i+1])
		}
		b.WriteByte(' ')
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(value)
	}
	logger.Debugf("%s", b.String())
}
