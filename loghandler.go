package metry

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"unicode/utf8"

	"go.opentelemetry.io/otel/trace"
)

// ContextHandler is a [slog.Handler] decorator that injects enrich attributes and trace correlation fields.
type ContextHandler struct {
	slog.Handler

	reserved logReservations
	nested   bool
	occupied bool
}

// Handle adds business attributes from Enrich baggage and W3C trace/span ids before delegating to the base handler.
func (h ContextHandler) Handle(ctx context.Context, r slog.Record) error {
	if h.occupied {
		return h.Handler.Handle(ctx, r)
	}
	fields := slogAttrsFromBaggage(ctx)
	spanCtx := trace.SpanContextFromContext(ctx)
	if len(fields) == 0 && !spanCtx.IsValid() {
		return h.Handler.Handle(ctx, r)
	}

	var keys logReservations
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(keys.bind(a))
		return true
	})
	for _, attr := range fields {
		if !attr.local && (h.reserved.blocks(attr.key) || keys.blocks(attr.key)) {
			continue
		}
		out.AddAttrs(attributeToSlogAttr(attr.key, attr.value, attr.attrType))
		keys.reserve(attr.key)
	}
	if spanCtx.IsValid() {
		if !h.reserved.names["trace_id"] && !keys.names["trace_id"] {
			out.AddAttrs(slog.String("trace_id", spanCtx.TraceID().String()))
		}
		if !h.reserved.names["span_id"] && !keys.names["span_id"] {
			out.AddAttrs(slog.String("span_id", spanCtx.SpanID().String()))
		}
	}
	return h.Handler.Handle(ctx, out)
}

// Reservations describe the current JSON object. Reopening a bound name
// would create a second object and could hide all fields of the first one.
type logReservations struct {
	names   map[string]bool
	blocked bool
}

func (keys *logReservations) blocks(name string) bool {
	return keys.blocked || keys.names[jsonFieldName(name)]
}

// JSONHandler encodes each malformed byte as one replacement character.
func jsonFieldName(name string) string {
	if utf8.ValidString(name) {
		return name
	}
	return string([]rune(name))
}

func (keys *logReservations) reserve(name string) {
	if keys.names == nil {
		keys.names = make(map[string]bool)
	}
	keys.names[jsonFieldName(name)] = true
}

// bind delegates the inspected value, even for a stateful LogValuer.
func (keys *logReservations) bind(a slog.Attr) slog.Attr {
	dynamic := a.Value.Kind() == slog.KindLogValuer
	if dynamic {
		a.Value = a.Value.Resolve()
	}
	if a.Value.Kind() == slog.KindGroup {
		a.Value = keys.bindGroup(a)
		if len(a.Value.Group()) == 0 {
			return a
		}
	}
	if a.Value.Kind() == slog.KindAny && !keys.bindAny(&a, dynamic) {
		return slog.Attr{}
	}
	if a.Key != "" {
		keys.reserve(a.Key)
	}
	return a
}

func (keys *logReservations) bindAny(a *slog.Attr, dynamic bool) bool {
	if src, ok := a.Value.Any().(*slog.Source); ok {
		if src == nil || (src.File == "" && src.Function == "" && src.Line == 0) {
			return false
		}
		snapshot := *src
		a.Value = slog.AnyValue(&snapshot)
		if a.Key == "" {
			keys.reserveSource(&snapshot)
		}
	}
	if _, failed := a.Value.Any().(error); dynamic && failed && a.Key == "" {
		// Resolve also reports panics and recursion errors this way.
		keys.blocked = true
	}
	return true
}

func (keys *logReservations) bindGroup(a slog.Attr) slog.Value {
	if a.Key != "" {
		keys = new(logReservations)
	}
	children := make([]slog.Attr, 0, len(a.Value.Group()))
	for _, child := range a.Value.Group() {
		bound := keys.bind(child)
		if bound.Key == "" && bound.Value.Kind() == slog.KindAny && bound.Value.Any() == nil {
			continue
		}
		children = append(children, bound)
	}
	return slog.GroupValue(children...)
}

// JSONHandler expands a *[slog.Source] after resolving its value.
func (keys *logReservations) reserveSource(src *slog.Source) {
	if src.File != "" {
		keys.reserve("file")
	}
	if src.Function != "" {
		keys.reserve("function")
	}
	if src.Line != 0 {
		keys.reserve("line")
	}
}

// WithAttrs binds local fields without changing sibling handlers.
func (h ContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	keys := h.reserved
	keys.names = maps.Clone(keys.names)
	bound := slices.Clone(attrs)
	for i, a := range bound {
		bound[i] = keys.bind(a)
	}
	h.Handler = h.Handler.WithAttrs(bound)
	h.reserved = keys
	return h
}

// WithGroup moves both record fields and injected baggage into the named object.
func (h ContextHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	if !h.nested {
		switch name {
		case slog.MessageKey, slog.TimeKey, slog.LevelKey, slog.SourceKey:
			h.occupied = true
		}
	}
	h.occupied = h.occupied || h.reserved.names[jsonFieldName(name)]
	h.nested = true
	h.Handler = h.Handler.WithGroup(name)
	h.reserved.names = nil
	return h
}

// Enabled reports whether the handler handles records at the given level.
func (h ContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.Handler.Enabled(ctx, level)
}
