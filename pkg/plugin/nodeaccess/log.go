package nodeaccess

import (
	"context"
	"log/slog"
	"slices"

	logging "github.com/omniviewdev/plugin-sdk/log"
)

// logHandler passes the shared manager's slog records to the plugin's log.
type logHandler struct {
	log    logging.Logger
	fields []logging.Field
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.log.Enabled(ctx, sdkLevel(level))
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	fields := slices.Grow(slices.Clone(h.fields), r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		fields = append(fields, logging.Any(a.Key, a.Value.Resolve().Any()))
		return true
	})
	h.log.Log(ctx, sdkLevel(r.Level), r.Message, fields...)
	return nil
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	fields := slices.Clone(h.fields)
	for _, a := range attrs {
		fields = append(fields, logging.Any(a.Key, a.Value.Resolve().Any()))
	}
	return &logHandler{log: h.log, fields: fields}
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	return &logHandler{log: h.log.Named(name), fields: h.fields}
}

func sdkLevel(level slog.Level) logging.Level {
	switch {
	case level >= slog.LevelError:
		return logging.LevelError
	case level >= slog.LevelWarn:
		return logging.LevelWarn
	case level >= slog.LevelInfo:
		return logging.LevelInfo
	default:
		return logging.LevelDebug
	}
}
