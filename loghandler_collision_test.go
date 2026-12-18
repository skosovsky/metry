package metry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	otelp "go.opentelemetry.io/otel/propagation"

	"github.com/skosovsky/metry"
	metryprop "github.com/skosovsky/metry/propagation"
)

func inboundTenant(t *testing.T) context.Context {
	t.Helper()
	policy, err := metryprop.NewPolicy(metryprop.PolicyConfig{IngressBaggageKeys: []string{"tenant"}})
	require.NoError(t, err)
	return metryprop.Wrap(otelp.Baggage{}, policy).
		Extract(t.Context(), otelp.MapCarrier{"baggage": "tenant=remote-audit"})
}

// Read object keys in order, retaining every occurrence even when paths repeat.
func tenantTokens(t *testing.T, buf *bytes.Buffer) []string {
	t.Helper()
	dec := json.NewDecoder(buf)
	var found []string
	var walk func(string)
	walk = func(path string) {
		tok, err := dec.Token()
		require.NoError(t, err)
		if tok != json.Delim('{') {
			if path == "tenant" || strings.HasSuffix(path, ".tenant") {
				found = append(found, path+"="+tok.(string))
			}
			return
		}
		for dec.More() {
			key, keyErr := dec.Token()
			require.NoError(t, keyErr)
			name := key.(string)
			if path != "" {
				name = path + "." + name
			}
			walk(name)
		}
		end, err := dec.Token()
		require.NoError(t, err)
		require.Equal(t, json.Delim('}'), end)
	}
	for dec.More() {
		walk("")
	}
	return found
}

func TestAuditGroupCollision(t *testing.T) {
	// Arrange.
	ctx := inboundTenant(t)
	local := slog.String("tenant", "local-audit")
	inline := slog.Group("", local)
	for _, tc := range []struct {
		name string
		attr slog.Attr
		want []string
	}{
		{"uncertain", slog.Any("", fixedValue{value: slog.AnyValue(context.Canceled)}), nil},
		{"direct", local, []string{"tenant=local-audit"}},
		{"inline", inline, []string{"tenant=local-audit"}},
		{"nested", slog.Group("", inline), []string{"tenant=local-audit"}},
		{"elided", slog.GroupAttrs("tenant", slog.Attr{}), []string{"tenant=remote-audit"}},
		{"empty", slog.Group(""), []string{"tenant=remote-audit"}},
		{"named", slog.Group("child", inline), []string{"child.tenant=local-audit", "tenant=remote-audit"}},
	} {
		for _, bind := range []bool{true, false} {
			t.Run(tc.name+bindingName(bind), func(t *testing.T) {
				var buf bytes.Buffer
				log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)})
				// Act.
				args := []any{tc.attr}
				if bind {
					log.With(args...).InfoContext(ctx, "audit")
				} else {
					log.InfoContext(ctx, "audit", args...)
				}
				// Assert.
				require.Equal(t, tc.want, tenantTokens(t, &buf))
			})
		}
	}
}

func bindingName(bind bool) string {
	if bind {
		return "/With"
	}
	return "/Record"
}

type changingGroup struct {
	calls int
	fails bool
}

func (v *changingGroup) LogValue() slog.Value {
	v.calls++
	if v.fails {
		panic("audit")
	}
	if v.calls > 1 {
		return slog.StringValue("changed")
	}
	return slog.GroupValue(slog.String("tenant", "local-audit"))
}

func TestAnonymousLogValuer(t *testing.T) {
	for _, bind := range []bool{true, false} {
		for _, fails := range []bool{true, false} {
			t.Run("dynamic"+bindingName(bind), func(t *testing.T) {
				// Arrange.
				ctx := inboundTenant(t)
				var buf bytes.Buffer
				log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)})
				val := &changingGroup{fails: fails}
				attr := slog.Group("", slog.Any("", val))
				// Act.
				if bind {
					log.With(attr).InfoContext(ctx, "audit")
				} else {
					log.InfoContext(ctx, "audit", attr)
				}
				// Assert.
				require.Equal(t, 1, val.calls)
				got := tenantTokens(t, &buf)
				if fails {
					require.Empty(t, got)
				} else {
					require.Equal(t, []string{"tenant=local-audit"}, got)
				}
			})
		}
	}
}

func TestSiblingGroupReservations(t *testing.T) {
	// Arrange.
	ctx := inboundTenant(t)
	var buf bytes.Buffer
	base := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)}).With("source_app", "audit")
	attr := slog.Group("", slog.String("tenant", "local-audit"))
	var wg sync.WaitGroup
	// Act.
	for range 32 {
		wg.Go(func() {
			base.With(attr).WithGroup("child").InfoContext(ctx, "audit")
			base.WithGroup("child").With(attr).WithGroup("").InfoContext(ctx, "audit")
			base.InfoContext(ctx, "audit")
		})
	}
	wg.Wait()
	// Assert.
	got := tenantTokens(t, &buf)
	require.Len(t, got, 128)
	for _, want := range []string{"tenant=local-audit", "child.tenant=remote-audit", "child.tenant=local-audit", "tenant=remote-audit"} {
		count := 0
		for _, item := range got {
			if item == want {
				count++
			}
		}
		require.Equal(t, 32, count, want)
	}
}

func TestReenterBoundGroup(t *testing.T) {
	// Arrange.
	ctx := inboundTenant(t)
	var buf bytes.Buffer
	log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)})
	val := &changingGroup{fails: false, calls: 0}
	failed := &changingGroup{fails: true, calls: 0}
	local := slog.String("tenant", "local-audit")
	parent := log.With(slog.Group("child", local, slog.Group("", slog.Any("grand", val)), slog.Any("failed", failed)))
	child := parent.WithGroup("child")
	// Act.
	child.InfoContext(ctx, "audit")
	child.WithGroup("grand").InfoContext(ctx, "audit")
	child.WithGroup("failed").InfoContext(ctx, "audit")
	parent.WithGroup("other").InfoContext(ctx, "audit")
	// Assert.
	require.Equal(t, 1, val.calls)
	require.Equal(t, 1, failed.calls)
	var want []string
	for range 4 {
		want = append(want, "child.tenant=local-audit", "child.grand.tenant=local-audit")
	}
	require.Equal(t, append(want, "other.tenant=remote-audit"), tenantTokens(t, &buf))
}

type fixedValue struct{ value slog.Value }

func (v fixedValue) LogValue() slog.Value { return v.value }

func TestExpandedSourceAndEmptyGroup(t *testing.T) {
	// Arrange.
	policy, err := metryprop.NewPolicy(
		metryprop.PolicyConfig{IngressBaggageKeys: []string{"file", "function", "line", "tenant"}},
	)
	require.NoError(t, err)
	ctx := metryprop.Wrap(otelp.Baggage{}, policy).
		Extract(t.Context(), otelp.MapCarrier{"baggage": "file=remote-file,function=remote-function,line=remote-line,tenant=remote-audit"})
	src := &slog.Source{File: "local-file", Function: "local-function", Line: 42}
	for _, bind := range []bool{true, false} {
		t.Run("source"+bindingName(bind), func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)})
			args := []any{
				slog.Any("", fixedValue{value: slog.AnyValue(src)}),
				slog.Any("tenant", fixedValue{value: slog.GroupValue()}),
			}
			// Act.
			if bind {
				log.With(args...).InfoContext(ctx, "audit")
			} else {
				log.InfoContext(ctx, "audit", args...)
			}
			// Assert.
			for _, key := range []string{"file", "line", "function"} {
				require.Equal(t, 1, strings.Count(buf.String(), `"`+key+`":`))
			}
			require.Contains(t, buf.String(), `"file":"local-file"`)
			require.Contains(t, buf.String(), `"line":42`)
			require.Contains(t, buf.String(), `"function":"local-function"`)
			require.Equal(t, []string{"tenant=remote-audit"}, tenantTokens(t, &buf))
		})
	}
	// Act.
	var buf bytes.Buffer
	log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)})
	log.With(slog.Group("child", slog.String("tenant", "local-audit"))).WithGroup("child").InfoContext(ctx, "audit")
	// Assert.
	require.Equal(t, 1, strings.Count(buf.String(), `"child":`))
	require.Equal(t, []string{"child.tenant=local-audit"}, tenantTokens(t, &buf))
}

type reusedSource struct {
	src   slog.Source
	calls int
}

func (s *reusedSource) LogValue() slog.Value {
	s.calls++
	if s.calls == 1 {
		s.src.File = "local-file"
	} else {
		s.src.File = ""
		s.src.Function = "local-function"
	}
	return slog.AnyValue(&s.src)
}

func TestSourceSnapshot(t *testing.T) {
	// Arrange.
	policy, err := metryprop.NewPolicy(metryprop.PolicyConfig{IngressBaggageKeys: []string{"function"}})
	require.NoError(t, err)
	ctx := metryprop.Wrap(otelp.Baggage{}, policy).
		Extract(t.Context(), otelp.MapCarrier{"baggage": "function=remote-function"})
	for _, bind := range []bool{true, false} {
		t.Run("reuse"+bindingName(bind), func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)})
			src := new(reusedSource)
			args := []any{slog.Any("", src), slog.Any("child", src)}
			// Act.
			if bind {
				log.With(args...).InfoContext(ctx, "audit")
			} else {
				log.InfoContext(ctx, "audit", args...)
			}
			// Assert.
			require.Equal(t, 2, src.calls)
			require.Contains(
				t,
				buf.String(),
				`"file":"local-file","child":{"function":"local-function"},"function":"remote-function"`,
			)
			require.Equal(t, 2, strings.Count(buf.String(), `"function":`))
		})
	}
}

func TestImplicitGroupCollisions(t *testing.T) {
	// Arrange.
	policy, err := metryprop.NewPolicy(metryprop.PolicyConfig{IngressBaggageKeys: []string{"tenant"}})
	require.NoError(t, err)
	ctx := metryprop.Wrap(otelp.NewCompositeTextMapPropagator(otelp.TraceContext{}, otelp.Baggage{}), policy).
		Extract(t.Context(), otelp.MapCarrier{"baggage": "tenant=remote-audit", "traceparent": "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"})
	var buf bytes.Buffer
	opts := new(slog.HandlerOptions)
	opts.AddSource = true
	log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, opts)})
	for _, key := range []string{slog.MessageKey, slog.TimeKey, slog.LevelKey, slog.SourceKey, "tenant"} {
		buf.Reset()
		// Act.
		log.With("tenant", "local-audit").WithGroup(key).InfoContext(ctx, "audit")
		// Assert.
		require.Equal(t, 1, strings.Count(buf.String(), `"`+key+`":`), buf.String())
		require.NotContains(t, buf.String(), "remote-audit")
		require.NotContains(t, buf.String(), "trace_id")
	}
	buf.Reset()
	// Act.
	log.WithGroup("child").WithGroup("msg").InfoContext(ctx, "audit")
	// Assert.
	require.Contains(t, buf.String(), `"tenant":"remote-audit"`)
	require.Contains(t, buf.String(), `"trace_id":"0123456789abcdef0123456789abcdef"`)
	buf.Reset()
	// Act.
	log.With("trace_id", "host").InfoContext(ctx, "audit", slog.Group("", slog.String("span_id", "host")))
	// Assert.
	for _, key := range []string{"trace_id", "span_id"} {
		require.Equal(t, 1, strings.Count(buf.String(), `"`+key+`":`))
		require.Contains(t, buf.String(), `"`+key+`":"host"`)
	}
}

func TestJSONGroupNames(t *testing.T) {
	// Arrange.
	ctx := inboundTenant(t)
	for _, pair := range [][2]string{{"x\xff", "x\ufffd"}, {"x\ufffd", "x\xfe"}, {"x\xff\xff", "x\ufffd\ufffd"}} {
		var buf bytes.Buffer
		log := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(&buf, nil)})
		// Act.
		log.With(slog.Group(pair[0], slog.String("tenant", "local-audit"))).WithGroup(pair[1]).InfoContext(ctx, "audit")
		// Assert.
		require.Equal(t, []string{string([]rune(pair[0])) + ".tenant=local-audit"}, tenantTokens(t, &buf))
	}
}
